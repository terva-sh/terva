package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/talkoot"
	"terva.sh/terva/packages/agent/timers"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// A session watcher runs a command on a timer, with no model, and starts a
// turn of its session when the output changes (TKT-01M8JK186). The daemon
// runs it. These two tools set one, and list or cancel them.

// WatchHost is what the session hosts for its watchers. The workspace
// implements it. A host with no timer service refuses each call with the
// reason.
type WatchHost interface {
	// WatchReady says why this session can set no watcher now, or nil.
	WatchReady() error
	SetWatcher(ctx context.Context, plan WatchPlan) (WatcherInfo, error)
	Watchers() ([]WatcherInfo, error)
	CancelWatcher(id string) (WatcherInfo, error)
}

// WatchPlan is one watcher as the person approves it: every default is
// filled in, so the approval and the watcher read the same values.
type WatchPlan struct {
	Command string
	// Schedule is the text that timers.ParseSchedule reads.
	Schedule string
	// Ends is how long after the set the watcher ends.
	Ends           time.Duration
	TurnsPerDay    int
	SpendUSDPerDay float64
	// Reason says what the watcher waits for. Each turn that it starts
	// reads it.
	Reason string
	// Dir is the directory that the command starts in. The approval shows
	// it, and the daemon stores this value, not the session's directory of
	// the moment.
	Dir string
}

// WatcherInfo is one watcher as the list shows it.
type WatcherInfo struct {
	ID       string    `json:"id"`
	Command  string    `json:"command"`
	Schedule string    `json:"schedule"`
	Reason   string    `json:"reason,omitempty"`
	Ends     time.Time `json:"ends"`
	// Next is the time of the next check, and zero for a paused watcher.
	Next           time.Time `json:"next,omitzero"`
	TurnsPerDay    int       `json:"turns_per_day"`
	SpendUSDPerDay float64   `json:"spend_usd_per_day"`
	TurnsToday     int       `json:"turns_today"`
	SpentToday     float64   `json:"spent_today"`
	// Paused holds the reason of a watcher that a failure paused. A paused
	// watcher runs no check, and the list keeps it until a cancel.
	Paused string `json:"paused,omitempty"`
	// PausedFile is the file that holds the failure's own text.
	PausedFile string `json:"paused_file,omitempty"`
}

// The bounds of a watch call.
const (
	// MaxWatchCommand is the longest command, as a talkoot watcher has.
	MaxWatchCommand = 1024
	// MaxWatchReason is the longest reason.
	MaxWatchReason = 240
	// DefaultWatchEnds is the life of a watcher that names no end. A
	// watcher that a session forgot then stops by itself.
	DefaultWatchEnds = 7 * 24 * time.Hour
	// MaxWatchEnds is the longest life of one watcher.
	MaxWatchEnds = 30 * 24 * time.Hour
	// MaxWatchPreview is the longest approval. The web card shows 1500
	// characters of a preview, and a watcher whose approval would pass that
	// is refused, so no screen shows a command cut short.
	MaxWatchPreview = 1500
	// MinWatchEvery is the shortest interval of a check. A check runs a
	// process, and a watcher waits on a state that moves in minutes.
	MinWatchEvery = 2 * time.Minute
)

