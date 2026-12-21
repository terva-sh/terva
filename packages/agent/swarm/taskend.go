package swarm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// taskEndChunk is how many bytes LastTaskEndInLog reads in one step back.
const taskEndChunk = 64 << 10

// lastNewline finds the last newline in a byte range. It is a variable so a
// test can count the bytes the search covers.
var lastNewline = bytes.LastIndexByte

// LastTaskEndInLog is LastTaskEnd over the event log at path. It reads the
// file backward from its end, so the cost follows the distance back to the
// deciding event and not the size of the log. A log that does not exist has
// no end, as ReadEventLog reports no events for it.
//
// 🔑 The answer equals LastTaskEnd(ReadEventLog(path)). Both apply
// taskEndVerdict newest first. The reads differ in ways that cannot change
// the verdict: readEvents folds tool_progress lines and drops a double
// write, and neither kind of event decides. A malformed line is skipped by
// both, and a final line with no newline is read by both.
func LastTaskEndInLog(path string) (errMsg string, interrupted, ok bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, false, nil
		}
		return "", false, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", false, false, err
	}
	return lastTaskEndAt(f, info.Size(), taskEndChunk)
}

// lastTaskEndAt reads the size bytes of r backward, chunk bytes at a time,
// and applies taskEndVerdict to each line, newest first.
func lastTaskEndAt(r io.ReaderAt, size int64, chunk int64) (errMsg string, interrupted, ok bool, err error) {
	// buf[start:end] holds the bytes not yet decided, from pos to the line
	// read last. Its first line can start before pos, so it waits for the
	// next chunk unless pos is 0. A chunk is read into the free space in
	// front of start.
	//
	// 🔑 A buffer that runs out of room in front is replaced by one twice the
	// size of what it must hold. The copies then sum to a few times the bytes
	// read. A buffer of exactly the size needed would copy the undecided
	// bytes on every chunk, which is quadratic on one long line.
	//
	// 🔑 The same holds for the newline search. buf[scan:end] holds no newline,
	// so a search covers only buf[start:scan], the bytes not searched yet.
	var buf []byte
	start, end, scan := 0, 0, 0
	pos := size
	for {
		for {
			i := lastNewline(buf[start:scan], '\n')
			if i < 0 {
				break
			}
			line := buf[start+i+1 : end]
			end = start + i
			scan = end
			if e, in, o, done := lineVerdict(line); done {
				return e, in, o, nil
			}
		}
		if pos == 0 {
			e, in, o, _ := lineVerdict(buf[start:end])
			return e, in, o, nil
		}
		n := int(min(chunk, pos))
		pos -= int64(n)
		if start < n {
			live := end - start
			nb := make([]byte, 2*(live+n))
			copy(nb[len(nb)-live:], buf[start:end])
			buf, start, end = nb, len(nb)-live, len(nb)
		}
		start -= n
		scan = start + n
		got, rerr := r.ReadAt(buf[start:start+n], pos)
		if got < n {
			if rerr == nil || rerr == io.EOF {
				rerr = fmt.Errorf("swarm: the event log is shorter than %d bytes", size)
			}
			return "", false, false, rerr
		}
	}
}

// lineVerdict applies taskEndVerdict to one log line. A blank line, a
// tool_progress line and a line that does not parse decide nothing.
func lineVerdict(line []byte) (errMsg string, interrupted, ok, done bool) {
	line = bytes.TrimRight(line, "\r")
	if len(line) == 0 {
		return "", false, false, false
	}
	if _, progress := progressLineTime(line); progress {
		return "", false, false, false
	}
	var ev Event
	if json.Unmarshal(line, &ev) != nil {
		return "", false, false, false
	}
	return taskEndVerdict(ev)
}
