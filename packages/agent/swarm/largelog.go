package swarm

import "os"

// LargeLogBytes is the event log size above which terva warns about an
// agent's log. session_inspect stops its read of events.jsonl at the same
// size, so the two limits agree.
const LargeLogBytes int64 = 64 << 20

// LargeLog is one agent whose event log is larger than LargeLogBytes.
type LargeLog struct {
	ID    string
	Task  string
	Bytes int64
}

// LargeLogs lists the agents this swarm holds whose event log is larger
// than LargeLogBytes, in creation order. An archived agent is not held, so
// it is not listed.
//
// 🔑 It calls os.Stat on each log and reads none. A boot calls it, and a
// read of a large log is the cost the warning is about.
func (f *Swarm) LargeLogs() []LargeLog {
	var out []LargeLog
	for _, a := range f.List() {
		if a == nil || a.EventLogPath == "" {
			continue
		}
		info, err := os.Stat(a.EventLogPath)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= LargeLogBytes {
			continue
		}
		out = append(out, LargeLog{ID: a.ID, Task: a.Task, Bytes: info.Size()})
	}
	return out
}
