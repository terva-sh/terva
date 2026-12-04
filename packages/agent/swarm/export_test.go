package swarm

// DefaultChildArgs exposes defaultChildArgs to the external swarm_test
// package. That package can import build and permissions, which import
// swarm, so it can parse a child's real argv the way the child does.
func DefaultChildArgs(exe string, a *Agent, sessionPath, inboxPath string) []string {
	return defaultChildArgs(exe, a, sessionPath, inboxPath)
}
