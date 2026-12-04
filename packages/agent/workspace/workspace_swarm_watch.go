package workspace

import (
	"sort"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// The daemon-side auto-swarm recap — since the --tui-legacy driver's removal,
// the ONLY swarm watcher (its modes-side twin was deleted after a recap
// feature once landed there, in dead code, instead of here — recap changes
// belong in THIS file). swarm_spawn is fire-and-forget — the coordinator
// moves on — so when every sub-agent it spawned finishes, the host injects a
// single [auto-swarm update] recap as a queued turn so the coordinator can
// synthesize their outcomes.

// swarmHoldTag prefixes the nudge and, like swarm.OpenWorkGateTag, sits
// OUTSIDE the catalog entry so no translation can carry it away. It joins the
// tag family the model already reads — [auto-swarm update], [open work],
// [context pressure], [inactive tool groups] — whose shared job is to be the
// first thing on the line that says a person did not write this.
const swarmHoldTag = "[swarm hold]"

// swarmHoldBody re-prompts a coordinator that tried to finish while its
// sub-agents are still active (see the swarm-hold continuation gate). Injected
// once per batch — long enough to stop it racing off, and the queued
// [auto-swarm update] recap does the rest.
//
// It is the sibling of swarm.openWorkGateBody and had the same defect. Both
// are injected as user-role turns (appendQueuedAsUser with synthetic=true),
// and "synthetic" never reaches the provider, so the model has only the text
// to tell it no person typed this. Both opened "You indicated you're
// finishing, but …", which is the shape a model reads as the user pushing it.
//
// The failure it invites is milder than the open-work gate's — this text at
// least says to wait rather than to continue — but a model that believes the
// user sent it answers the USER instead of noting the hold, and treats the
// sentence as a new instruction it must reconcile with whatever the user
// actually asked for. So: prohibition first, then who sent it, then the fact.
//
// The last sentence is not padding. A coordinator told only to wait tends to
// poll its children (session_inspect's own "you do not need to watch it at
// all" exists for the same reason), and the recap is a push.
//
// packages/agent/workspace is STE-enrolled, so this text is held to the house
// register by cmd/terva-ste-lint — no contractions, no capitalised emphasis,
// no em-dash or semicolon asides, no participles. "Do NOT" and "you'll" and
// the em-dash aside in the old string were each a finding waiting for the
// directory's enrollment to reach a bare const.
const swarmHoldBody = `Do not write your final answer yet. This is an automatic check from terva, and the user did not send it. Sub-agents that you started are still active.

When they all stop, you get one [auto-swarm update] message with the result of each one. Put those results into your answer at that time. That message starts your turn again, so you do not need to watch for it.

For now, write one line to say that you wait for the sub-agents. Then stop.`

// swarmWaitGateMessage is the tagged, translated nudge the swarm-hold gate
// injects.
func swarmWaitGateMessage() string {
	return swarmHoldTag + " " + i18n.P("gate.swarm_hold", swarmHoldBody)
}

// swarmHoldMessage is the nudge with the open entries listed after it. The
// body stays first and unchanged, so the prohibition still opens the turn
// (TestSwarmHoldNudgeLeadsWithTheProhibition). The list answers the question
// that brokkr's coordinator could not: which sub-agent holds the batch, and
// how long it has been quiet.
func swarmHoldMessage(open []*swarmWatchEntry, now time.Time) string {
	msg := swarmWaitGateMessage()
	if block := swarmHoldWaitBlock(open, now); block != "" {
		msg += "\n\n" + block
	}
	return msg
}

// swarmHoldWaitBlock names each open entry: its id, the age of its last event,
// and its activity when it has one.
func swarmHoldWaitBlock(open []*swarmWatchEntry, now time.Time) string {
	var lines []string
	for _, e := range open {
		if e == nil || e.agent == nil {
			continue
		}
		age := fmtSilence(now.Sub(e.lastHeard()))
		if act := truncateForSummary(e.agent.Activity(), 80); act != "" {
			lines = append(lines, i18n.P("swarm.hold.wait_line_activity", "- agent %s: last event %s ago. Activity: %s", e.agent.ID, age, act))
		} else {
			lines = append(lines, i18n.P("swarm.hold.wait_line", "- agent %s: last event %s ago", e.agent.ID, age))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return i18n.P("swarm.hold.wait_header", "The hold waits for these sub-agents:") + "\n" + strings.Join(lines, "\n")
}

// swarmWatchEntry is one tracked sub-agent (daemon side).
type swarmWatchEntry struct {
	agent *swarm.Agent
	task  string
	done  bool
	err   string
	// reportedAt is the last event time that a stall report covered. A report
	// names an open entry once per silence (workspace_swarm_stall.go).
	reportedAt time.Time
	// stepping is set while a step moves the entry to its next rung
	// (workspace_swarm_step.go). The step stops the old agent, and the
	// waiter of that agent must not take the stop for the end of the task.
	stepping bool
}

// trackSwarmAgent registers a freshly-spawned sub-agent so its completion feeds
// the batch recap. Wired via SwarmSpawnTool.OnSpawned in injectExtraTools. Two
// finalisers (whichever fires first wins, finalize is idempotent): the
// task-level turn_end, and a terminal-state waiter for a sub-agent that crashes
// or is stopped before ever emitting one — otherwise one zombie entry would
// wedge every future recap (the batch flushes only when ALL entries are done).
func (s *wsSession) trackSwarmAgent(a *swarm.Agent, task string) {
	s.trackSwarmAgentEntry(a, task)
}

// trackSwarmAgentEntry is trackSwarmAgent returning the tracked entry — the
// shape a test needs to hold the entry across the batch's lifetime. Reading
// it back from s.swarmWatch instead is a race: a crash-fast child can
// finalise and FLUSH (which nils the slice) between this returning and the
// caller's next line, which is exactly the index-out-of-range CI run 1735
// died on. trackSwarmAgent itself keeps the OnSpawned func shape.
func (s *wsSession) trackSwarmAgentEntry(a *swarm.Agent, task string) *swarmWatchEntry {
	if s == nil || a == nil {
		return nil
	}
	// 🔑 The record goes to disk before the watch starts. A child that fails
	// at once can end its batch and clear the record, and an id written after
	// that would stay with nothing to report it.
	s.editSwarmBatch(func(ids []string) []string { return appendID(ids, a.ID) })
	entry := &swarmWatchEntry{agent: a, task: task}
	s.swarmWatchMu.Lock()
	s.swarmWatch = append(s.swarmWatch, entry)
	s.swarmGuardNudged = false // a new spawn re-arms the finalize guard
	s.startSwarmStallLoopLocked()
	s.swarmWatchMu.Unlock()

	a.SetOnTurnEnd(func(_ int, errMsg string) { s.swarmTurnEnded(entry, errMsg) })
	s.waitSwarmEntry(entry, a)
	return entry
}

// waitSwarmEntry finalizes the entry when agent a ends, unless a step has
// moved the entry to another agent or is moving it now.
func (s *wsSession) waitSwarmEntry(entry *swarmWatchEntry, a *swarm.Agent) {
	go func() {
		a.Wait()
		s.swarmWatchMu.Lock()
		moved := entry.stepping || entry.agent != a
		s.swarmWatchMu.Unlock()
		if moved {
			return
		}
		s.finalizeSwarmEntry(entry, "")
	}()
}

// swarmTurnEnded is the end of a sub-agent's task-level turn. A step to the
// next rung keeps the entry open. Every other end finalizes it.
func (s *wsSession) swarmTurnEnded(entry *swarmWatchEntry, errMsg string) {
	if s.stepSwarmEntry(entry, errMsg) {
		return
	}
	s.finalizeSwarmEntry(entry, errMsg)
}

// stopSwarmWatch ends the watch without a report. A session that closes calls
// it, and so does a daemon that shuts down, before it stops the sub-agents.
//
// 🚨 Without it, the stop of each sub-agent reads as the end of its task. The
// batch then reports itself as finished into a session that is going away,
// and the record that the next start needs is cleared.
func (s *wsSession) stopSwarmWatch() {
	if s == nil {
		return
	}
	s.swarmWatchMu.Lock()
	s.swarmWatchStopped = true
	s.swarmWatchMu.Unlock()
}

// swarmGuardHold reports whether the coordinator should be held back from
// finalizing because it has sub-agents still running — but only ONCE per batch
// (it consumes the nudge). After the single hold the coordinator idles and the
// queued [auto-swarm update] recap re-engages it, so it never spins waiting.
func (s *wsSession) swarmGuardHold() bool {
	_, hold := s.swarmGuardHoldOpen()
	return hold
}

// swarmGuardHoldOpen is swarmGuardHold that also returns the entries the hold
// waits for, read under the same lock, so the list matches the decision.
func (s *wsSession) swarmGuardHoldOpen() ([]*swarmWatchEntry, bool) {
	s.swarmWatchMu.Lock()
	defer s.swarmWatchMu.Unlock()
	if s.swarmGuardNudged {
		return nil, false
	}
	var open []*swarmWatchEntry
	for _, e := range s.swarmWatch {
		if !e.done {
			open = append(open, e)
		}
	}
	if len(open) == 0 {
		return nil, false
	}
	s.swarmGuardNudged = true
	return open, true
}

// finalizeSwarmEntry marks one entry done and, when that completes the batch,
// flushes the recap. Idempotent (first caller wins); errMsg is recorded only on
// the winning call so a turn-level error survives into the recap.
func (s *wsSession) finalizeSwarmEntry(entry *swarmWatchEntry, errMsg string) {
	s.swarmWatchMu.Lock()
	if entry.done || s.swarmWatchStopped {
		s.swarmWatchMu.Unlock()
		return
	}
	entry.done = true
	entry.err = errMsg
	allDone := true
	for _, e := range s.swarmWatch {
		if !e.done {
			allDone = false
			break
		}
	}
	var batch []*swarmWatchEntry
	if allDone {
		batch = s.swarmWatch
		s.swarmWatch = nil
	}
	s.swarmWatchMu.Unlock()
	if len(batch) == 0 {
		return
	}
	s.flushSwarmSummary(batch)
}

// swarmFindingsBatchBudget is the total bytes of sub-agent findings one recap
// will inline, shared across the batch.
//
// It was 1500 bytes PER CHILD, and that was the expensive setting. Inlining is
// paid once, at the uncached input rate, and is then part of the cached prefix
// for the rest of the session. Fetching the remainder with session_inspect is
// paid per call at whatever the whole context costs — in a 200k-token
// conversation roughly $0.50 a call, no matter how few bytes come back. One
// reviewed session spent $3.50, 8.6% of its total, paging two reports of 12 KB
// and 37 KB back through six such calls; inlining both outright would have cost
// about $0.06. Truncating to protect the context spent an order of magnitude
// more money than it saved.
//
// 48 KB is roughly 12k tokens: large enough that a normal batch of review
// reports lands whole, small enough to stay a rounding error against a large
// context. The session_inspect handle remains for anything past it.
const swarmFindingsBatchBudget = 48 << 10

// findingsBudgets divides swarmFindingsBatchBudget across the batch, max-min
// fair: every child gets an equal share, and a child that needs less than its
// share hands the remainder back to the ones that need more. So a single child
// may use the whole budget, while a batch of ten short reports still prints all
// ten in full rather than truncating each at a tenth.
//
// Takes the sizes rather than the entries: the allocation is arithmetic over
// demand and has no business reaching into an agent snapshot to get it.
func findingsBudgets(need []int) []int {
	order := make([]int, len(need))
	for i := range need {
		order[i] = i
	}
	// Smallest need first, so each pass recomputes the share over exactly the
	// children still unsatisfied.
	sort.Slice(order, func(a, b int) bool { return need[order[a]] < need[order[b]] })
	out := make([]int, len(need))
	remaining, left := swarmFindingsBatchBudget, len(need)
	for _, i := range order {
		share := remaining / left
		if need[i] < share {
			share = need[i]
		}
		out[i] = share
		remaining -= share
		left--
	}
	return out
}

// swarmRecapRow is one sub-agent's part of a recap.
type swarmRecapRow struct {
	id   string
	snap swarm.AgentSnapshot
	// missing says that the swarm has no record of the sub-agent. A person
	// removed it, or the retention sweep took it.
	missing bool
	// task is the task the watch recorded, for a snapshot that has none.
	task    string
	turnErr string
	// stopped says that the task did not run to its own end.
	stopped bool
	// resumed says that a person started the sub-agent again after the
	// restart, so it is at work now. It is set with stopped.
	resumed bool
}

// flushSwarmSummary composes the recap describing every sub-agent's outcome and
// injects it via the session queue so the coordinator picks it up at the next
// safe boundary (or immediately, if idle). Phrased as observed state, not a
// fresh user request. Mirrors the legacy TUI formatter verbatim (same i18n
// keys) so operator translations cover both paths.
func (s *wsSession) flushSwarmSummary(batch []*swarmWatchEntry) {
	if len(batch) == 0 {
		return
	}
	s.queueSwarmReport(
		i18n.P("swarm.summary.header", "[auto-swarm update] %d sub-agent(s) finished:", len(batch)),
		batch, "",
		i18n.P("swarm.summary.instruction", "This note reports the state of sub-agents you started. It is not a new user request. Summarize the collective outcome for the user in brief, and reference the agents by id. If any failed, suggest a follow-up. Otherwise confirm completion. Do not start new sub-agents unless the user asks."),
	)
}

// queueSwarmReport writes one report and queues it. done holds the finished
// entries, which the report closes and books. openBlock names entries that
// stay open, and it goes before the instruction. A stall notice has no done
// entries, so it closes nothing and books nothing.
func (s *wsSession) queueSwarmReport(header string, done []*swarmWatchEntry, openBlock, instruction string) {
	rows := make([]swarmRecapRow, len(done))
	ids := make([]string, len(done))
	for i, e := range done {
		rows[i] = swarmRecapRow{id: e.agent.ID, snap: e.agent.Snapshot(), task: e.task, turnErr: e.err}
		ids[i] = e.agent.ID
	}
	text, spent := swarmRecapText(header, rows, openBlock+s.savingLinesFor(rows)+instruction)
	// 🔑 The batch ended here, so its spend is booked here, once. A recap can
	// wait in the queue for a long time, and a daemon that stops while it
	// waits must not lose what the batch cost.
	if s.agent != nil {
		s.bookDelegated(spent)
		// The child keeps running after its recap, and in-flight spend reads
		// its usage. Marking the booked figure keeps it out of both totals.
		// rows[i] is done[i], because the loop above builds one from the
		// other. The mark stays inside this block, so nothing is marked
		// booked when no session booked it.
		for i, e := range done {
			e.agent.MarkBooked(rows[i].snap.Usage)
		}
	}
	// 🔑 The wait is recorded before the text is queued. An idle session takes
	// the text into a turn inside queueFrom, and the end of that turn clears
	// the wait.
	s.awaitSwarmRecap(text, ids)
	s.queueFrom(ctrlproto.QueueSourceSwarmRecap, text)
}

// swarmRecapText writes one recap: the header, a block for each sub-agent,
// the cost of the batch, and the instruction.
//
// 🔑 It books nothing. spent is what each sub-agent used, and the caller
// decides whether to book it. A batch that ends books it once
// (flushSwarmSummary). A restart writes the recap of one batch again for each
// start that finds it still waiting, so a writer that booked would count the
// batch once for each.
func swarmRecapText(header string, rows []swarmRecapRow, instruction string) (text string, spent []core.Spend) {
	var sb strings.Builder
	sb.WriteString(header)
	sb.WriteString("\n\n")
	// Snapshot once per entry: Findings is consulted for the budget split and
	// again when rendering, and a live child could otherwise answer the two
	// calls differently — allocating against one report and printing another.
	need := make([]int, len(rows))
	for i, r := range rows {
		need[i] = len(r.snap.Findings())
	}
	budgets := findingsBudgets(need)
	var batchUsage provider.Usage
	for idx, r := range rows {
		if r.missing {
			sb.WriteString(i18n.P("swarm.summary.agent_missing", "%d. agent %s, status: no record. terva does not have the files of this sub-agent now", idx+1, r.id))
			sb.WriteString("\n\n")
			continue
		}
		snap := r.snap
		// The snapshot's own Err and the batch entry's turn error are two ways
		// the same task can have failed; either one makes "completed" a lie.
		turnErr := snap.Err
		if turnErr == "" {
			turnErr = r.turnErr
		}
		status := snap.RecapStatus(turnErr)
		switch {
		case r.resumed:
			status = i18n.P("swarm.summary.status_resumed", "stopped by the restart, and at work again because a person started it again")
		case r.stopped:
			status = i18n.P("swarm.summary.status_stopped", "stopped before the task finished")
		}
		// What this child spent, for the session that ordered it and for the
		// closing line. A failed child still counts: it spent real money
		// before it died, and the whole point of this is that the
		// coordinator's record match what its decisions cost.
		//
		// The figure is the child's cumulative, so the session adds it and
		// does not diff it. That is safe because a batch entry is finalised
		// once (trackSwarmAgent's two finalisers are idempotent), so a batch
		// ends once.
		//
		// A sub-agent that changed model has one part for each route, so each
		// part books on the route that spent it.
		if u := snap.Usage; u != (provider.Usage{}) {
			batchUsage = batchUsage.Add(u)
			spent = append(spent, swarmSpendParts(snap)...)
		}
		task := snap.Task
		if task == "" {
			task = r.task
		}
		sb.WriteString(i18n.P("swarm.summary.agent_line", "%d. agent %s, status: %s", idx+1, snap.ID, status))
		sb.WriteByte('\n')
		if snap.Persona != "" {
			sb.WriteString(i18n.P("swarm.summary.persona", "   persona: %s", snap.Persona))
			sb.WriteByte('\n')
		}
		sb.WriteString(i18n.P("swarm.summary.task", "   task: %s", truncateForSummary(task, 240)))
		sb.WriteByte('\n')
		// Where this child's files actually are. Only for a LEASED worktree: an
		// agent that shared the host tree has a Dir equal to the coordinator's
		// own cwd, and printing that would invite a pointless second copy of
		// every path. The lease survives the child (release keeps the worktree
		// for review — carrier_swarm_worktree.go), so the path is still live
		// when the coordinator reads this.
		//
		// The system prompt says what the path MEANS
		// (build.SwarmWorktreeSystemAddendum); this is the per-agent value that
		// makes the rule actionable. Without it a coordinator told "the files
		// are in the sub-agent's worktree" still has nowhere to look.
		if snap.Leased && snap.Dir != "" {
			sb.WriteString(i18n.P("swarm.summary.worktree", "   worktree: %s. The sub-agent wrote its files in this directory, not in your working directory", snap.Dir))
			sb.WriteByte('\n')
		}
		// What this one cost. Delegation is the only action whose price is
		// unbounded by the coordinator's own turn, and the recap is where a
		// coordinator learns the outcome — so it is where the price belongs.
		if snap.Usage.CostUSD > 0 {
			sb.WriteString(i18n.P("swarm.summary.cost", "   cost: $%.4f", snap.Usage.CostUSD))
			sb.WriteByte('\n')
		}
		// A step to the next rung (swarm_step_up). The row names both routes
		// and the reason, so the coordinator knows which model gave the
		// findings below and why the cost is higher.
		if st := snap.Step; st != nil {
			if st.Refused != "" {
				sb.WriteString(i18n.P("swarm.summary.step_refused", "   step-up: refused. The step to %s did not run (%s). The reason for the step: %s", st.To, truncateForSummary(st.Refused, 240), st.Reason))
			} else {
				sb.WriteString(i18n.P("swarm.summary.step", "   step-up: moved from %s to %s, because %s", st.From, st.To, st.Reason))
			}
			sb.WriteByte('\n')
		}
		if snap.Err != "" {
			sb.WriteString(i18n.P("swarm.summary.error", "   error: %s", truncateForSummary(snap.Err, 240)))
			sb.WriteByte('\n')
		} else if r.turnErr != "" {
			sb.WriteString(i18n.P("swarm.summary.turn_error", "   turn error: %s", truncateForSummary(r.turnErr, 240)))
			sb.WriteByte('\n')
		}
		// The sub-agent's own answer — its findings — not a tail of tool
		// output. For a review specialist this IS the deliverable the
		// coordinator must fold into the report, so the budget is generous;
		// see findingsBudgets for why generous is also the CHEAP option.
		if findings := snap.Findings(); r.stopped {
			// 🔑 A sub-agent that did not finish has no findings. Its newest
			// message can be a line about the next step, so the label says
			// what the text is.
			if findings == "" {
				sb.WriteString(i18n.P("swarm.summary.stopped_no_message", "   last message before the stop: none"))
			} else {
				sb.WriteString(i18n.P("swarm.summary.stopped_message", "   last message before the stop: %s", truncateForSummary(findings, budgets[idx])))
			}
			sb.WriteByte('\n')
		} else if findings != "" {
			sb.WriteString(i18n.P("swarm.summary.findings", "   findings: %s", truncateForSummary(findings, budgets[idx])))
			sb.WriteByte('\n')
		} else {
			// Say it plainly. Printing nothing here reads as "findings omitted
			// for brevity" — a coordinator has no way to tell an absent field
			// from an empty one, and the old tail fallback existed precisely
			// because silence looked worse than noise. Silence is not the
			// alternative; a statement is.
			sb.WriteString(i18n.P("swarm.summary.no_findings", "   findings: none. This sub-agent produced no answer"))
			sb.WriteByte('\n')
		}
		// Structured-deliverable verdict (schema spawns only): the free-text
		// findings above can read fine while the machine contract silently
		// failed, so the coordinator is told explicitly which it got. Ported
		// from the deleted modes twin, where c7c22551 had landed it in code
		// nothing called — this recap never said it in production before.
		if len(snap.Deliverable) > 0 {
			sb.WriteString(i18n.P("swarm.summary.deliverable_ok", "   deliverable: validated structured report, %d bytes. The full JSON is on the tasks surface", len(snap.Deliverable)))
			sb.WriteByte('\n')
		} else if snap.DeliverableError != "" {
			sb.WriteString(i18n.P("swarm.summary.deliverable_err", "   deliverable: the contract is not met: %s", truncateForSummary(snap.DeliverableError, 240)))
			sb.WriteByte('\n')
		}
		// The retrieval handle for the findings the 1500-byte budget cut off:
		// the agent id doubles as a session_inspect id (S1 — coordinators
		// otherwise guess it is a project session id and hit "no such
		// session"). Only when the child actually has a transcript.
		if snap.SessionPath != "" {
			sb.WriteString(i18n.P("swarm.summary.inspect", "   full transcript: session_inspect with session_id %q. The id names a sub-agent, not a project session. Expand the #n of an event for its complete text", snap.ID))
			sb.WriteByte('\n')
		}
		sb.WriteString("\n")
	}
	// The batch total, last, where a reader lands. One run measured $24.49 of
	// delegated spend against a launching session that recorded $5.36 — the
	// coordinator could have reported the small number in good faith.
	if batchUsage.CostUSD > 0 {
		sb.WriteString(i18n.P("swarm.summary.batch_cost", "Batch cost: $%.4f across %d sub-agent(s), spent on the credentials of this session.", batchUsage.CostUSD, len(rows)))
		sb.WriteString("\n")
	}
	// Which models the batch ran on, and what each one spent. A coordinator
	// that asked for a cheap tier learns here whether it got one.
	if lines := swarmRouteLines(spent); lines != "" {
		sb.WriteString(lines)
		sb.WriteString("\n")
	}
	if batchUsage.CostUSD > 0 || len(spent) > 0 {
		sb.WriteString("\n")
	}
	sb.WriteString(instruction)
	return sb.String(), spent
}

// swarmSpendParts divides what one sub-agent spent by the route that spent
// it. The parts sum to the snapshot's usage.
//
// 🔑 The sum is checked and not assumed. A backend whose running figure
// dropped leaves routes that sum to more than the usage, and the session must
// book what the sub-agent reports and no more. The whole usage then goes on
// the route the sub-agent runs on now, with the largest prompt of any route.
// The same happens for a snapshot with usage and no routes, which a test
// builds by hand.
func swarmSpendParts(snap swarm.AgentSnapshot) []core.Spend {
	var (
		parts     []core.Spend
		sum       provider.Usage
		maxPrompt int
	)
	for _, r := range snap.Routes {
		maxPrompt = max(maxPrompt, r.MaxPromptTokens)
		if r.Usage == (provider.Usage{}) {
			continue
		}
		sum = sum.Add(r.Usage)
		parts = append(parts, core.Spend{
			Role:            core.SpendSubAgent,
			Route:           core.SpendRoute{Provider: r.Provider, Model: r.Model, Effort: r.Reasoning},
			Usage:           r.Usage,
			MaxPromptTokens: r.MaxPromptTokens,
		})
	}
	if len(parts) > 0 && sameSpendFigure(sum, snap.Usage) {
		return parts
	}
	return []core.Spend{{
		Role:            core.SpendSubAgent,
		Route:           core.SpendRoute{Provider: snap.Provider, Model: snap.Model, Effort: snap.Reasoning},
		Usage:           snap.Usage,
		MaxPromptTokens: maxPrompt,
	}}
}

// sameSpendFigure reports whether two usages hold the same tokens and the same
// price. The price is a sum of floats, so a difference below a hundredth of a
// cent is rounding.
func sameSpendFigure(a, b provider.Usage) bool {
	d := a.CostUSD - b.CostUSD
	return a.InputTokens == b.InputTokens && a.OutputTokens == b.OutputTokens &&
		a.CacheReadTokens == b.CacheReadTokens && a.CacheWriteTokens == b.CacheWriteTokens &&
		d < 1e-4 && d > -1e-4
}

// swarmRouteLines names each route of a batch and what the batch spent on it,
// one line for each route under a header. It returns "" for a batch that spent
// nothing.
func swarmRouteLines(spent []core.Spend) string {
	var ledger core.SpendLedger
	for _, sp := range spent {
		ledger.Book(sp)
	}
	rows := ledger.Rows()
	if len(rows) == 0 {
		return ""
	}
	lines := []string{i18n.P("swarm.summary.route_header", "Spend by route:")}
	for _, r := range rows {
		lines = append(lines, i18n.P("swarm.summary.route_line", "- %s: %s for %d sub-agent(s)", tools.RouteLabel(r.Route()), tools.SpendFigure(r.Usage), r.Count))
	}
	return strings.Join(lines, "\n")
}

// truncateForSummary bounds a recap field, ellipsizing overflow.
func truncateForSummary(str string, n int) string {
	str = strings.TrimSpace(str)
	if len(str) <= n {
		return str
	}
	return str[:n-3] + "..."
}

// bookDelegated books a finished batch's spend against this session. The
// booking fires no EvUsage, so the goal's cost cap reads the new total here.
// Otherwise a turn that only waits on sub-agents could spend past the cap
// until it ends.
func (s *wsSession) bookDelegated(spent []core.Spend) {
	for _, sp := range spent {
		s.agent.RecordSpend(sp)
	}
	if len(spent) > 0 {
		s.goalUsage(s.agent.Cost().CostUSD)
	}
}
