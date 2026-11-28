//go:build unix

package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/testsupport"
)

// fifoDir makes a directory that holds one regular file and one named pipe
// that nobody serves, the shape a stale scratch directory left behind.
func fifoDir(t *testing.T) (dir, fifo string) {
	t.Helper()
	dir = testsupport.TempDir(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fifo = filepath.Join(dir, "in")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	return dir, fifo
}

// runBounded runs one tool call with a deadline. A call that blocks on the
// pipe fails the test instead of hanging it. The read-write open then gives
// the stuck call a peer, so its goroutine ends with the test.
func runBounded(t *testing.T, fifo string, call func() (core.ToolResult, error)) (core.ToolResult, error) {
	t.Helper()
	type out struct {
		res core.ToolResult
		err error
	}
	ch := make(chan out, 1)
	go func() {
		res, err := call()
		ch <- out{res, err}
	}()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-time.After(5 * time.Second):
		if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			_ = f.Close()
		}
		t.Fatal("the tool call blocked on a named pipe")
		return core.ToolResult{}, nil
	}
}

func fifoArgs(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadRefusesNamedPipe(t *testing.T) {
	dir, fifo := fifoDir(t)
	tool := &ReadTool{CWD: dir}
	_, err := runBounded(t, fifo, func() (core.ToolResult, error) {
		return tool.Execute(context.Background(), fifoArgs(t, map[string]any{"path": "in"}), nil)
	})
	if err == nil || !strings.Contains(err.Error(), "named pipe") {
		t.Fatalf("read of a named pipe: err = %v, want a refusal that names the pipe", err)
	}
}

func TestEditRefusesNamedPipe(t *testing.T) {
	dir, fifo := fifoDir(t)
	tool := &EditTool{CWD: dir}
	_, err := runBounded(t, fifo, func() (core.ToolResult, error) {
		return tool.Execute(context.Background(), fifoArgs(t, map[string]any{
			"path":  "in",
			"edits": []map[string]any{{"oldText": "a", "newText": "b"}},
		}), nil)
	})
	if err == nil || !strings.Contains(err.Error(), "named pipe") {
		t.Fatalf("edit of a named pipe: err = %v, want a refusal that names the pipe", err)
	}
}

func TestWriteRefusesNamedPipe(t *testing.T) {
	dir, fifo := fifoDir(t)
	tool := &WriteTool{CWD: dir}
	_, err := runBounded(t, fifo, func() (core.ToolResult, error) {
		return tool.Execute(context.Background(), fifoArgs(t, map[string]any{"path": "in", "content": "x"}), nil)
	})
	if err == nil || !strings.Contains(err.Error(), "named pipe") {
		t.Fatalf("write to a named pipe: err = %v, want a refusal that names the pipe", err)
	}
	if info, serr := os.Lstat(fifo); serr != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("the refusal must leave the pipe in place: %v %v", info, serr)
	}
}

// The walk passes the pipe to grep with the regular file beside it. The
// search must skip the pipe and still find the match in the regular file,
// which is the positive control that the walk reached the directory at all.
func TestGrepSkipsNamedPipe(t *testing.T) {
	dir, fifo := fifoDir(t)
	tool := &GrepTool{CWD: dir}
	res, err := runBounded(t, fifo, func() (core.ToolResult, error) {
		return tool.Execute(context.Background(), fifoArgs(t, map[string]any{"pattern": "needle"}), nil)
	})
	if err != nil {
		t.Fatalf("grep: %v", err)
	}
	if got := resultText(res); !strings.Contains(got, "a.txt") {
		t.Fatalf("grep did not report the match in the regular file:\n%s", got)
	}
}
