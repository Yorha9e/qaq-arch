package feedback

import (
	"strings"
	"testing"
)

func TestVerifyRecordChainLegacySemantics(t *testing.T) {
	build := func() []Record {
		prev := ""
		records := make([]Record, 0, 4)
		for i := int64(1); i <= 4; i++ {
			payload := "payload-" + string(rune('A'+i-1))
			hash := testLegacyChainHash(payload, prev)
			records = append(records, Record{Seq: i, Payload: payload, PrevHash: prev, Hash: hash})
			prev = hash
		}
		return records
	}
	if err := verifyRecordChain(nil); err != nil {
		t.Fatalf("empty chain must verify: %v", err)
	}
	if err := verifyRecordChain(build()); err != nil {
		t.Fatalf("valid chain must verify: %v", err)
	}
	cases := []struct {
		name   string
		mutate func([]Record)
		want   string
	}{
		{name: "seq gap", mutate: func(r []Record) { r[2].Seq = 99 }, want: "seq 不连续"},
		{name: "payload tamper", mutate: func(r []Record) { r[2].Payload = "被篡改" }, want: "哈希不符"},
		{name: "prev break", mutate: func(r []Record) { r[3].PrevHash = "断链" }, want: "prev_hash 断链"},
		{name: "hash tamper", mutate: func(r []Record) { r[0].Hash = strings.Repeat("f", 64) }, want: "哈希不符"},
		{name: "genesis", mutate: func(r []Record) { r[0].PrevHash = strings.Repeat("e", 64) }, want: "prev_hash 断链"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			records := build()
			tc.mutate(records)
			err := verifyRecordChain(records)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q failure, got %v", tc.want, err)
			}
			report, replayErr := Replay(records, testBindings(), ReplayFilter{})
			if replayErr == nil || report.ChainVerified || !report.FailClosed || len(report.Mismatches) != 1 || report.Mismatches[0].Code != ReasonChainMismatch {
				t.Fatalf("replay must fail closed: report=%+v err=%v", report, replayErr)
			}
		})
	}
}

func TestLegacyChainHashSeparatesPayloadAndPreviousHash(t *testing.T) {
	if testLegacyChainHash("ab", "c") == testLegacyChainHash("a", "bc") {
		t.Fatal("unit separator must prevent payload/prev_hash boundary ambiguity")
	}
	if testLegacyChainHash("p", "x") == testLegacyChainHash("p", "y") {
		t.Fatal("previous hash must be part of the link digest")
	}
}