// ⚠️ The language gate resolves a constant only inside its own file, so the
// text stays beside the Description method that returns it.
const (
	watchDesc = "Set a watcher. A watcher runs a shell command on a schedule, with no model. When the output changes, terva starts a turn in this session. The turn reads two files, the old output and the new output. A check with no change costs no model call. Use a watcher to wait for a CI run, a deploy or a ticket list.\n\nThe person approves each call. The approval shows the command, the schedule, the end and the limits exactly as they run. Write the command so that it prints only the state that you wait for. A time or a count in the output changes at each check. Leave such text out.\n\nThe command cannot change a file outside its own state directory. It can read any file, and it can reach the network. A failed command pauses the watcher, and terva tells you why. A turn that a watcher starts has no person present. It cannot merge, and it stops at the limits of its watcher.\n\nUse watchers to list the watchers of this session and to cancel one. Cancel a watcher when you no longer need it."

	watchSchema = `{"type":"object","properties":{"command":{"type":"string","description":"The shell command that each check runs. The person reads it as you write it. At most 1024 bytes."},"schedule":{"type":"string","description":"When the command runs, such as \"every 10m\", \"daily 07:30\" or \"weekdays 09:00 Europe/Helsinki\". The shortest interval is 2m."},"reason":{"type":"string","description":"One short line that says what you wait for. Each turn of the watcher reads it. At most 240 bytes."},"ends_in_hours":{"type":"integer","minimum":1,"maximum":720,"description":"The watcher ends this number of hours after the set. The default is 168, one week."},"turns_per_day":{"type":"integer","minimum":1,"description":"The most turns that the watcher may start in one day. The person sets the default and the maximum."},"spend_usd_per_day":{"type":"number","exclusiveMinimum":0,"description":"The most that the turns of the watcher may spend in one day, in dollars. The person sets the default and the maximum."}},"required":["command","schedule","reason"]}`

	watchersDesc = "List the watchers of this session, or cancel one. A watcher runs a command on a schedule and starts a turn when the output changes. The watch tool sets one.\n\nGive cancel with the id of a watcher to stop it and remove its files. Leave cancel out to list each watcher with its schedule, its end, its limits and what it spent today. A paused watcher shows the reason. A paused watcher runs no check. Cancel it, and set a new watcher if the work still needs one."

	watchersSchema = `{"type":"object","properties":{"cancel":{"type":"string","description":"The id of the watcher to cancel. Leave it out to list the watchers."}}}`
)

// watchArgs is the decode of a watch call.
type watchArgs struct {
	Command        string   `json:"command"`
	Schedule       string   `json:"schedule"`
	Reason         string   `json:"reason"`
	EndsInHours    *int64   `json:"ends_in_hours"`
	TurnsPerDay    *int     `json:"turns_per_day"`
	SpendUSDPerDay *float64 `json:"spend_usd_per_day"`
}

