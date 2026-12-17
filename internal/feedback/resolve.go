package feedback

import (
	"errors"
	"fmt"
	"strings"
)

// EntryCandidate is the minimal entry identity the shared feedback target
// resolver needs.
//
// The production server builds the candidates from the store rows, the
// benchmark runner builds them from the scenario seed entries. Both go through
// exactly the same rules (ResolveTarget), so a scenario can never drift away
// from the production behaviour.
type EntryCandidate struct {
	EntryID      string
	ContentHash  string
	EntryVersion int
	Scope        string
	ProjectID    string
	Ref          string
	Doc          string
	Status       string
}

// TargetRequest is the request-side view of one feedback target.
type TargetRequest struct {
	// Ref is the canonical anchor ref ("path#section~block").
	Ref string
	// Doc is the document path of the ref (used for gap targets whose ref
	// does not exist yet).
	Doc string
	// EntryID identifies the entry snapshot the caller saw. It wins over
	// Ref: an explicit entry id stays authoritative even when that entry has
	// already been superseded.
	EntryID string
	// ContentHash and EntryVersion are optional optimistic-lock hints.
	ContentHash  string
	EntryVersion int
	// Scope and ProjectID are optional hints that must agree with the
	// feedback scope.
	Scope     string
	ProjectID string
	// Type is the feedback type (up|down|correction|gap|confirm). Only gaps
	// may reference a ref that does not exist.
	Type string

	ExpectedEntryVersion    int
	ExpectedEntryVersionSet bool

	// CanSee is an optional visibility predicate (the production claims
	// predicate). A nil predicate allows every candidate.
	CanSee func(scope, projectID string) bool
}

// TargetResolveKind classifies a target resolution failure so every caller
// can map it to its own error contract (HTTP status, benchmark error code).
type TargetResolveKind string

const (
	// TargetResolveInvalid marks a malformed request.
	TargetResolveInvalid TargetResolveKind = "invalid"
	// TargetResolveNotFound marks a target that does not exist.
	TargetResolveNotFound TargetResolveKind = "not_found"
	// TargetResolveForbidden marks a target the caller must not touch.
	TargetResolveForbidden TargetResolveKind = "forbidden"
	// TargetResolveConflict marks a hint that contradicts the resolved entry.
	TargetResolveConflict TargetResolveKind = "conflict"
)

// TargetResolveError is the typed failure of ResolveTarget.
type TargetResolveError struct {
	Kind    TargetResolveKind
	Message string
}

func (e *TargetResolveError) Error() string { return e.Message }

