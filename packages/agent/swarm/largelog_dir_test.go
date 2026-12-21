package swarm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// writeAgentDir makes <root>/agents/<name> with a meta.json, when id is set,
// and an events.jsonl of size bytes. Truncate leaves a sparse file.
func writeAgentDir(t *testing.T, root, name, id, task string, size int64) string {
	t.Helper()
	dir := filepath.Join(root, "agents", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(log, size); err != nil {
		t.Fatal(err)
	}
	if id != "" {
		b, _ := json.Marshal(map[string]any{"id": id, "task": task, "event_log_path": log})
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return log
}

// LargeLogsIn reads the tree with no live swarm: the id and the task come
// from meta.json, a directory with no meta.json goes by its name, and a log
// at exactly the limit is not large.
func TestLargeLogsInReadsTheTreeOnDisk(t *testing.T) {
	root := testsupport.TempDir(t)
	writeAgentDir(t, root, "a-small", "a-small", "small", 100)
	writeAgentDir(t, root, "b-big", "b-big", "big task", LargeLogBytes+1)
	writeAgentDir(t, root, "c-edge", "c-edge", "edge", LargeLogBytes)
	writeAgentDir(t, root, "d-nometa", "", "", 2*LargeLogBytes)

	got := LargeLogsIn(root)
	if len(got) != 2 {
		t.Fatalf("LargeLogsIn = %+v; want b-big and d-nometa", got)
	}
	if got[0].ID != "b-big" || got[0].Task != "big task" || got[0].Bytes != LargeLogBytes+1 {
		t.Errorf("first = %+v; want b-big with its task and size", got[0])
	}
	if got[1].ID != "d-nometa" || got[1].Task != "" || got[1].Bytes != 2*LargeLogBytes {
		t.Errorf("second = %+v; want the directory name with no task", got[1])
	}
	if got := LargeLogsIn(filepath.Join(root, "absent")); got != nil {
		t.Errorf("a missing tree gave %+v", got)
	}
}
