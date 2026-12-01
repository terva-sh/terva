package workspace

import (
	"fmt"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/i18n"
)

// The stall report.
//
// A batch flushes its recap when every entry is done (finalizeSwarmEntry). One
// entry whose task never ends would then hold the whole batch for as long as
// the session lives. On brokkr on 2026-11-28 a sub-agent sat in openat on a
// stale FIFO for 37 hours, and three finished sub-agents waited behind it with
// no report.
//
// So a session checks its batch once a minute. When every open entry has sent
// no event for the stall deadline, it reports what it can:
//
//   - a partial recap, when some entries are done. The done entries leave the
//     batch, and the open ones stay and form the next batch.
//   - a stall notice, when none is done. It closes nothing.
//
// 🔑 The report never stops, fails, or detaches an entry. Silence cannot tell
// a wedged tool from a 40-minute build, because a child sends no event between
// a tool's start and its result. Stopping one stays a person's decision.

// swarmStallTick is how often the stall check runs.
const swarmStallTick = time.Minute

// startSwarmStallLoopLocked starts the stall check for this session when it
// does not run yet. The caller holds swarmWatchMu.
func (s *wsSession) startSwarmStallLoopLocked() {
	if s.swarmStallLoop {
		return
	}
	s.swarmStallLoop = true
	go s.swarmStallLoopRun()
}

// swarmStallLoopRun checks the batch on each tick, and it stops when the
// batch is empty or the watch stopped. The next spawn starts it again.
func (s *wsSession) swarmStallLoopRun() {
	t := time.NewTicker(swarmStallTick)
	defer t.Stop()
	for range t.C {
		s.swarmWatchMu.Lock()
		if s.swarmWatchStopped || len(s.swarmWatch) == 0 {
			s.swarmStallLoop = false
			s.swarmWatchMu.Unlock()
			return
		}
		s.swarmWatchMu.Unlock()
		s.checkSwarmStall()
	}
}

func (s *wsSession) swarmNow() time.Time {
	if s.swarmClock != nil {
		return s.swarmClock()
	}
	return time.Now()
}

func (s *wsSession) swarmStallDeadline() time.Duration {
	if s.swarmStallAfter != nil {
		return s.swarmStallAfter()
	}
	return config.SwarmStallDeadline()
}

// lastHeard is the newest sign of life from an entry: its last event, or its
// start when it has sent nothing.
func (e *swarmWatchEntry) lastHeard() time.Time {
	_, _, last := e.agent.Progress()
	if last.Before(e.agent.Started) {
		return e.agent.Started
	}
	return last
}