func targetResolveError(kind TargetResolveKind, format string, args ...any) *TargetResolveError {
	return &TargetResolveError{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// TargetResolveKindOf reports the classification of a resolution error
// (empty for errors that did not come from the resolver).
func TargetResolveKindOf(err error) TargetResolveKind {
	var typed *TargetResolveError
	if !errors.As(err, &typed) {
		return ""
	}
	return typed.Kind
}

// ScopeProjectID returns the project id implied by a scope ("" for
// global/org scopes).
func ScopeProjectID(scope string) string {
	scope = strings.TrimSpace(scope)
	if strings.HasPrefix(scope, "project:") {
		return strings.TrimPrefix(scope, "project:")
	}
	return ""
}

// Query describes one target lookup for an EntryResolver. EntryID and Ref are
// alternatives: EntryID wins when both are present. Scope is the feedback scope
// used to narrow the lookup, but adapters must still return a same-ref entry
// from another scope when one exists so the resolver can fail forbidden rather
// than leak whether a ref exists as not_found.
type Query struct {
	EntryID string
	Ref     string
	Scope   string
}

// EntryQuery is an alias for Query for adapters that prefer an explicit name.
type EntryQuery = Query

// EntryResolver supplies current entry snapshots to the pure target resolver.
// Implementations own any I/O and must apply the caller's visibility policy
// before returning candidates. Lookup returns all matching ref candidates (or
// the entry-id match) without ranking them; ranking stays in this package.
// Resolver errors are returned unchanged and are never converted to not_found.
type EntryResolver interface {
	Lookup(Query) ([]EntryCandidate, error)
}

// ResolveTarget resolves one feedback target against an in-memory candidate
// slice. It is equivalent to ResolveTargetWith(SliceEntryResolver(candidates)).
//
// The rules are shared by the production server and the benchmark runner:
//
//  1. entry_id wins over ref. An explicit entry id identifies the snapshot the
//     caller saw, even when that entry has already been superseded (a
//     re-ingest keeps the old row as a historical conclusion). A superseded
//     entry is NOT rejected here: it enters the event chain and the projector
//     later projects it as STALE_BINDING (applied=false). Rejecting it up
//     front would hide the staleness instead of disclosing it.
//  2. Without an entry id the ref is resolved inside the feedback scope and
//     the most current candidate wins (active > pending > historical >
//     deprecated, then the highest version, then the lowest entry id).
//  3. A hint that contradicts the resolved entry (ref / content_hash /
//     entry_version) is a conflict; a target that does not exist is not
//     found — except for gaps, which may reference a missing ref.
//
// The resolved TargetRef always carries the *entry snapshot* the feedback is
// bound to, so the projector can detect a later entry change.
func ResolveTarget(candidates []EntryCandidate, scope string, req TargetRequest) (TargetRef, error) {
	return ResolveTargetWith(SliceEntryResolver(candidates), scope, req)
}

// ResolveTargetWith applies the legacy target-resolution rules using an
// adapter-supplied current snapshot. The package performs no I/O; the adapter
// is responsible for storage access and authorization. A nil resolver is a
// malformed invocation, not an empty candidate set.
func ResolveTargetWith(resolver EntryResolver, scope string, req TargetRequest) (TargetRef, error) {
	scope = strings.TrimSpace(scope)
	projectID := ScopeProjectID(scope)
	if hint := strings.TrimSpace(req.Scope); hint != "" && hint != scope {
		return TargetRef{}, targetResolveError(TargetResolveForbidden, "target scope %s does not match feedback_scope %s", hint, scope)
	}
	if hint := strings.TrimSpace(req.ProjectID); hint != "" && hint != projectID {
		return TargetRef{}, targetResolveError(TargetResolveForbidden, "target project_id %s does not match feedback_scope %s", hint, scope)
	}
	if resolver == nil {
		return TargetRef{}, targetResolveError(TargetResolveInvalid, "entry resolver required")
	}
	candidates, err := resolver.Lookup(Query{
		EntryID: strings.TrimSpace(req.EntryID), Ref: req.Ref, Scope: scope,
	})
	if err != nil {
		return TargetRef{}, err
	}

	var chosen *EntryCandidate
	if entryID := strings.TrimSpace(req.EntryID); entryID != "" {
		chosen = findCandidateByID(candidates, entryID)
		if chosen == nil {
			if req.Type != TypeGap {
				return TargetRef{}, targetResolveError(TargetResolveNotFound, "entry_id not found: %s", entryID)
			}
			return missingGapTarget(scope, projectID, req)
		}
	} else {
		chosen = pickCandidateByRef(candidates, req.Ref, scope)
		if chosen == nil {
			if hasCandidateByRef(candidates, req.Ref) {
				// The ref exists, but in a scope the caller must not touch.
				return TargetRef{}, targetResolveError(TargetResolveForbidden, "target ref %s is not visible in scope %s", req.Ref, scope)
			}
			if req.Type != TypeGap {
				return TargetRef{}, targetResolveError(TargetResolveNotFound, "target ref not found: %s", req.Ref)
			}
			return missingGapTarget(scope, projectID, req)
		}
	}

	if chosen.Scope != scope {
		return TargetRef{}, targetResolveError(TargetResolveForbidden, "target scope %s does not match feedback_scope %s", chosen.Scope, scope)
	}
	if req.CanSee != nil && !req.CanSee(chosen.Scope, chosen.ProjectID) {
		return TargetRef{}, targetResolveError(TargetResolveForbidden, "target entry %s is not visible to the caller", chosen.EntryID)
	}
	if projectID != "" {
		if chosen.ProjectID != projectID {
			return TargetRef{}, targetResolveError(TargetResolveForbidden, "target project_id %s does not match feedback_scope %s", chosen.ProjectID, scope)
		}
	} else if chosen.ProjectID != "" {
		return TargetRef{}, targetResolveError(TargetResolveForbidden, "target project_id %s is not allowed in scope %s", chosen.ProjectID, scope)
	}
	if chosen.Ref != "" && req.Ref != "" && chosen.Ref != req.Ref {
		return TargetRef{}, targetResolveError(TargetResolveConflict, "target ref does not match entry snapshot")
	}
	if req.ContentHash != "" && req.ContentHash != chosen.ContentHash {
		return TargetRef{}, targetResolveError(TargetResolveConflict, "target content_hash does not match entry snapshot")
	}
	if req.EntryVersion > 0 && req.EntryVersion != chosen.EntryVersion {
		return TargetRef{}, targetResolveError(TargetResolveConflict, "target entry_version does not match entry snapshot")
	}
	if (req.ExpectedEntryVersionSet || req.ExpectedEntryVersion > 0) && req.ExpectedEntryVersion != chosen.EntryVersion {
		return TargetRef{}, targetResolveError(TargetResolveConflict, "expected_entry_version=%d current=%d", req.ExpectedEntryVersion, chosen.EntryVersion)
	}
	return TargetRef{
		Ref: chosen.Ref, EntryID: chosen.EntryID, ContentHash: chosen.ContentHash,
		EntryVersion: chosen.EntryVersion, Scope: chosen.Scope, ProjectID: chosen.ProjectID,
		Doc: candidateDoc(chosen),
	}, nil
}

// SliceEntryResolver is the no-I/O EntryResolver adapter for callers that
// already hold a candidate snapshot. It deliberately does not filter by scope:
// the pure resolver must see cross-scope matches to preserve legacy forbidden
// behavior. Entry-id lookup returns only the first match, as the baseline did.
type SliceEntryResolver []EntryCandidate

// Lookup implements EntryResolver without mutating the candidate slice.
func (r SliceEntryResolver) Lookup(query Query) ([]EntryCandidate, error) {
	if entryID := strings.TrimSpace(query.EntryID); entryID != "" {
		if candidate := findCandidateByID(r, entryID); candidate != nil {
			return []EntryCandidate{*candidate}, nil
		}
		return nil, nil
	}
	if query.Ref == "" {
		return nil, nil
	}
	out := make([]EntryCandidate, 0, len(r))
	for _, candidate := range r {
		if candidate.Ref == query.Ref {
			out = append(out, candidate)
		}
	}
	return out, nil
}

// missingGapTarget builds the audit-only target of a gap whose ref does not
// exist yet.
func missingGapTarget(scope, projectID string, req TargetRequest) (TargetRef, error) {
	if req.ExpectedEntryVersionSet || req.ExpectedEntryVersion > 0 {
		return TargetRef{}, targetResolveError(TargetResolveConflict, "expected_entry_version cannot bind a missing gap ref")
	}
	doc := strings.TrimSpace(req.Doc)
	if doc == "" {
		doc = docFromRef(req.Ref)
	}
	return TargetRef{Ref: req.Ref, Scope: scope, ProjectID: projectID, Doc: doc}, nil
}

func findCandidateByID(candidates []EntryCandidate, entryID string) *EntryCandidate {
	for i := range candidates {
		if candidates[i].EntryID == entryID {
			return &candidates[i]
		}
	}
	return nil
}

func hasCandidateByRef(candidates []EntryCandidate, ref string) bool {
	if ref == "" {
		return false
	}
	for i := range candidates {
		if candidates[i].Ref == ref {
			return true
		}
	}
	return false
}

// pickCandidateByRef returns the most current candidate of a ref inside the
// scope (active > pending > historical > deprecated, then the highest
// version, then the lowest entry id).
func pickCandidateByRef(candidates []EntryCandidate, ref, scope string) *EntryCandidate {
	if ref == "" {
		return nil
	}
	var best *EntryCandidate
	for i := range candidates {
		candidate := &candidates[i]
		if candidate.Ref != ref || candidate.Scope != scope {
			continue
		}
		if best == nil || candidateBetter(candidate, best) {
			best = candidate
		}
	}
	return best
}

// candidateBetter reports whether candidate is more current than current for
// the same ref (same ranking as BuildBindings).
func candidateBetter(candidate, current *EntryCandidate) bool {
	candidateRank, currentRank := entryStatusRank(candidate.Status), entryStatusRank(current.Status)
	if candidateRank != currentRank {
		return candidateRank < currentRank
	}
	if candidate.EntryVersion != current.EntryVersion {
		return candidate.EntryVersion > current.EntryVersion
	}
	return candidate.EntryID < current.EntryID
}

func candidateDoc(candidate *EntryCandidate) string {
	if candidate == nil {
		return ""
	}
	if doc := strings.TrimSpace(candidate.Doc); doc != "" {
		return doc
	}
	return docFromRef(candidate.Ref)
}

func docFromRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if i := strings.IndexByte(ref, '#'); i >= 0 {
		return ref[:i]
	}
	return ref
}

// EntryCandidatesFromSnapshots converts entry snapshots into resolver
// candidates (the benchmark seed entries and the store rows share this
// shape).
func EntryCandidatesFromSnapshots(snapshots []EntrySnapshot) []EntryCandidate {
	out := make([]EntryCandidate, 0, len(snapshots))
	for _, snapshot := range snapshots {
		out = append(out, EntryCandidate{
			EntryID: snapshot.EntryID, ContentHash: snapshot.ContentHash, EntryVersion: snapshot.EntryVersion,
			Scope: snapshot.Scope, ProjectID: snapshot.ProjectID, Ref: snapshot.Ref, Doc: snapshot.Doc,
			Status: snapshot.Status,
		})
	}
	return out
}