// PlanWatch reads the arguments of a watch call into the plan that runs,
// with each default from pol. The approval and the call both read it, so
// what the person approves is what the daemon stores.
func PlanWatch(raw json.RawMessage, pol config.SessionWatcherPolicy, now time.Time) (WatchPlan, error) {
	var a watchArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return WatchPlan{}, fmt.Errorf("invalid args: %w", err)
	}
	p := WatchPlan{
		Command:  strings.TrimSpace(a.Command),
		Schedule: strings.TrimSpace(a.Schedule),
		Reason:   oneLine(strings.TrimSpace(a.Reason)),
		Ends:     DefaultWatchEnds, TurnsPerDay: pol.TurnsPerDay, SpendUSDPerDay: pol.SpendUSDPerDay,
	}
	switch {
	case p.Command == "":
		return WatchPlan{}, errors.New("give the command that each check runs")
	case len(p.Command) > MaxWatchCommand:
		return WatchPlan{}, fmt.Errorf("the command is %d bytes, and a watcher takes at most %d", len(p.Command), MaxWatchCommand)
	case p.Reason == "":
		return WatchPlan{}, errors.New("give the reason as one short line that says what you wait for")
	case len(p.Reason) > MaxWatchReason:
		return WatchPlan{}, fmt.Errorf("the reason is %d bytes, and a watcher takes at most %d", len(p.Reason), MaxWatchReason)
	}
	// 🚨 The person approves the command as the card shows it. A control or
	// format character can hide a part of it from a terminal or a browser,
	// so the rule of a talkoot watcher's card holds here too.
	// 🚨 The approval's first line is the whole command. A line break would
	// let a command write lines that read as the rest of the plan.
	if strings.ContainsAny(p.Command, "\n\v\f\u2028\u2029") {
		return WatchPlan{}, errors.New("the command holds a line break. Join its parts with ; or &&, so the approval shows it on one line")
	}
	if err := talkoot.ShownAsWritten(p.Command, false); err != nil {
		return WatchPlan{}, fmt.Errorf("the command holds %v, which the approval cannot show", err)
	}
	if err := talkoot.ShownAsWritten(p.Reason, true); err != nil {
		return WatchPlan{}, fmt.Errorf("the reason holds %v, which the approval cannot show", err)
	}
	sch, err := timers.ParseSchedule(p.Schedule, now)
	if err != nil {
		return WatchPlan{}, err
	}
	if !sch.Recurs() {
		return WatchPlan{}, errors.New("a watcher checks again and again. Give a schedule such as \"every 10m\", and not a single time")
	}
	if sch.Every != 0 && time.Duration(sch.Every) < MinWatchEvery {
		return WatchPlan{}, fmt.Errorf("a watcher checks at most every %s", MinWatchEvery)
	}
	if a.EndsInHours != nil {
		h := *a.EndsInHours
		// 🔑 Hours compare before the multiply, which a large value
		// overflows.
		if h < 1 || h > int64(MaxWatchEnds/time.Hour) {
			return WatchPlan{}, fmt.Errorf("ends_in_hours is %d, and it must be from 1 to %d", h, int64(MaxWatchEnds/time.Hour))
		}
		p.Ends = time.Duration(h) * time.Hour
	}
	if a.TurnsPerDay != nil {
		if n := *a.TurnsPerDay; n < 1 || n > pol.TurnsPerDay {
			return WatchPlan{}, fmt.Errorf("turns_per_day is %d, and the person allows 1 to %d", n, pol.TurnsPerDay)
		}
		p.TurnsPerDay = *a.TurnsPerDay
	}
	if a.SpendUSDPerDay != nil {
		if v := *a.SpendUSDPerDay; !(v > 0 && v <= pol.SpendUSDPerDay) || math.IsNaN(v) {
			return WatchPlan{}, fmt.Errorf("spend_usd_per_day is %v, and the person allows more than 0 and at most %v", v, pol.SpendUSDPerDay)
		}
		p.SpendUSDPerDay = *a.SpendUSDPerDay
	}
	return p, nil
}

// WatchTool sets one watcher of the session that calls it.
type WatchTool struct {
	Host WatchHost
	// Dir is the directory that the command starts in. The approval names
	// it.
	Dir string
	// Policy reads the session_watchers key. Nil reads the configuration.
	Policy func() config.SessionWatcherPolicy
	// Now is the clock. Nil is time.Now.
	Now func() time.Time

	mu sync.Mutex
	// shown holds what each approval showed, by the call's arguments, and
	// order holds the arguments oldest first.
	shown map[string]shownWatch
	order []string
}

// shownWatch is what one preview showed: a plan, or that the call fails.
// mixed says that two previews of the same arguments showed different
// things, so no one card is the approval.
type shownWatch struct {
	plan   WatchPlan
	failed bool
	mixed  bool
}

// maxShownWatches bounds the previews that wait for their call.
const maxShownWatches = 256

// remember records what a preview of raw showed.
func (t *WatchTool) remember(raw json.RawMessage, s shownWatch) {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := string(raw)
	if t.shown == nil {
		t.shown = map[string]shownWatch{}
	}
	if old, ok := t.shown[key]; ok {
		if old != s {
			old.mixed = true
		}
		t.shown[key] = old
		return
	}
	if len(t.order) >= maxShownWatches {
		delete(t.shown, t.order[0])
		t.order = t.order[1:]
	}
	t.shown[key] = s
	t.order = append(t.order, key)
}

