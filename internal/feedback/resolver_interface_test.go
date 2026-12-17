package feedback

import (
	"errors"
	"reflect"
	"testing"
)

type resolverFunc func(Query) ([]EntryCandidate, error)

func (f resolverFunc) Lookup(query Query) ([]EntryCandidate, error) { return f(query) }

func TestResolveTargetWithAdapterPreservesLegacyRules(t *testing.T) {
	candidates := resolverGateCandidates()
	cases := []TargetRequest{
		{Ref: "docs/alpha.md#S~0", Type: TypeUp},
		{EntryID: "e_alpha", EntryVersion: 1, Type: TypeConfirm},
		{Ref: "docs/beta.md#S~0", Type: TypeUp},
		{Ref: "docs/missing.md#S~0", Type: TypeGap},
		{EntryID: "e_missing", Type: TypeGap, ExpectedEntryVersionSet: true},
	}
	for _, req := range cases {
		var gotQuery Query
		resolver := resolverFunc(func(query Query) ([]EntryCandidate, error) {
			gotQuery = query
			return SliceEntryResolver(candidates).Lookup(query)
		})
		got, gotErr := ResolveTargetWith(resolver, testScope, req)
		want, wantErr := ResolveTarget(candidates, testScope, req)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("adapter changed target for %+v: got %+v want %+v", req, got, want)
		}
		if (gotErr == nil) != (wantErr == nil) || TargetResolveKindOf(gotErr) != TargetResolveKindOf(wantErr) {
			t.Fatalf("adapter changed error for %+v: got %v want %v", req, gotErr, wantErr)
		}
		if gotQuery.EntryID != req.EntryID || gotQuery.Ref != req.Ref || gotQuery.Scope != testScope {
			t.Fatalf("unexpected lookup query: %+v", gotQuery)
		}
	}
}

func TestResolveTargetWithPropagatesResolverErrors(t *testing.T) {
	sentinel := errors.New("backend unavailable")
	_, err := ResolveTargetWith(resolverFunc(func(Query) ([]EntryCandidate, error) {
		return nil, sentinel
	}), testScope, TargetRequest{Ref: "docs/alpha.md#S~0", Type: TypeUp})
	if !errors.Is(err, sentinel) || TargetResolveKindOf(err) != "" {
		t.Fatalf("resolver error must be preserved, got %v", err)
	}
	if _, err := ResolveTargetWith(nil, testScope, TargetRequest{Type: TypeUp}); TargetResolveKindOf(err) != TargetResolveInvalid {
		t.Fatalf("nil resolver must be invalid, got %v", err)
	}
}

func TestSliceEntryResolverLookupDoesNotFilterOrMutate(t *testing.T) {
	candidates := []EntryCandidate{
		{EntryID: "e_1", Ref: "same", Scope: "project:a", EntryVersion: 1},
		{EntryID: "e_2", Ref: "same", Scope: "project:b", EntryVersion: 2},
		{EntryID: "e_1", Ref: "duplicate-id", Scope: "project:c", EntryVersion: 3},
	}
	before := append([]EntryCandidate(nil), candidates...)
	resolver := SliceEntryResolver(candidates)
	byRef, err := resolver.Lookup(Query{Ref: "same", Scope: "project:a"})
	if err != nil || !reflect.DeepEqual(byRef, candidates[:2]) {
		t.Fatalf("ref lookup must retain cross-scope candidates: %+v, %v", byRef, err)
	}
	byID, err := resolver.Lookup(Query{EntryID: "e_1", Ref: "same", Scope: "project:a"})
	if err != nil || !reflect.DeepEqual(byID, candidates[:1]) {
		t.Fatalf("entry id must win and retain the first legacy match: %+v, %v", byID, err)
	}
	byRef[0].EntryVersion = 99
	if !reflect.DeepEqual(candidates, before) {
		t.Fatal("lookup result must not alias the adapter's candidate slice")
	}
}

func TestResolveTargetWithExplicitZeroExpectedVersion(t *testing.T) {
	candidates := resolverGateCandidates()
	_, err := ResolveTargetWith(SliceEntryResolver(candidates), testScope, TargetRequest{
		EntryID: "e_alpha", Type: TypeUp, ExpectedEntryVersion: 0, ExpectedEntryVersionSet: true,
	})
	if TargetResolveKindOf(err) != TargetResolveConflict {
		t.Fatalf("explicit expected_entry_version=0 must conflict with version 1, got %v", err)
	}
}
