package swarm

import (
	"os"
	"path/filepath"
	"sort"
)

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

// LargeLogsIn is LargeLogs over the swarm tree at root, for a caller with no
// live swarm, such as terva doctor. It reads each agent's meta.json for the
// id and the task, and runs os.Stat on the event log. It reads no log. A
// directory with no readable meta.json is listed under its directory name.
// The list is in directory-name order.
func LargeLogsIn(root string) []LargeLog {
	agentsDir := filepath.Join(root, "agents")
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []LargeLog
	for _, name := range names {
		stateDir := filepath.Join(agentsDir, name)
		id, task, log := name, "", filepath.Join(stateDir, "events.jsonl")
		if m, err := readAgentMeta(stateDir); err == nil {
			id, task = m.ID, m.Task
			if m.EventLogPath != "" {
				log = m.EventLogPath
			}
		}
		info, err := os.Stat(log)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= LargeLogBytes {
			continue
		}
		out = append(out, LargeLog{ID: id, Task: task, Bytes: info.Size()})
	}
	return out
}