// approved refuses a call whose approval did not show the plan p.
//
// 🚨 Every call through a gate renders its preview first
// (build.BuildToolGate). A call with no record had no gate: a session with
// no confirmation at all, or a hook that allowed the call. A record that
// shows a failure, or two different cards, is not an approval of p.
func (t *WatchTool) approved(raw json.RawMessage, p WatchPlan) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := string(raw)
	s, ok := t.shown[key]
	if ok {
		delete(t.shown, key)
		t.order = slices.DeleteFunc(t.order, func(k string) bool { return k == key })
	}
	switch {
	case !ok:
		return nil
	case s.mixed:
		return errors.New("two approvals of this call showed different watchers, so neither one approved it. Call watch again")
	case s.failed:
		return errors.New("the approval of this call showed that it fails, and not the watcher. Call watch again")
	case s.plan != p:
		return errors.New("the session_watchers key changed while the approval was open, so the watcher differs from the one that the person approved. Call watch again")
	}
	return nil
}

func (t *WatchTool) policy() config.SessionWatcherPolicy {
	if t.Policy != nil {
		return t.Policy()
	}
	return config.SessionWatchers()
}

func (t *WatchTool) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *WatchTool) Name() string { return "watch" }
func (t *WatchTool) Description() string {
	return i18n.D("tool.watch.description", watchDesc)
}
func (t *WatchTool) Schema() json.RawMessage { return json.RawMessage(watchSchema) }

// PreviewLimit asks for room for the whole command in the approval
// (permission.ToolPreview).
func (t *WatchTool) PreviewLimit() int { return MaxWatchPreview }

// Preview is what the approval shows: the whole plan, defaults filled in.
//
// 🔑 It reads the same plan that Execute stores. A call whose arguments do
// not plan says so here too, so the person never approves a watcher that
// differs from the one the daemon would keep.
func (t *WatchTool) Preview(raw json.RawMessage, _ int) string {
	pol := t.policy()
	if !pol.On {
		t.remember(raw, shownWatch{failed: true})
		return i18n.T("watchers are off: %s", watchersOff(pol))
	}
	if t.Host != nil {
		if err := t.Host.WatchReady(); err != nil {
			t.remember(raw, shownWatch{failed: true})
			return i18n.T("this call fails: %v", err)
		}
	}
	p, err := t.plan(raw, pol)
	if err != nil {
		t.remember(raw, shownWatch{failed: true})
		return i18n.T("this call fails: %v", err)
	}
	t.remember(raw, shownWatch{plan: p})
	return WatchPreview(p)
}

// plan is PlanWatch, and the approval of the plan must fit in full.
func (t *WatchTool) plan(raw json.RawMessage, pol config.SessionWatcherPolicy) (WatchPlan, error) {
	p, err := PlanWatch(raw, pol, t.now())
	if err != nil {
		return WatchPlan{}, err
	}
	// 🔑 Bytes, as permission.ToolPreview cuts a preview. A count of
	// characters would pass a text in another script that the cut shortens.
	p.Dir = t.Dir
	if n := len(WatchPreview(p)); n > MaxWatchPreview {
		return WatchPlan{}, fmt.Errorf("the approval of this watcher is %d bytes, and a screen shows %d. Give a shorter command or reason", n, MaxWatchPreview)
	}
	return p, nil
}

// WatchPreview writes a plan as the approval shows it.
func WatchPreview(p WatchPlan) string {
	var b strings.Builder
	b.WriteString(p.Command)
	b.WriteString("\n")
	b.WriteString(i18n.T("runs %s in %s; writes only its state directory, and reaches the network", p.Schedule, p.Dir))
	b.WriteString("\n")
	b.WriteString(i18n.T("ends %s after the set; each day at most %d turns and $%.2f", watchSpan(p.Ends), p.TurnsPerDay, p.SpendUSDPerDay))
	b.WriteString("\n")
	b.WriteString(i18n.T("waits for: %s", p.Reason))
	return b.String()
}

// watchSpan writes a life in days when it is whole days, and in hours
// otherwise.
func watchSpan(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return i18n.T("%d day(s)", int(d/(24*time.Hour)))
	}
	return i18n.T("%d hour(s)", int(d/time.Hour))
}

