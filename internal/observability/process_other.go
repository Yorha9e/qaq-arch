//go:build !windows && !linux && !darwin && !freebsd

package observability

func readProcessStats() processStats {
	return processStats{}
}