// checkSwarmStall reports the batch when its open entries go silent for the
// stall deadline. It is the tick's whole job, and a test calls it in place of
// the tick.
//
// Two cases, by whether a peer still talks:
//
//   - every open entry is silent: a partial recap when some entries are done,
//     or a stall notice when none is.
//   - some open entries are silent and a peer still talks: a stall notice that
//     names the silent ones. The finished entries keep waiting, because a peer
//     at work is the batch behaving as designed. Only the silence is news.
func (s *wsSession) checkSwarmStall() {
	deadline := s.swarmStallDeadline()
	if deadline <= 0 {
		return
	}
	now := s.swarmNow()

	s.swarmWatchMu.Lock()
	if s.swarmWatchStopped || len(s.swarmWatch) == 0 {
		s.swarmWatchMu.Unlock()
		return
	}
	var done, open []*swarmWatchEntry
	for _, e := range s.swarmWatch {
		if e.done {
			done = append(done, e)
		} else {
			open = append(open, e)
		}
	}
	if len(open) == 0 {
		// finalizeSwarmEntry flushes this batch itself.
		s.swarmWatchMu.Unlock()
		return
	}
	var silent []*swarmWatchEntry
	var heard []time.Time
	talking, news := 0, false
	for _, e := range open {
		h := e.lastHeard()
		if now.Sub(h) < deadline {
			talking++
			continue
		}
		silent = append(silent, e)
		heard = append(heard, h)
		if !h.Equal(e.reportedAt) {
			news = true
		}
	}
	// 🔑 One notice per silence. An entry that a report already named, and
	// that has sent nothing since, earns no second notice.
	flush := talking == 0 && len(done) > 0
	if len(silent) == 0 || (!flush && !news) {
		s.swarmWatchMu.Unlock()
		return
	}
	for i, e := range silent {
		e.reportedAt = heard[i]
	}
	if flush {
		s.swarmWatch = open
	}
	// The report answers the hold, so the hold does not fire again for these
	// entries. A new spawn re-arms it.
	s.swarmGuardNudged = true
	s.swarmWatchMu.Unlock()

	block := swarmOpenBlock(silent, heard, now)
	if talking > 0 {
		s.queueSwarmReport(
			i18n.P("swarm.stall.header_notice_peers", "[auto-swarm update] %d sub-agent(s) have sent no event for %s or more. %d other sub-agent(s) of the batch are still at work, so the finished ones wait for them.", len(silent), fmtSilence(deadline), talking),
			nil, block,
			i18n.P("swarm.stall.instruction_notice", "This note reports the state of sub-agents you started. It is not a new user request. These sub-agents may still be at work, or they may be stuck, and their report follows when they end. Tell the user which sub-agents are silent, and name each by id. Only the user decides to stop a sub-agent. Do not start new sub-agents unless the user asks."),
		)
		return
	}
	if flush {
		s.queueSwarmReport(
			i18n.P("swarm.stall.header_partial", "[auto-swarm update] %d of %d sub-agent(s) finished, and %d are still open. The finished ones:", len(done), len(done)+len(open), len(open)),
			done, block,
			i18n.P("swarm.stall.instruction_partial", "This note reports the state of sub-agents you started. It is not a new user request. The open sub-agents may still be at work, or they may be stuck, and their report follows when they end. Summarize the finished work for the user, and name each open sub-agent by id. Only the user decides to stop a sub-agent. Do not start new sub-agents unless the user asks."),
		)
		return
	}
	s.queueSwarmReport(
		i18n.P("swarm.stall.header_notice", "[auto-swarm update] %d sub-agent(s) have sent no event for %s or more.", len(silent), fmtSilence(deadline)),
		nil, block,
		i18n.P("swarm.stall.instruction_notice", "This note reports the state of sub-agents you started. It is not a new user request. These sub-agents may still be at work, or they may be stuck, and their report follows when they end. Tell the user which sub-agents are silent, and name each by id. Only the user decides to stop a sub-agent. Do not start new sub-agents unless the user asks."),
	)
}

// swarmOpenBlock names each open entry: its id, how long it has been silent,
// and the tool it is in, when one is open.
func swarmOpenBlock(open []*swarmWatchEntry, heard []time.Time, now time.Time) string {
	var sb strings.Builder
	sb.WriteString(i18n.P("swarm.stall.open_header", "Still open:"))
	sb.WriteByte('\n')
	for i, e := range open {
		silent := fmtSilence(now.Sub(heard[i]))
		if tools := e.agent.OpenTools(); len(tools) > 0 {
			c := tools[0]
			name := c.Name
			if name == "" {
				name = c.ID
			}
			sb.WriteString(i18n.P("swarm.stall.open_line_tool", "- agent %s: no event for %s. It is inside the tool %s, which started %s ago and has no result", e.agent.ID, silent, name, fmtSilence(now.Sub(c.Started))))
		} else {
			sb.WriteString(i18n.P("swarm.stall.open_line_idle", "- agent %s: no event for %s. No tool call is open", e.agent.ID, silent))
		}
		sb.WriteByte('\n')
	}
	sb.WriteByte('\n')
	return sb.String()
}

// fmtSilence writes a duration in whole minutes, with hours when it has any:
// "45m", "37h0m".
func fmtSilence(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	m := int(d / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%dm", m/60, m%60)
}
