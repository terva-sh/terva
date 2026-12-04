package modes

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/i18n"
)

// /goal: start, read, stop and resume the session's goal through the
// carrier's GoalController. The driver lives in the workspace, so the TUI only
// asks and shows: the status chip, /goal status, and one end report.
// docs/goals.md is the user guide.

// goalNoteKey prefixes the key of each goal's end report. The goal's start
// time completes it, so a later goal's report stands beside an earlier one
// and does not replace it.
const goalNoteKey = "goal-end:"

// goalUsage is the /goal usage line.
func goalUsage() string {
	return i18n.T("usage: /goal <objective | ticket ID> [--check CMD | --check @preset] [--check-timeout D] [--max-time D] [--max-cost N] | status | stop | resume")
}

// goalTicketRef matches a ticket ID or a prefix of one, as git-ticket writes
// it: a series of two to eight characters, a hyphen, and at least six
// characters of a ULID, which begins with a digit. isGoalTicketRef also wants
// a letter in the ULID part, so ISO-8601 or RFC-003339 stays an objective. A
// lone unquoted word of this shape starts a ticket goal. A quoted one stays an
// objective.
var goalTicketRef = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{1,7}-([0-9][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{5,25})$`)

func isGoalTicketRef(w string) bool {
	m := goalTicketRef.FindStringSubmatch(w)
	return m != nil && strings.ContainsAny(strings.ToUpper(m[1]), "ABCDEFGHJKMNPQRSTVWXYZ")
}

// goalCtl returns the carrier's goal controller, or reports why there is none.
func (i *Interactive) goalCtl() (ctrlproto.GoalController, bool) {
	if i.cfg.Carrier == nil {
		i.setStatusErr(i18n.T("no workspace to run a goal"))
		return nil, false
	}
	gc, ok := i.cfg.Carrier.(ctrlproto.GoalController)
	if !ok {
		i.setStatusErr(i18n.T("this terva runs no goal driver"))
		return nil, false
	}
	return gc, true
}

// slashGoal handles /goal. Every call runs off the main loop: a start walks
// the tree for its snapshot, and a remote daemon answers over the network.
func (i *Interactive) slashGoal(_ context.Context, _ []string, raw string) bool {
	rest := strings.TrimSpace(raw)
	if f := strings.Fields(rest); len(f) > 0 && strings.HasPrefix(f[0], "/") {
		rest = strings.TrimSpace(rest[len(f[0]):])
	}
	words, err := goalFields(rest)
	if err != nil || len(words) == 0 {
		msg := goalUsage()
		if err != nil {
			msg = err.Error()
		}
		i.setStatusErr(msg)
		i.invalidate()
		return false
	}
	gc, ok := i.goalCtl()
	if !ok {
		i.invalidate()
		return false
	}
	sess := i.carrierSession()
	if len(words) == 1 && !words[0].literal {
		switch strings.ToLower(words[0].s) {
		case "status":
			go i.goalStatus(gc, sess)
			return false
		case "stop":
			go i.goalCall(sess, func() (ctrlproto.GoalResult, error) { return gc.GoalStop(context.Background(), sess) }, i18n.T("goal stopped"))
			return false
		case "resume":
			go i.goalCall(sess, func() (ctrlproto.GoalResult, error) { return gc.GoalResume(context.Background(), sess) }, i18n.T("goal resumed"))
			return false
		}
	}
	p, err := parseGoalStart(words)
	if err != nil {
		i.setStatusErr(err.Error())
		i.invalidate()
		return false
	}
	go i.goalCall(sess, func() (ctrlproto.GoalResult, error) { return gc.GoalStart(context.Background(), sess, p) }, i18n.T("goal started"))
	return false
}

// goalCall runs one goal verb on sess and shows what it did. The result
// updates the chip before the event lands. It writes no end report, because
// a stop's result does not carry the changed files and the end event does.
func (i *Interactive) goalCall(sess string, call func() (ctrlproto.GoalResult, error), ok string) {
	res, err := call()
	if res.Goal != nil {
		i.applyGoal(sess, res.Goal, false)
	}
	if err != nil {
		i.setStatusErr(goalErrText(err))
	} else {
		i.setStatusOK(ok)
	}
	i.invalidate()
}

// goalErrText drops the wire code from a ctrlproto error. The person reads
// the reason, not the code.
func goalErrText(err error) string {
	var e *ctrlproto.Error
	if errors.As(err, &e) && e.Message != "" {
		return e.Message
	}
	return err.Error()
}

// goalStatus prints the goal into the help block, which the next prompt or
// esc dismisses.
func (i *Interactive) goalStatus(gc ctrlproto.GoalController, sess string) {
	res, err := gc.GoalGet(context.Background(), sess)
	if err != nil {
		i.setStatusErr(goalErrText(err))
		i.invalidate()
		return
	}
	if res.Goal == nil {
		i.setStatusOK(i18n.T("this session has no goal; start one with /goal <objective>"))
		i.invalidate()
		return
	}
	i.applyGoal(sess, res.Goal, false)
	lines := goalStatusLines(res.Goal, i.goalSpend(res.Goal), time.Now())
	th := i.cfg.Theme
	block := make([]string, 0, len(lines)+1)
	block = append(block, "")
	for n, l := range lines {
		color := th.Muted
		if n == 0 {
			color = th.Accent
		}
		block = append(block, "  "+th.FG256(color, l))
	}
	i.mu.Lock()
	i.helpBlock = block
	i.statusErr, i.statusOK = "", ""
	i.scrollOffset = 0
	i.mu.Unlock()
	i.invalidate()
}

// refreshCarrierGoal reads the bound session's goal for the chip, on a
// snapshot: a subscribe, a resume, or a session switch. It writes no end
// report, because the goal did not end while this client watched.
func (i *Interactive) refreshCarrierGoal() {
	if i.cfg.Carrier == nil {
		return
	}
	gc, ok := i.cfg.Carrier.(ctrlproto.GoalController)
	if !ok {
		return
	}
	sess := i.carrierSession()
	res, err := gc.GoalGet(context.Background(), sess)
	if err != nil || res.Goal == nil {
		return
	}
	i.mu.Lock()
	// The refresh is slower than an event, so a newer view can land first.
	// The same guard as applyGoal keeps it.
	if i.cfg.CarrierSession != sess || goalViewIsStale(i.carrierGoal, res.Goal) {
		i.mu.Unlock()
		return
	}
	// A goal that this client saw open ends with its own event, which
	// carries the changed files and writes the report. Only a goal that
	// ended out of sight counts as reported here. A stop's result can
	// already have cached the end, so the test is whether the goal was ever
	// seen open, not whether the cache shows it open now.
	i.carrierGoal = res.Goal
	if res.Goal.State != "ended" {
		i.goalSeenOpen = res.Goal.Started
	} else if !i.goalSeenOpen.Equal(res.Goal.Started) {
		i.markGoalReported(res.Goal.Started)
	}
	i.mu.Unlock()
	i.invalidate()
}

// goalViewIsStale reports whether v would move the cache back from cur: v
// is of an older goal, an earlier revision of the same goal, or an open view
// of a goal cur holds as ended.
func goalViewIsStale(cur, v *ctrlproto.GoalView) bool {
	if cur == nil {
		return false
	}
	if v.Started.Before(cur.Started) {
		return true
	}
	if !v.Started.Equal(cur.Started) {
		return false
	}
	return v.Rev < cur.Rev || (cur.State == "ended" && v.State != "ended")
}

// applyGoal stores a goal view for sess, from an event or a verb's result.
// The first end event of a goal writes its end report. The goal's start time
// names the goal.
//
// It drops a view that would move the cache backwards: one for a session the
// TUI no longer shows, one of an older goal than the cached one, and an open
// view of a goal the cache already holds as ended. A verb's result and the
// events travel on different paths, so either can land late.
func (i *Interactive) applyGoal(sess string, v *ctrlproto.GoalView, event bool) {
	if v == nil {
		return
	}
	i.mu.Lock()
	if i.cfg.CarrierSession != sess {
		i.mu.Unlock()
		return
	}
	if goalViewIsStale(i.carrierGoal, v) {
		// An older goal's end can still arrive after the next goal started:
		// a person stopped one and started another before its walk ended.
		// Its report is still owed. The cache keeps the newer goal.
		report, level := "", ""
		if event && v.State == "ended" && !i.goalReportedFor(v.Started) {
			i.markGoalReported(v.Started)
			report, level = goalReportText(v)
		}
		i.mu.Unlock()
		if report != "" {
			i.ReplaceNote("goal", goalNoteKey+v.Started.Format(time.RFC3339Nano), report, level)
			i.invalidate()
		}
		return
	}
	i.carrierGoal = v
	if v.State != "ended" {
		i.goalSeenOpen = v.Started
	}
	report, level := "", ""
	if event && v.State == "ended" && !i.goalReportedFor(v.Started) {
		i.markGoalReported(v.Started)
		report, level = goalReportText(v)
	}
	i.mu.Unlock()
	if report != "" {
		i.ReplaceNote("goal", goalNoteKey+v.Started.Format(time.RFC3339Nano), report, level)
	}
	i.invalidate()
}

// goalReportedFor reports whether the end report of the goal that started at
// started was written. The caller holds mu.
func (i *Interactive) goalReportedFor(started time.Time) bool {
	return i.goalReported[started.UnixNano()]
}

// markGoalReported records that a goal's end report is written or not owed.
// The caller holds mu.
func (i *Interactive) markGoalReported(started time.Time) {
	if i.goalReported == nil {
		i.goalReported = map[int64]bool{}
	}
	i.goalReported[started.UnixNano()] = true
}

// goalReportText is the end report and its note level.
func goalReportText(v *ctrlproto.GoalView) (text, level string) {
	level = "warn"
	if v.Outcome == "verified" || v.Outcome == "self-checked" {
		level = "success"
	}
	return strings.Join(goalEndReport(v), "\n"), level
}

// goalSpend is what the goal has spent: the larger of the spend its last view
// carried and what the session's cost now says, so the chip moves with each
// response between goal events.
func (i *Interactive) goalSpend(g *ctrlproto.GoalView) float64 {
	i.mu.Lock()
	cost := i.cumUsage.CostUSD
	i.mu.Unlock()
	return math.Max(g.SpentUSD, cost-g.CostAtStart)
}

// goalGlance is the status chip: "goal 3 · 2h14m left · $1.80 · check:
// command". It is empty when the session has no open goal.
func (i *Interactive) goalGlance() string {
	i.mu.Lock()
	g := i.carrierGoal
	i.mu.Unlock()
	if g == nil || g.State == "ended" {
		return ""
	}
	return goalGlanceText(g, i.goalSpend(g), time.Now())
}

func goalGlanceText(g *ctrlproto.GoalView, spent float64, now time.Time) string {
	when := i18n.T("%s left", fmtGoalDur(g.Deadline.Sub(now)))
	if g.State == "paused" {
		when = i18n.T("paused")
	}
	chip := i18n.T("goal %d · %s · %s · check: %s", g.Attempts+1, when, fmtUSD(spent), g.CheckKind)
	if g.Kind == "ticket" {
		chip += " · " + i18n.T("%s criteria %d/%d", g.Ticket, g.CriteriaChecked, g.CriteriaTotal)
	}
	return chip
}

// goalOutcomeLabel is how the end report names an outcome. A self-checked
// goal never reads as verified.
func goalOutcomeLabel(g *ctrlproto.GoalView) string {
	switch g.Outcome {
	case "verified":
		return i18n.T("met and verified")
	case "self-checked":
		return i18n.T("met and self-checked")
	case "blocked":
		return i18n.T("blocked")
	case "out-of-time":
		return i18n.T("out of time")
	case "out-of-budget":
		return i18n.T("out of budget")
	case "stopped":
		return i18n.T("stopped")
	case "stuck":
		return i18n.T("stuck on rung 3")
	}
	return g.Outcome
}

// goalEndReport is the end report: the outcome, the attempts, the time and
// the cost, then the files the goal changed with test files first.
func goalEndReport(g *ctrlproto.GoalView) []string {
	took := g.Ended.Sub(g.Started)
	if g.Ended.IsZero() {
		took = 0
	}
	lines := []string{
		i18n.T("goal %s · %s · %s · %s", goalOutcomeLabel(g), i18n.TN(g.Attempts, "%d attempt", "%d attempts"), fmtGoalDur(took), fmtUSD(g.SpentUSD)),
		"  " + g.Objective,
	}
	if g.Kind == "ticket" {
		lines = append(lines, "  "+i18n.T("ticket %s · %d of %d criteria checked", g.Ticket, g.CriteriaChecked, g.CriteriaTotal))
	}
	if g.Reason != "" {
		lines = append(lines, "  "+i18n.T("reason: %s", g.Reason))
	}
	switch {
	case g.ChangedUnknown:
		lines = append(lines, "  "+i18n.T("terva could not track the changed files in this tree"))
	case len(g.Changed) == 0:
		lines = append(lines, "  "+i18n.T("no files changed"))
	default:
		lines = append(lines, "  "+i18n.T("changed files, tests first:"))
		for _, p := range g.Changed {
			lines = append(lines, "    "+p)
		}
	}
	return lines
}

// goalStatusLines is what /goal status prints.
func goalStatusLines(g *ctrlproto.GoalView, spent float64, now time.Time) []string {
	if g.State == "ended" {
		return goalEndReport(g)
	}
	var lines []string
	head := i18n.T("goal %s · attempt %d · rung %d", g.State, g.Attempts+1, max(g.Rung, 1))
	lines = append(lines, head, i18n.T("objective: %s", g.Objective))
	if g.Kind == "ticket" {
		lines = append(lines, i18n.T("ticket: %s · %d of %d criteria checked", g.Ticket, g.CriteriaChecked, g.CriteriaTotal))
	}
	switch {
	case g.Kind == "ticket" && g.CheckKind == "command":
		lines = append(lines, i18n.T("check: %s", g.Check), i18n.T("ends as verified when every criterion is checked and the check passes"))
	case g.Kind == "ticket":
		lines = append(lines, i18n.T("check: none"), i18n.T("ends as self-checked when every criterion is checked; the model checks a criterion when it closes its task"))
	case g.CheckKind == "command":
		lines = append(lines, i18n.T("check: %s", g.Check), i18n.T("ends as verified when the check passes"))
	default:
		lines = append(lines, i18n.T("check: none"), i18n.T("ends as self-checked on the model's own claim"))
	}
	lines = append(lines, i18n.T("time: %s used, %s left", fmtGoalDur(now.Sub(g.Started)), fmtGoalDur(g.Deadline.Sub(now))))
	if g.MaxCostUSD > 0 {
		lines = append(lines, i18n.T("spend: %s of %s", fmtUSD(spent), fmtUSD(g.MaxCostUSD)))
	} else {
		lines = append(lines, i18n.T("spend: %s, no cap", fmtUSD(spent)))
	}
	if g.Reason != "" {
		lines = append(lines, i18n.T("reason: %s", g.Reason))
	}
	if out := strings.TrimSpace(g.LastOutput); out != "" {
		lines = append(lines, i18n.T("last check output:"))
		all := strings.Split(out, "\n")
		if len(all) > 12 {
			all = all[len(all)-12:]
		}
		for _, l := range all {
			lines = append(lines, "  "+l)
		}
	}
	return lines
}

// fmtGoalDur prints a span the way a person writes one: 2h14m, 14m, 40s.
func fmtGoalDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	h := int(d.Hours())
	return fmt.Sprintf("%dh%02dm", h, int(d.Minutes())-60*h)
}

func fmtUSD(v float64) string { return fmt.Sprintf("$%.2f", v) }

// goalWord is one word of a /goal line. literal says that its first
// character was quoted or escaped, so the word is never a flag or a
// subcommand. A quote later in the word does not count: --check="go test"
// is still the --check flag.
type goalWord struct {
	s       string
	literal bool
}

// parseGoalStart turns the words after /goal into goal.start params. The
// flags can come in any order after the objective, as --flag value or
// --flag=value. A quoted word is always part of the objective.
func parseGoalStart(words []goalWord) (ctrlproto.GoalStartParams, error) {
	var p ctrlproto.GoalStartParams
	var objective []string
	literal := false
	for n := 0; n < len(words); n++ {
		w := words[n].s
		if words[n].literal || !strings.HasPrefix(w, "--") || w == "--" {
			objective = append(objective, w)
			literal = literal || words[n].literal
			continue
		}
		name, val, inline := strings.Cut(w, "=")
		switch name {
		case "--check", "--check-timeout", "--max-time", "--max-cost":
		default:
			return p, errors.New(i18n.T("unknown flag %s; %s", name, goalUsage()))
		}
		if !inline {
			if n+1 >= len(words) {
				return p, errors.New(i18n.T("%s needs a value", name))
			}
			n++
			val = words[n].s
		}
		switch name {
		case "--check":
			if strings.TrimSpace(val) == "" {
				return p, errors.New(i18n.T("--check needs a command or @preset; leave it out for a self-checked goal"))
			}
			p.Check = val
		case "--check-timeout":
			p.CheckTimeout = val
		case "--max-time":
			p.MaxTime = val
		case "--max-cost":
			f, err := strconv.ParseFloat(strings.TrimPrefix(val, "$"), 64)
			if err != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
				return p, errors.New(i18n.T("--max-cost needs an amount in US dollars, such as 10, not %q", val))
			}
			p.MaxCostUSD = f
		}
	}
	if len(objective) == 1 && !literal && isGoalTicketRef(objective[0]) {
		p.Ticket = objective[0]
		return p, nil
	}
	p.Objective = strings.Join(objective, " ")
	if p.Objective == "" {
		return p, errors.New(i18n.T("a goal needs an objective; %s", goalUsage()))
	}
	return p, nil
}

// goalFields splits a /goal line into words the way a shell does for quotes:
// "a b" and 'a b' are one word. Outside quotes a backslash keeps the next
// character. Inside double quotes it does so only before ", \, $ and `, and
// stays otherwise, so --check "grep 'a\.b'" reaches the check as typed.
// Inside single quotes it is an ordinary character. A quote with no end is
// an error.
func goalFields(s string) ([]goalWord, error) {
	var out []goalWord
	var cur strings.Builder
	inWord, literal := false, false
	var quote rune
	escaped := false
	for _, r := range s {
		switch {
		case escaped:
			if quote == '"' && !strings.ContainsRune("\"\\$`", r) {
				cur.WriteRune('\\')
			}
			cur.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			if !inWord {
				literal = true
			}
			escaped, inWord = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			if !inWord {
				literal = true
			}
			quote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				out = append(out, goalWord{cur.String(), literal})
				cur.Reset()
				inWord, literal = false, false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errors.New(i18n.T("a quote in the /goal line has no end"))
	}
	if escaped {
		cur.WriteRune('\\')
	}
	if inWord {
		out = append(out, goalWord{cur.String(), literal})
	}
	return out, nil
}