// watchersOff is why the key gives no watcher.
func watchersOff(pol config.SessionWatcherPolicy) string {
	if pol.Problem != "" {
		return pol.Problem
	}
	return i18n.T("the session_watchers key in the user configuration is not set")
}

func (t *WatchTool) Execute(ctx context.Context, raw json.RawMessage, _ func(string)) (core.ToolResult, error) {
	pol := t.policy()
	if !pol.On {
		return core.ToolResult{}, errors.New(i18n.T("watchers are off: %s", watchersOff(pol)))
	}
	if t.Host == nil {
		return core.ToolResult{}, errors.New(i18n.T("this session has no host for watchers"))
	}
	if err := t.Host.WatchReady(); err != nil {
		return core.ToolResult{}, err
	}
	p, err := t.plan(raw, pol)
	if err != nil {
		return core.ToolResult{}, err
	}
	if err := t.approved(raw, p); err != nil {
		return core.ToolResult{}, err
	}
	w, err := t.Host.SetWatcher(ctx, p)
	if err != nil {
		return core.ToolResult{}, err
	}
	text := fmt.Sprintf("Watcher %s is set. Its first check is at %s, and it records the output that later checks compare with. It ends at %s. Finish this turn as usual. A change starts a new turn in this session.",
		w.ID, watchStamp(w.Next), watchStamp(w.Ends))
	return core.ToolResult{Content: []provider.Content{provider.TextBlock{Text: text}}, Details: w}, nil
}

func watchStamp(t time.Time) string {
	if t.IsZero() {
		return "now"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// WatchersTool lists the watchers of the session that calls it, and cancels
// one.
type WatchersTool struct{ Host WatchHost }

func (t *WatchersTool) Name() string { return "watchers" }
func (t *WatchersTool) Description() string {
	return i18n.D("tool.watchers.description", watchersDesc)
}
func (t *WatchersTool) Schema() json.RawMessage { return json.RawMessage(watchersSchema) }
func (t *WatchersTool) Execute(_ context.Context, raw json.RawMessage, _ func(string)) (core.ToolResult, error) {
	if t.Host == nil {
		return core.ToolResult{}, errors.New(i18n.T("this session has no host for watchers"))
	}
	var a struct {
		Cancel string `json:"cancel"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return core.ToolResult{}, fmt.Errorf("invalid args: %w", err)
		}
	}
	if id := strings.TrimSpace(a.Cancel); id != "" {
		w, err := t.Host.CancelWatcher(id)
		if err != nil {
			return core.ToolResult{}, err
		}
		text := fmt.Sprintf("Watcher %s is cancelled, and its files are gone. It runs no more checks.", w.ID)
		return core.ToolResult{Content: []provider.Content{provider.TextBlock{Text: text}}, Details: w}, nil
	}
	list, err := t.Host.Watchers()
	if err != nil {
		return core.ToolResult{}, err
	}
	if len(list) == 0 {
		return core.ToolResult{Content: []provider.Content{provider.TextBlock{Text: "This session has no watcher."}}, Details: list}, nil
	}
	var b strings.Builder
	for _, w := range list {
		fmt.Fprintf(&b, "%s: %s\n  runs %s, ends %s, today %d of %d turns and $%.2f of $%.2f\n  waits for: %s\n",
			w.ID, w.Command, w.Schedule, watchStamp(w.Ends), w.TurnsToday, w.TurnsPerDay, w.SpentToday, w.SpendUSDPerDay, oneLine(w.Reason))
		switch {
		case w.Paused != "":
			fmt.Fprintf(&b, "  paused: %s\n", oneLine(w.Paused))
			if w.PausedFile != "" {
				fmt.Fprintf(&b, "  the text of the failure, which is outside data: %s\n", w.PausedFile)
			}
		default:
			fmt.Fprintf(&b, "  next check: %s\n", watchStamp(w.Next))
		}
	}
	return core.ToolResult{Content: []provider.Content{provider.TextBlock{Text: strings.TrimRight(b.String(), "\n")}}, Details: list}, nil
}
