package core

import (
	"sync"
	"time"
)

// progressInterval is the shortest gap between two tool_progress events of one
// tool call. bash reports every write, and one call in a sub-agent once sent
// 494,719 progress events in about 50 seconds (TKT-01M8T2NGCR). Every client
// keeps only the latest text, so while a tool runs the agent sends at most one
// text per interval and drops the texts that a newer one replaced. close is the
// one exception: it sends a waiting text at once, even inside the interval, so
// the result never waits on the timer.
const progressInterval = 250 * time.Millisecond

// stopper is the part of *time.Timer that the coalescer uses, so a test can
// fire the trailing flush by hand.
type stopper interface{ Stop() bool }

// progressCoalescer passes the progress texts of one tool call on to emit at
// most once per interval, and always passes on the latest one.
//
// The first text goes out at once. A text that arrives inside the interval
// waits, and a newer text replaces it. A timer sends the waiting text when the
// interval ends, so a tool that writes once and then goes quiet still shows
// its latest text. close sends a text that still waits and then stops the
// coalescer, so the last tool_progress before the result holds the latest text
// and no tool_progress follows the result.
//
// 🔑 emit runs under mu. The timer goroutine and the tool's own goroutines can
// both send, and the lock keeps their events in order and keeps close from
// passing a send that is under way.
type progressCoalescer struct {
	mu       sync.Mutex
	emit     func(string)
	interval time.Duration
	now      func() time.Time
	after    func(time.Duration, func()) stopper

	last    time.Time // when the last text went out; zero before the first
	pending string
	waiting bool
	timer   stopper
	gen     int // the timer that may send; a stale timer finds another value
	closed  bool
}

func newProgressCoalescer(emit func(string)) *progressCoalescer {
	return &progressCoalescer{
		emit:     emit,
		interval: progressInterval,
		now:      time.Now,
		after: func(d time.Duration, f func()) stopper {
			return time.AfterFunc(d, f)
		},
	}
}

// progress is the callback the tool gets. It is safe from any goroutine.
func (c *progressCoalescer) progress(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		// ⚠️ A tool can leave a goroutine that writes after Execute returned.
		// Its text would land after the result, so it goes nowhere.
		return
	}
	c.pending, c.waiting = text, true
	now := c.now()
	if c.last.IsZero() || now.Sub(c.last) >= c.interval {
		c.sendLocked(now)
		return
	}
	if c.timer == nil {
		c.gen++
		gen := c.gen
		c.timer = c.after(c.interval-now.Sub(c.last), func() { c.fire(gen) })
	}
}

// fire is the trailing flush. It sends the waiting text unless a newer send or
// close already took it.
func (c *progressCoalescer) fire(gen int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || gen != c.gen || c.timer == nil {
		return
	}
	c.timer = nil
	if c.waiting {
		c.sendLocked(c.now())
	}
}

// close sends a text that still waits, and drops every later one. The agent
// calls it after Execute returns and before it emits the result.
func (c *progressCoalescer) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if c.waiting {
		c.sendLocked(c.now())
	}
	c.stopTimerLocked()
	c.closed = true
}

func (c *progressCoalescer) sendLocked(now time.Time) {
	c.stopTimerLocked()
	text := c.pending
	c.pending, c.waiting = "", false
	c.last = now
	c.emit(text)
}

func (c *progressCoalescer) stopTimerLocked() {
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}
