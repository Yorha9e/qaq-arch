package transport

import (
	"crypto/rand"
	"encoding/hex"
	"sync/atomic"
	"time"
)

var fallbackIDCounter atomic.Uint64

func newID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err == nil {
		return hex.EncodeToString(value[:])
	}
	// crypto/rand failures are exceptionally rare. Keep request correlation
	// available without introducing a new dependency or panicking in middleware.
	value[0] = 0x01
	counter := fallbackIDCounter.Add(1)
	binaryBigEndianPutUint64(value[1:], uint64(time.Now().UnixNano()))
	binaryBigEndianPutUint64(value[9:], counter)
	return hex.EncodeToString(value[:])
}

func binaryBigEndianPutUint64(dst []byte, value uint64) {
	for index := len(dst) - 1; index >= 0; index-- {
		dst[index] = byte(value)
		value >>= 8
	}
}
