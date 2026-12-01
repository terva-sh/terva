package swarm

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Lifecycle is what a sub-agent's event log says about its tasks. The
// transcript cannot say it: a child that dies mid-task leaves a transcript that
// simply stops, and only the log records that no task end followed.
type Lifecycle struct {
	// Events counts every well-formed event read, after the double-write dedup.
	Events int

	// TaskStarts counts the transitions from idle to busy. The first turn_start
	// or user_message after a task end, or at the head of the log, opens a task.
	// Counting every turn_start would count the core agent's per-turn starts
	// too, and they carry the same "step" field as the task-level one.
	TaskStarts int
	TaskEnds   int

	// NewestEnded, NewestError and NewestInterrupted read the newest task the
	// way LastTaskEnd does. NewestEnded false with TaskStarts above zero is a
	// task that has no end in the log.
	NewestEnded       bool
	NewestError       string
	NewestInterrupted bool

	LastEvent     time.Time
	LastEventType string

	// OpenCalls are the tool calls with no result, oldest first. At most
	// LifecycleOpenCallCap are tracked. OpenCallsEvicted counts the older calls
	// that left the tracking to make room. Those are not known to be open: a
	// result can follow an evicted call, and the fold no longer sees it.
	OpenCalls        []OpenCall
	OpenCallsEvicted int

	// Stops holds the reason of each agent_stopped event, in order.
	Stops []string

	// Marks are the lifecycle events as rows: agent_ready, each task start,
	// each task end, and each agent_stopped. At most LifecycleMarkCap are kept,
	// the newest, and MarksDropped counts the older ones.
	Marks        []LifecycleMark
	MarksDropped int

	// Truncated is true when the log ran past the read limit, so the counts
	// describe a prefix of it.
	Truncated bool
}

// OpenCall is one tool call that has no result in the log.
type OpenCall struct {
	ID   string
	Name string
	Time time.Time
}

// LifecycleMark is one lifecycle event, rendered as a line.
type LifecycleMark struct {
	Time time.Time
	Type string
	Text string
}

// LifecycleOpenCallCap and LifecycleMarkCap bound what a damaged or huge log
// can make ReadLifecycle retain.
const (
	LifecycleOpenCallCap = 1024
	LifecycleMarkCap     = 4096
)

// ReadLifecycle folds the event log at path into a Lifecycle in one streaming
// pass, reading at most limit bytes (no limit when limit <= 0). A missing log
// returns a zero Lifecycle and os.ErrNotExist, so a caller can tell "no log"
// apart from "an empty log".
func ReadLifecycle(path string, limit int64) (Lifecycle, error) {
	f, err := os.Open(path)
	if err != nil {
		return Lifecycle{}, err
	}
	defer f.Close()
	return ScanLifecycle(f, limit)
}

