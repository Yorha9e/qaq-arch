package anchor

import (
	"encoding/json"
	"os"
	"testing"
)

type goldenEntry struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Section     string `json:"section"`
	BlockIdx    int    `json:"block_idx"`
	Text        string `json:"text"`
	QuotePrefix string `json:"quote_prefix"`
	QuoteSuffix string `json:"quote_suffix"`
	Status      string `json:"status"`
	Version     int64  `json:"version"`
}

type goldenCase struct {
	Name    string        `json:"name"`
	Entries []goldenEntry `json:"entries"`
	Ref     string        `json:"ref"`
	Quote   string        `json:"quote"`
	Expect  struct {
		State   string `json:"state"`
		EntryID string `json:"entry_id"`
		Note    string `json:"note"`
	} `json:"expect"`
}

func TestLegacyResolveGolden(t *testing.T) {
	data, err := os.ReadFile("../../tests/parity/golden/resolve-golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []goldenCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("resolve golden is empty")
	}

	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			entries := make([]Entry, len(test.Entries))
			for i, entry := range test.Entries {
				entries[i] = Entry{
					ID: entry.ID, Path: entry.Path, Section: entry.Section, BlockIdx: entry.BlockIdx,
					Text: entry.Text, QuotePrefix: entry.QuotePrefix, QuoteSuffix: entry.QuoteSuffix,
					Status: entry.Status, Version: entry.Version,
				}
			}
			result := ResolveRefQuote(entries, test.Ref, test.Quote)
			entryID := ""
			if result.Entry != nil {
				entryID = result.Entry.ID
			}
			if result.State != test.Expect.State || entryID != test.Expect.EntryID || result.Note != test.Expect.Note {
				t.Fatalf("got state=%q entry=%q note=%q; want state=%q entry=%q note=%q",
					result.State, entryID, result.Note, test.Expect.State, test.Expect.EntryID, test.Expect.Note)
			}
		})
	}
}
