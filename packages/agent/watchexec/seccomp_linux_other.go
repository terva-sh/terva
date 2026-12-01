//go:build linux && !amd64 && !arm64

package watchexec

// seccompArc is false on an architecture with no list of metadata calls, and
// such a host runs no watcher (available).
const (
	auditArch  = 0
	x32Check   = false
	seccompArc = false
)

var metaCalls []uintptr
