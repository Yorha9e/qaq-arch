//go:build windows

package main

import "os"

func migrationReloadSignals() []os.Signal {
	return nil
}
