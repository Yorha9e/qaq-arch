package qaqd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/Yorha9e/qaq-arch/internal/kprofile"
)

// projectRawCandidateView projects one canonical raw-candidate view. The
// default engineering profile returns the original view without a JSON
// round-trip, preserving its field order and omitempty behavior exactly.
func projectRawCandidateView(view rawCandidateView, profile *kprofile.Snapshot) (rawCandidateView, error) {
	fields, identity, err := projectViewFields(view, profile)
	if err != nil || identity {
		return view, err
	}
	return rawCandidateView{projected: fields}, nil
}

func projectRepresentativeView(view representativeView, profile *kprofile.Snapshot) (representativeView, error) {
	fields, identity, err := projectViewFields(view, profile)
	if err != nil || identity {
		return view, err
	}
	return representativeView{projected: fields}, nil
}

func projectDocumentView(view documentView, profile *kprofile.Snapshot) (documentView, error) {
	fields, identity, err := projectViewFields(view, profile)
	if err != nil || identity {
		return view, err
	}
	return documentView{projected: fields}, nil
}

func projectEntryView(view entryView, profile *kprofile.Snapshot) (entryView, error) {
	fields, identity, err := projectViewFields(view, profile)
	if err != nil || identity {
		return view, err
	}
	return entryView{projected: fields}, nil
}

func projectLegacyEntryView(view legacyEntryView, profile *kprofile.Snapshot) (legacyEntryView, error) {
	if profile == nil {
		return legacyEntryView{}, fmt.Errorf("qaqd: knowledge profile is required for projection")
	}
	if profile.IsIdentity() {
		return view, nil
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		return legacyEntryView{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return legacyEntryView{}, err
	}
	projected, err := projectFields(fields, profile)
	if err != nil {
		return legacyEntryView{}, err
	}
	return legacyEntryView{projected: projected}, nil
}

func projectResolveQuote(quote string, profile *kprofile.Snapshot) string {
	if profile == nil || profile.IsIdentity() {
		return quote
	}
	hidden := projectionStringSet(profile.HiddenFields)
	protected := projectionStringSet(profile.ProtectedFields)
	if (hidden["text"] || hidden["quote"]) && !protected["text"] && !protected["quote"] {
		return ""
	}
	return quote
}

func projectViewFields(view any, profile *kprofile.Snapshot) (map[string]any, bool, error) {
	if profile == nil {
		return nil, false, fmt.Errorf("qaqd: knowledge profile is required for projection")
	}
	if profile.IsIdentity() {
		return nil, true, nil
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		return nil, false, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return nil, false, err
	}
	projected, err := projectFields(fields, profile)
	return projected, false, err
}

// projectFields applies visibility and mappings to a JSON object. Protected
// fields win over hide rules and cannot be remapped or status-rewritten.
func projectFields(fields map[string]any, profile *kprofile.Snapshot) (map[string]any, error) {
	if profile == nil {
		return nil, fmt.Errorf("qaqd: knowledge profile is required for projection")
	}
	if profile.IsIdentity() {
		return fields, nil
	}
	hidden := projectionStringSet(profile.HiddenFields)
	protected := projectionStringSet(profile.ProtectedFields)
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	projected := make(map[string]any, len(fields))
	for _, key := range keys {
		if hidden[key] && !protected[key] {
			continue
		}
		target := key
		if mapped, ok := profile.FieldMappings[key]; ok && !protected[key] && !protected[mapped] {
			target = mapped
		}
		if hidden[target] && !protected[target] {
			continue
		}
		projected[target] = fields[key]
	}
	if protected["status"] {
		return projected, nil
	}
	if status, ok := projected["status"].(string); ok {
		if mapped, ok := profile.StatusMapping[status]; ok {
			projected["status"] = mapped
		}
	}
	return projected, nil
}

func projectionStringSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	// content_hash and text_sha256 are two wire names for the same content
	// identity. Visibility and protection rules apply to both names.
	if set["content_hash"] {
		set["text_sha256"] = true
	}
	if set["text_sha256"] {
		set["content_hash"] = true
	}
	if set["text"] {
		set["quote"] = true
	}
	if set["quote"] {
		set["text"] = true
	}
	return set
}

// projectJSONObject applies the same visibility and mapping rules as structured
// views while preserving identity-profile bytes without a JSON round-trip.
func projectJSONObject(data json.RawMessage, profile *kprofile.Snapshot) (json.RawMessage, error) {
	if profile == nil {
		return nil, fmt.Errorf("qaqd: knowledge profile is required for projection")
	}
	if profile.IsIdentity() {
		return data, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return nil, err
	}
	projected, err := projectFields(fields, profile)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(projected)
	return json.RawMessage(encoded), err
}

func projectJSONViewArray(data json.RawMessage, profile *kprofile.Snapshot) (json.RawMessage, error) {
	if profile == nil {
		return nil, fmt.Errorf("qaqd: knowledge profile is required for projection")
	}
	if profile.IsIdentity() {
		return data, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var views []map[string]any
	if err := decoder.Decode(&views); err != nil {
		return nil, err
	}
	if views == nil {
		return json.RawMessage("null"), nil
	}
	for index, view := range views {
		projected, err := projectFields(view, profile)
		if err != nil {
			return nil, err
		}
		views[index] = projected
	}
	encoded, err := json.Marshal(views)
	return json.RawMessage(encoded), err
}

// projectSearchResult projects only HTTP view payloads. The canonical proto,
// recall ordering, scores, and artifact-derived fields stay intact.
func projectSearchResult(result *searchResult) error {
	if result == nil || result.HTTP == nil {
		return fmt.Errorf("qaqd: search result is empty")
	}
	if result.Profile == nil {
		return fmt.Errorf("qaqd: search result has no knowledge profile")
	}
	if result.Profile.IsIdentity() {
		return nil
	}
	rawCandidates, err := projectJSONViewArray(result.HTTP.RawCandidates, result.Profile)
	if err != nil {
		return err
	}
	representatives, err := projectJSONViewArray(result.HTTP.Representatives, result.Profile)
	if err != nil {
		return err
	}
	citations, err := projectJSONViewArray(result.HTTP.EvidenceBundle.Citations, result.Profile)
	if err != nil {
		return err
	}
	result.HTTP.RawCandidates = rawCandidates
	result.HTTP.Representatives = representatives
	result.HTTP.EvidenceBundle.Evidence = representatives
	result.HTTP.EvidenceBundle.Citations = citations
	return nil
}

func (view rawCandidateView) MarshalJSON() ([]byte, error) {
	if view.projected != nil {
		return json.Marshal(view.projected)
	}
	type viewJSON rawCandidateView
	return json.Marshal(viewJSON(view))
}

func (view representativeView) MarshalJSON() ([]byte, error) {
	if view.projected != nil {
		return json.Marshal(view.projected)
	}
	type viewJSON representativeView
	return json.Marshal(viewJSON(view))
}

func (view documentView) MarshalJSON() ([]byte, error) {
	if view.projected != nil {
		return json.Marshal(view.projected)
	}
	type viewJSON documentView
	return json.Marshal(viewJSON(view))
}

func (view entryView) MarshalJSON() ([]byte, error) {
	if view.projected != nil {
		return json.Marshal(view.projected)
	}
	type viewJSON entryView
	return json.Marshal(viewJSON(view))
}

func (view legacyEntryView) MarshalJSON() ([]byte, error) {
	if view.projected != nil {
		return json.Marshal(view.projected)
	}
	type viewJSON legacyEntryView
	return json.Marshal(viewJSON(view))
}
