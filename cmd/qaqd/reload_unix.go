//go:build !windows

package main

import (
	"os"
	"syscall"
)

func migrationReloadSignals() []os.Signal {
	return []os.Signal{syscall.SIGHUP}
}
