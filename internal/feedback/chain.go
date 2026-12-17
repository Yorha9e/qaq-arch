package feedback

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// verifyRecordChain is the in-package port of the legacy pure events.Verify
// helper. Keeping it here avoids importing the old module or any storage layer.
// Records must already be sorted by seq. The first prev_hash is empty, seq must
// be contiguous from the first record, and every link is SHA256(payload || 0x1f
// || prev_hash). Any mismatch fails closed.
func verifyRecordChain(records []Record) error {
	if len(records) == 0 {
		return nil
	}
	prev := ""
	for i, record := range records {
		expectedSeq := records[0].Seq + int64(i)
		if record.Seq != expectedSeq {
			return fmt.Errorf("events: seq 不连续于 %d（期望 %d，实际 %d）", records[0].Seq, expectedSeq, record.Seq)
		}
		if record.PrevHash != prev {
			return fmt.Errorf("events: seq=%d prev_hash 断链", record.Seq)
		}
		if record.Hash != legacyChainHash(record.Payload, record.PrevHash) {
			return fmt.Errorf("events: seq=%d 哈希不符（疑似回改）", record.Seq)
		}
		prev = record.Hash
	}
	return nil
}

func legacyChainHash(payload, prevHash string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(payload))
	_, _ = h.Write([]byte{0x1f})
	_, _ = h.Write([]byte(prevHash))
	return hex.EncodeToString(h.Sum(nil))
}