// ScanLifecycle is ReadLifecycle over a reader.
func ScanLifecycle(r io.Reader, limit int64) (Lifecycle, error) {
	if limit > 0 {
		// One byte past the limit tells a log of exactly limit bytes apart from
		// a longer one.
		r = &io.LimitedReader{R: r, N: limit + 1}
	}
	var (
		lc     Lifecycle
		f      lifecycleFold
		prev   []Event
		read   int64
		br     = bufio.NewReader(r)
		parsed Event
	)
	for {
		line, err := br.ReadBytes('\n')
		read += int64(len(line))
		if limit > 0 && read > limit {
			// The line that crosses the limit is cut, so it is not read.
			lc.Truncated = true
			break
		}
		if len(line) > 0 {
			parsed = Event{}
			if jerr := json.Unmarshal(line, &parsed); jerr == nil && !isLikelyDoubleWrite(parsed, prev) {
				f.add(&lc, parsed)
				if prev == nil {
					prev = make([]Event, 1)
				}
				prev[0] = parsed
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			f.finish(&lc)
			return lc, err
		}
	}
	f.finish(&lc)
	return lc, nil
}

// lifecycleFold is the state ScanLifecycle carries between events.
type lifecycleFold struct {
	inTask bool
	open   map[string]OpenCall
	order  []string
}

func (f *lifecycleFold) add(lc *Lifecycle, ev Event) {
	lc.Events++
	if !ev.Time.IsZero() {
		lc.LastEvent = ev.Time
	}
	lc.LastEventType = ev.Type

	if step, errMsg, ok := taskLevelTurnEnd(ev); ok {
		stopped, _ := ev.Data["interrupted"].(bool)
		lc.TaskEnds++
		lc.NewestEnded, lc.NewestError, lc.NewestInterrupted = true, errMsg, stopped
		f.inTask = false
		detail := fmt.Sprintf("step %d, the task ended", step)
		switch {
		case stopped:
			detail = fmt.Sprintf("step %d, the task was stopped before its end", step)
		case errMsg != "":
			detail = fmt.Sprintf("step %d, the task ended with an error: %s", step, errMsg)
		}
		lc.mark(ev, detail)
		return
	}

	switch ev.Type {
	case "turn_start", "user_message":
		// The same reset LastTaskEnd applies: work after an end is a newer task.
		lc.NewestEnded, lc.NewestError, lc.NewestInterrupted = false, "", false
		if f.inTask {
			return
		}
		f.inTask = true
		lc.TaskStarts++
		if ev.Type == "turn_start" {
			s, _ := ev.Data["step"].(float64)
			lc.mark(ev, fmt.Sprintf("step %d, a task starts", int(s)))
		} else {
			lc.mark(ev, "a message starts a task")
		}
	case "agent_ready":
		detail := "the sub-agent is ready"
		if m, _ := ev.Data["model"].(string); m != "" {
			detail += ", model " + m
		}
		lc.mark(ev, detail)
	case "agent_stopped":
		reason, _ := ev.Data["reason"].(string)
		if reason == "" {
			reason = "unknown"
		}
		lc.Stops = append(lc.Stops, reason)
		detail := "the sub-agent stopped: " + reason
		if c, ok := ev.Data["code"].(float64); ok && c != 0 {
			detail += fmt.Sprintf(", exit code %d", int(c))
		}
		if e, _ := ev.Data["error"].(string); e != "" {
			detail += ", " + e
		}
		lc.mark(ev, detail)
	case "tool_call":
		id, _ := ev.Data["id"].(string)
		name, _ := ev.Data["name"].(string)
		f.noteCall(lc, OpenCall{ID: id, Name: name, Time: ev.Time})
	case "tool_result":
		if id, _ := ev.Data["id"].(string); id != "" {
			delete(f.open, id)
		}
	}
}

// noteCall records an open call, evicting the oldest live one past the cap.
func (f *lifecycleFold) noteCall(lc *Lifecycle, c OpenCall) {
	if c.ID == "" {
		return
	}
	if f.open == nil {
		f.open = map[string]OpenCall{}
	}
	if _, ok := f.open[c.ID]; ok {
		f.open[c.ID] = c
		return
	}
	if len(f.open) >= LifecycleOpenCallCap {
		for len(f.order) > 0 {
			oldest := f.order[0]
			f.order = f.order[1:]
			if _, live := f.open[oldest]; live {
				delete(f.open, oldest)
				lc.OpenCallsEvicted++
				break
			}
		}
	}
	f.open[c.ID] = c
	f.order = append(f.order, c.ID)
	if len(f.order) > 2*LifecycleOpenCallCap {
		live := f.order[:0]
		for _, id := range f.order {
			if _, ok := f.open[id]; ok {
				live = append(live, id)
			}
		}
		f.order = live
	}
}

// finish turns the open-call map into the ordered list.
func (f *lifecycleFold) finish(lc *Lifecycle) {
	for _, id := range f.order {
		if c, ok := f.open[id]; ok {
			lc.OpenCalls = append(lc.OpenCalls, c)
			delete(f.open, id) // a repeated id in order lists once
		}
	}
}

// mark appends one lifecycle row, keeping the newest LifecycleMarkCap.
func (lc *Lifecycle) mark(ev Event, detail string) {
	if len(lc.Marks) >= LifecycleMarkCap {
		copy(lc.Marks, lc.Marks[1:])
		lc.Marks = lc.Marks[:len(lc.Marks)-1]
		lc.MarksDropped++
	}
	lc.Marks = append(lc.Marks, LifecycleMark{
		Time: ev.Time,
		Type: ev.Type,
		Text: strings.TrimSpace(ev.Type + " " + detail),
	})
}
