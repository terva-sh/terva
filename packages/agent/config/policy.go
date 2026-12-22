package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/envcompat"
	"terva.sh/terva/packages/provider"
)

// Policy derived from config. These read config and nothing else, so they
// belong beside it rather than in whatever host happened to need them first.

// AutoCompactPolicy reads the live `auto_compact` knob from config for
// core's threshold checks. Called per check (like AutoSwarmEnabled), so
// a config edit applies to the running session without a rebuild. The
// raw string passes through; core validates and falls back to "steps"
// on anything unknown.
func AutoCompactPolicy() core.AutoCompactMode {
	cfg, err := LoadConfig()
	if err != nil {
		return core.AutoCompactSteps
	}
	return core.AutoCompactMode(strings.ToLower(strings.TrimSpace(cfg.AutoCompact)))
}

// AutoSwarmEnabled reads the current auto-swarm flag from config.
// Used by the swarm_spawn tool at call time to gate execution.
func AutoSwarmEnabled() bool {
	cfg, err := LoadConfig()
	if err != nil {
		return false
	}
	return cfg.AutoSwarmEnabled != nil && *cfg.AutoSwarmEnabled
}

// SwarmDefaultTier reads the user's swarm_default_tier as it was written,
// trimmed and in lower case. It reads the user layer alone, as LoadConfig
// does, so a project cannot set it. The caller decides whether the value
// names a tier: tools.SwarmDefaultTier does that, and `terva models tiers`
// reports a value that names none.
func SwarmDefaultTier() string {
	cfg, err := LoadConfig()
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(cfg.SwarmDefaultTier))
}

// The values of swarm_posture.
const (
	SwarmPostureParallel     = "parallel"
	SwarmPostureOrchestrator = "orchestrator"
	SwarmPostureDelegate     = "delegate"
)

// DelegatePostureActive reports whether a new session's prompt would hold
// the delegate text: the posture is delegate, and auto_swarm_enabled and
// auto_swarm_nudge are both on. A report of the cheap fallback reads this,
// and not the posture alone, because a session with the nudge off holds no
// posture and so takes no fallback.
func DelegatePostureActive() bool {
	return AutoSwarmEnabled() && AutoSwarmNudgeEnabled() && SwarmPosture() == SwarmPostureDelegate
}

// SwarmPosture reads the user's swarm_posture. Any value other than
// orchestrator or delegate, the key's absence included, is the parallel
// default, so a typing mistake keeps the text that every session runs on today.
func SwarmPosture() string {
	cfg, err := LoadConfig()
	if err != nil {
		return SwarmPostureParallel
	}
	switch p := strings.ToLower(strings.TrimSpace(cfg.SwarmPosture)); p {
	case SwarmPostureOrchestrator, SwarmPostureDelegate:
		return p
	}
	return SwarmPostureParallel
}

// The defaults and the tops of the advisor's two bounds. The tops stop a
// typing mistake from turning a bound into no bound.
const (
	DefaultAdvisorMaxUses   = 3
	DefaultAdvisorMaxTokens = 2048
	MaxAdvisorMaxUses       = 20
	MaxAdvisorMaxTokens     = 16384
)

// The range a Stage writing-tool cap may take, in output tokens. A value
// outside it is a typing mistake, and it reads as unset.
const (
	MinStageOutputCap = 64
	MaxStageOutputCap = 131072
)

// The keys of the stage_output_caps block, one per Stage writing tool.
const (
	StageCapSuggest     = "suggest"
	StageCapSuggestUser = "suggest_user"
	StageCapVoice       = "voice"
	StageCapNextScene   = "next_scene"
	StageCapRealize     = "realize"
	StageCapDoctor      = "doctor"
)

// StageOutputCap reads one tool's cap from the user layer. It returns 0, which
// means "use the built-in value", when the block or the key is unset, when the
// key is unknown, and when the value is outside MinStageOutputCap to
// MaxStageOutputCap.
//
// 🔑 It reads LoadConfig and never the effective configuration, so a project
// file cannot set a cap. It reads live, so a change applies to the next call.
func StageOutputCap(key string) int {
	cfg, err := LoadConfig()
	if err != nil {
		return 0
	}
	return stageOutputCap(cfg.StageOutputCaps, key)
}

func stageOutputCap(c *StageOutputCaps, key string) int {
	if c == nil {
		return 0
	}
	var n int
	switch key {
	case StageCapSuggest:
		n = c.Suggest
	case StageCapSuggestUser:
		n = c.SuggestUser
	case StageCapVoice:
		n = c.Voice
	case StageCapNextScene:
		n = c.NextScene
	case StageCapRealize:
		n = c.Realize
	case StageCapDoctor:
		n = c.Doctor
	}
	if n < MinStageOutputCap || n > MaxStageOutputCap {
		return 0
	}
	return n
}

// SetStageOutputCap writes one tool's cap into c, allocating the block when it
// is nil. 0 clears the key. It returns false for an unknown key.
func SetStageOutputCap(c *Config, key string, n int) bool {
	block := StageOutputCaps{}
	if c.StageOutputCaps != nil {
		block = *c.StageOutputCaps
	}
	switch key {
	case StageCapSuggest:
		block.Suggest = n
	case StageCapSuggestUser:
		block.SuggestUser = n
	case StageCapVoice:
		block.Voice = n
	case StageCapNextScene:
		block.NextScene = n
	case StageCapRealize:
		block.Realize = n
	case StageCapDoctor:
		block.Doctor = n
	default:
		return false
	}
	c.StageOutputCaps = &block
	if block == (StageOutputCaps{}) {
		c.StageOutputCaps = nil
	}
	return true
}

// AdvisorPolicy is the advisor block as a host acts on it. On is true when the
// block names a provider and a model and every bound is valid. Problem says
// why a block that is present is not on, so a host can print it once and a
// person does not wonder why the tool is absent.
type AdvisorPolicy struct {
	On        bool
	Provider  string
	Model     string
	Reasoning string
	MaxUses   int
	MaxTokens int
	Problem   string
}

// Advisor reads the advisor block from the user layer. It reads LoadConfig and
// never the effective configuration, so a project file cannot set it.
//
// 🚨 Every doubt reads as off. A bound that does not parse must not become no
// bound, and a block with half a route must not send a transcript anywhere.
func Advisor() AdvisorPolicy {
	cfg, err := LoadConfig()
	if err != nil || cfg.Advisor == nil {
		return AdvisorPolicy{}
	}
	return advisorPolicy(*cfg.Advisor)
}

func advisorPolicy(c AdvisorConfig) AdvisorPolicy {
	prov, model := strings.TrimSpace(c.Provider), strings.TrimSpace(c.Model)
	reasoning := strings.ToLower(strings.TrimSpace(c.Reasoning))
	switch {
	case prov == "" && model == "":
		return AdvisorPolicy{}
	case prov == "" || model == "":
		return AdvisorPolicy{Problem: "advisor needs both provider and model, and it has one of them"}
	}
	if reasoning != "" {
		known := false
		for _, level := range provider.ReasoningLevels {
			known = known || level == reasoning
		}
		if !known {
			return AdvisorPolicy{Problem: fmt.Sprintf("advisor.reasoning is %q, and it must be one of %s", c.Reasoning, provider.ReasoningLadder())}
		}
	}
	p := AdvisorPolicy{On: true, Provider: prov, Model: model, Reasoning: reasoning, MaxUses: c.MaxUses, MaxTokens: c.MaxTokens}
	switch {
	case c.MaxUses == 0:
		p.MaxUses = DefaultAdvisorMaxUses
	case c.MaxUses < 0 || c.MaxUses > MaxAdvisorMaxUses:
		return AdvisorPolicy{Problem: fmt.Sprintf("advisor.max_uses is %d, and it must be from 1 to %d", c.MaxUses, MaxAdvisorMaxUses)}
	}
	switch {
	case c.MaxTokens == 0:
		p.MaxTokens = DefaultAdvisorMaxTokens
	case c.MaxTokens < 0 || c.MaxTokens > MaxAdvisorMaxTokens:
		return AdvisorPolicy{Problem: fmt.Sprintf("advisor.max_tokens is %d, and it must be from 1 to %d", c.MaxTokens, MaxAdvisorMaxTokens)}
	}
	return p
}

// TicketsEnabled reports whether the ticket_* tools may register for cwd.
// It reads the merged view, so an explicit false on either the user layer or
// the project layer turns them off. The project layer is restrict-only (see
// ResolveConfig), so a repository can refuse the tools for its own directory
// and can never grant them back.
//
// trustProject is deliberately false here: the ticket key is not trust-gated,
// for the DisableMCP reason, and the fields ResolveConfig does gate on trust
// (context files, provider, model) are not read from this view.
func TicketsEnabled(cwd string) bool {
	eff := ResolveConfig(cwd, false)
	return eff.Config.Tickets == nil || *eff.Config.Tickets
}

// ExternalWorkersEnabled reads the current external-workers flag from config.
// Used by the swarm_spawn backend gate at spawn time, live per call like
// AutoSwarmEnabled, so a config edit applies without restarting the session.
func ExternalWorkersEnabled() bool {
	cfg, err := LoadConfig()
	if err != nil {
		return false
	}
	return cfg.ExternalWorkersEnabled != nil && *cfg.ExternalWorkersEnabled
}

// TalkootChat reads the talkoot_chat key from the user layer. It returns nil
// when the key is unset, when it names no talkoot, or when Talkoot is off: a
// bridge to a team that the daemon does not load serves nothing.
func TalkootChat() *TalkootChatConfig {
	cfg, err := LoadConfig()
	if err != nil || cfg.TalkootChat == nil || cfg.TalkootChat.Talkoot == "" {
		return nil
	}
	if cfg.TalkootEnabled == nil || !*cfg.TalkootEnabled {
		return nil
	}
	c := *cfg.TalkootChat
	return &c
}

// TalkootChatProblem says why a talkoot_chat key that is set starts no
// bridge. It is empty when the key is unset, and when TalkootChat returns
// the key.
//
// 🚨 TalkootChat returns nil for an unset key and for a refused one alike.
// A caller that reads it alone starts no bridge and says nothing, and the
// person then waits on a bot that never answers.
func TalkootChatProblem() string {
	cfg, err := LoadConfig()
	if err != nil || cfg.TalkootChat == nil {
		return ""
	}
	if cfg.TalkootChat.Talkoot == "" {
		return "talkoot_chat is set, and it names no talkoot"
	}
	if cfg.TalkootEnabled == nil || !*cfg.TalkootEnabled {
		return "talkoot_chat is set, and talkoot_enabled is off"
	}
	return ""
}

// DefaultGoalCheckTimeout bounds one run of a goal's check command when
// goal_check_timeout names no duration.
const DefaultGoalCheckTimeout = 10 * time.Minute

// MinGoalCheckTimeout is the shortest check timeout the key accepts. A
// shorter bound times out every real command and reads as a failing check.
const MinGoalCheckTimeout = time.Second

// GoalCheckPolicy is the goal_checks and goal_check_timeout keys as the goal
// driver applies them.
type GoalCheckPolicy struct {
	// Checks maps a preset name to its command. It is never nil.
	Checks map[string]string
	// Timeout bounds one run of a check.
	Timeout time.Duration
	// Problem says why goal_check_timeout is set and does not parse. A goal
	// that would use the default refuses to start while it is set, because a
	// person who wrote "20mins" asked for twenty minutes, not ten.
	Problem string
	// ProjectNames lists the preset names that a project configuration
	// defines under goal_checks. The driver never runs them. It names them
	// only to say why a preset the person asked for does not resolve.
	ProjectNames []string
}

// GoalChecks reads goal_checks and goal_check_timeout from the user layer.
// Read live per call, so an edit applies to the next goal without a restart.
//
// 🔑 The user layer only, by construction: this reads LoadConfig, never a
// ResolveConfig view, and ProjectConfig has neither field.
func GoalChecks() GoalCheckPolicy {
	cfg, _ := LoadConfig()
	return goalCheckPolicy(cfg.GoalChecks, cfg.GoalCheckTimeout)
}

func goalCheckPolicy(checks map[string]string, timeout string) GoalCheckPolicy {
	p := GoalCheckPolicy{Checks: map[string]string{}, Timeout: DefaultGoalCheckTimeout}
	for name, cmd := range checks {
		p.Checks[name] = cmd
	}
	if timeout == "" {
		return p
	}
	d, err := time.ParseDuration(timeout)
	if err != nil || d < MinGoalCheckTimeout {
		p.Problem = fmt.Sprintf("goal_check_timeout %q is not a duration of one second or more, such as 10m or 20m", timeout)
		return p
	}
	p.Timeout = d
	return p
}

// DefaultTalkootWakeDelay is the longest delay of a wake when the
// talkoot_wakes key names none.
const DefaultTalkootWakeDelay = 24 * time.Hour

// TalkootWakePolicy is the talkoot_wakes key as the daemon applies it.
type TalkootWakePolicy struct {
	// On reports whether a member may set a wake.
	On bool
	// PerMember caps the open wakes of one member.
	PerMember int
	// MaxDelay caps the delay of one wake.
	MaxDelay time.Duration
	// Problem says why the key is set and wakes are still off. It is empty
	// when the key is unset, and when wakes are on.
	Problem string
}

// SessionExportEnabled reads the session_export_enabled key from the user
// layer. A missing key, false, or a config.json that does not load all read as
// off.
func SessionExportEnabled() bool {
	cfg, err := LoadConfig()
	return err == nil && cfg.SessionExportEnabled != nil && *cfg.SessionExportEnabled
}

// TalkootWakes reads the talkoot_wakes key from the user layer. Read live per
// call, so an edit applies to the next wake without a restart.
//
// 🚨 Every doubt reads as off. A cap that does not parse must not become no
// cap, so a bad max_delay turns wakes off and Problem says why.
func TalkootWakes() TalkootWakePolicy {
	cfg, err := LoadConfig()
	if err != nil || cfg.TalkootWakes == nil {
		return TalkootWakePolicy{}
	}
	if cfg.TalkootEnabled == nil || !*cfg.TalkootEnabled {
		return TalkootWakePolicy{Problem: "talkoot_wakes is set, and talkoot_enabled is off"}
	}
	return talkootWakePolicy(*cfg.TalkootWakes)
}

func talkootWakePolicy(c TalkootWakesConfig) TalkootWakePolicy {
	if c.PerMember < 1 {
		return TalkootWakePolicy{Problem: fmt.Sprintf("talkoot_wakes.per_member is %d, and wakes need 1 or more", c.PerMember)}
	}
	max := DefaultTalkootWakeDelay
	if c.MaxDelay != "" {
		d, err := time.ParseDuration(c.MaxDelay)
		if err != nil || d < time.Minute {
			return TalkootWakePolicy{Problem: fmt.Sprintf("talkoot_wakes.max_delay %q is not a duration of one minute or more, such as 90m or 24h", c.MaxDelay)}
		}
		max = d
	}
	return TalkootWakePolicy{On: true, PerMember: c.PerMember, MaxDelay: max}
}

// The defaults and the tops of the caps of a session watcher.
const (
	DefaultSessionWatcherTurns = 6
	DefaultSessionWatcherSpend = 1.0
	MaxSessionWatcherTurns     = 1000
	MaxSessionWatcherSpend     = 10000.0
	MaxSessionWatchers         = 100
)

// SessionWatcherPolicy is the session_watchers key as the daemon applies it.
type SessionWatcherPolicy struct {
	// On reports whether a session may set a watcher.
	On bool
	// PerSession caps the watchers of one session.
	PerSession int
	// TurnsPerDay and SpendUSDPerDay are the default caps of one watcher,
	// and the most that a watcher may ask for.
	TurnsPerDay    int
	SpendUSDPerDay float64
	// Problem says why the key is set and watchers are still off. It is
	// empty when the key is unset, and when watchers are on.
	Problem string
}

// SessionWatchers reads the session_watchers key from the user layer. Read
// live per call, so an edit applies to the next check without a restart.
//
// 🚨 Every doubt reads as off. A cap that does not parse must not become no
// cap.
func SessionWatchers() SessionWatcherPolicy {
	cfg, err := LoadConfig()
	if err != nil || cfg.SessionWatchers == nil {
		return SessionWatcherPolicy{}
	}
	return sessionWatcherPolicy(*cfg.SessionWatchers)
}

func sessionWatcherPolicy(c SessionWatchersConfig) SessionWatcherPolicy {
	if c.PerSession < 1 || c.PerSession > MaxSessionWatchers {
		return SessionWatcherPolicy{Problem: fmt.Sprintf("session_watchers.per_session is %d, and watchers need 1 to %d", c.PerSession, MaxSessionWatchers)}
	}
	p := SessionWatcherPolicy{On: true, PerSession: c.PerSession, TurnsPerDay: c.TurnsPerDay, SpendUSDPerDay: c.SpendUSDPerDay}
	switch {
	case c.TurnsPerDay == 0:
		p.TurnsPerDay = DefaultSessionWatcherTurns
	case c.TurnsPerDay < 0 || c.TurnsPerDay > MaxSessionWatcherTurns:
		return SessionWatcherPolicy{Problem: fmt.Sprintf("session_watchers.turns_per_day is %d, and it must be from 1 to %d", c.TurnsPerDay, MaxSessionWatcherTurns)}
	}
	switch {
	case c.SpendUSDPerDay == 0:
		p.SpendUSDPerDay = DefaultSessionWatcherSpend
	case !(c.SpendUSDPerDay > 0 && c.SpendUSDPerDay <= MaxSessionWatcherSpend):
		return SessionWatcherPolicy{Problem: fmt.Sprintf("session_watchers.spend_usd_per_day is %v, and it must be above 0 and at most %v", c.SpendUSDPerDay, MaxSessionWatcherSpend)}
	}
	return p
}

// The top of each limit of a routine. A member's ask and a default of a kind
// have the same top, so every default is a value that a routine can store.
// packages/agent/talkoot names these for a routine.
const (
	TalkootRoutineMaxFollowUps      = 100
	TalkootRoutineMaxReviewsPerDay  = 1000
	TalkootRoutineMaxSpendUSDPerDay = 10000
	TalkootRoutineMaxEnd            = 100000
)

// TalkootRoutineDefaults holds the defaults of one kind of routine: the six
// limits that a card hides when a routine does not change them.
type TalkootRoutineDefaults struct {
	// EndAfterRuns and EndAfterDays are the end condition. Zero is no end.
	EndAfterRuns   int
	EndAfterDays   int
	SpendUSDPerDay float64
	ReviewsPerDay  int
	FollowUps      int
	// CatchUp says whether a missed window gets one late run.
	CatchUp bool
}

// The kinds of a routine, as packages/agent/talkoot names them.
const (
	routineWatcher = "watcher"
	routineBrief   = "brief"
	routineTask    = "task"
)

// builtinRoutineDefaults are the defaults of a kind that the user
// configuration leaves out.
//
// 🔑 A watcher and a task catch up, and a brief does not. A check that the
// daemon missed still has to run one time. A brief that arrives six hours
// late is worse than no brief (decision 0029 rule 7).
//
// Only a task asks for a review or sets a follow-up by default. No kind has
// an end by default, because a person deletes a routine from its list.
var builtinRoutineDefaults = map[string]TalkootRoutineDefaults{
	routineWatcher: {SpendUSDPerDay: 1, CatchUp: true},
	routineBrief:   {SpendUSDPerDay: 1},
	routineTask:    {SpendUSDPerDay: 5, ReviewsPerDay: 2, FollowUps: 2, CatchUp: true},
}

// TalkootRoutinePolicy says whether a talkoot member may ask for a routine,
// and the defaults of each kind.
type TalkootRoutinePolicy struct {
	On bool
	// Max caps the routines of one talkoot.
	Max int
	// Kinds holds the defaults of every kind, the built-in ones filled in.
	Kinds map[string]TalkootRoutineDefaults
	// QuestionWait is how long a question waits for a person in a chain
	// that a routine began. Read it through Wait, which has a value when
	// routines are off too. A key with a problem in another field keeps the
	// wait that it set.
	QuestionWait time.Duration
	// MergeCommands and ProtectedBranches add to the merge rule of a chain
	// that no person began. As the wait, they have their values when
	// routines are off, and beside a problem in another field.
	MergeCommands     []*regexp.Regexp
	ProtectedBranches []string
	// ReviewCommands name the commands that ask for a model review. A chain
	// of a routine counts each one against the routine's reviews for one
	// day. They are kept as the merge rule's patterns are.
	ReviewCommands []*regexp.Regexp
	// Problem says why the key is set and routines are still off. It is
	// empty when the key is unset, and when routines are on.
	Problem string
}

// The wait for a person in a chain that a routine began: the default, and the
// two ends of what the key may set.
//
// The default covers an evening away from the chat. A run that waits holds
// its routine, so the default also leaves a routine with one run a day free
// before its next time.
const (
	DefaultTalkootQuestionWait = 4 * time.Hour
	MinTalkootQuestionWait     = time.Minute
	MaxTalkootQuestionWait     = 7 * 24 * time.Hour
)

// Wait returns how long a question waits for a person in a chain that a
// routine began.
//
// 🔑 It has a value when routines are off. A person can turn routines off
// while a chain of one still works, and that chain's question still needs a
// deadline.
func (p TalkootRoutinePolicy) Wait() time.Duration {
	if p.QuestionWait > 0 {
		return p.QuestionWait
	}
	return DefaultTalkootQuestionWait
}

// TalkootRoutines reads the talkoot_routines key from the user layer. Read
// live per call, so an edit applies to the next card without a restart.
//
// 🚨 Every doubt reads as off. A default is authority that a card hides, so a
// kind the daemon does not know, or a negative limit, turns routines off and
// Problem says why. It never becomes a built-in default in silence.
func TalkootRoutines() TalkootRoutinePolicy {
	cfg, err := LoadConfig()
	if err != nil || cfg.TalkootRoutines == nil {
		return TalkootRoutinePolicy{}
	}
	if cfg.TalkootEnabled == nil || !*cfg.TalkootEnabled {
		return TalkootRoutinePolicy{Problem: "talkoot_routines is set, and talkoot_enabled is off"}
	}
	return talkootRoutinePolicy(*cfg.TalkootRoutines)
}

func talkootRoutinePolicy(c TalkootRoutinesConfig) (p TalkootRoutinePolicy) {
	// 🚨 The merge rule's patterns and the wait are read first, and they stay
	// beside a problem in any other field. A chain of a routine can still
	// work while the key turns routines off. A person who set a pattern or a
	// short wait and then mistyped a limit must not lose either in silence.
	// A pattern that does not compile turns routines off, and every pattern
	// that does compile still binds a chain at work.
	var merges, reviews []*regexp.Regexp
	var branches []string
	problem := ""
	for _, pat := range c.MergeCommands {
		re, err := regexp.Compile(pat)
		if err != nil || strings.TrimSpace(pat) == "" {
			problem = fmt.Sprintf("talkoot_routines.merge_commands holds %q, and it is not a pattern that compiles", pat)
			continue
		}
		merges = append(merges, re)
	}
	for _, pat := range c.ProtectedBranches {
		if _, err := path.Match(pat, ""); err != nil || strings.TrimSpace(pat) == "" {
			problem = fmt.Sprintf("talkoot_routines.protected_branches holds %q, and it is not a branch name or a pattern such as release/*", pat)
			continue
		}
		branches = append(branches, pat)
	}
	for _, pat := range c.ReviewCommands {
		re, err := regexp.Compile(pat)
		if err != nil || strings.TrimSpace(pat) == "" {
			problem = fmt.Sprintf("talkoot_routines.review_commands holds %q, and it is not a pattern that compiles", pat)
			continue
		}
		reviews = append(reviews, re)
	}
	wait := DefaultTalkootQuestionWait
	defer func() {
		p.QuestionWait, p.MergeCommands, p.ProtectedBranches, p.ReviewCommands = wait, merges, branches, reviews
	}()
	if c.QuestionWait != "" {
		d, err := time.ParseDuration(c.QuestionWait)
		if err != nil || d < MinTalkootQuestionWait || d > MaxTalkootQuestionWait {
			return TalkootRoutinePolicy{Problem: fmt.Sprintf("talkoot_routines.question_wait %q is not a duration from one minute to 7 days, such as 90m or 8h", c.QuestionWait)}
		}
		wait = d
	}
	if problem != "" {
		return TalkootRoutinePolicy{Problem: problem}
	}
	if c.Max < 1 {
		return TalkootRoutinePolicy{Problem: fmt.Sprintf("talkoot_routines.max is %d, and routines need 1 or more", c.Max)}
	}
	kinds := make(map[string]TalkootRoutineDefaults, len(builtinRoutineDefaults))
	for kind, d := range builtinRoutineDefaults {
		kinds[kind] = d
	}
	for kind, k := range c.Kinds {
		d, ok := kinds[kind]
		if !ok {
			return TalkootRoutinePolicy{Problem: fmt.Sprintf("talkoot_routines.kinds names %q, and the kinds are watcher, brief and task", kind)}
		}
		// 🚨 A default has the top that an ask has. An approval gives a
		// routine each default that its ask left out. A default above the
		// top would store a routine that no later read accepts.
		for _, n := range []struct {
			field string
			from  *int
			to    *int
			max   int
		}{
			{"end_after_runs", k.EndAfterRuns, &d.EndAfterRuns, TalkootRoutineMaxEnd},
			{"end_after_days", k.EndAfterDays, &d.EndAfterDays, TalkootRoutineMaxEnd},
			{"reviews_per_day", k.ReviewsPerDay, &d.ReviewsPerDay, TalkootRoutineMaxReviewsPerDay},
			{"follow_ups", k.FollowUps, &d.FollowUps, TalkootRoutineMaxFollowUps},
		} {
			if n.from == nil {
				continue
			}
			if *n.from < 0 || *n.from > n.max {
				return TalkootRoutinePolicy{Problem: fmt.Sprintf("talkoot_routines.kinds.%s.%s is %d, and it must be from 0 to %d", kind, n.field, *n.from, n.max)}
			}
			*n.to = *n.from
		}
		if v := k.SpendUSDPerDay; v != nil {
			// The comparison is written so that a value which is no number
			// fails it too.
			if !(*v >= 0 && *v <= TalkootRoutineMaxSpendUSDPerDay) {
				return TalkootRoutinePolicy{Problem: fmt.Sprintf("talkoot_routines.kinds.%s.spend_usd_per_day is %v, and it must be from 0 to %d", kind, *v, TalkootRoutineMaxSpendUSDPerDay)}
			}
			d.SpendUSDPerDay = *v
		}
		if k.CatchUp != nil {
			d.CatchUp = *k.CatchUp
		}
		kinds[kind] = d
	}
	return TalkootRoutinePolicy{On: true, Max: c.Max, Kinds: kinds}
}

// TalkootEnabled reads the talkoot_enabled flag from the user layer. Read live
// per call like ExternalWorkersEnabled, so an edit applies without a restart.
func TalkootEnabled() bool {
	cfg, err := LoadConfig()
	if err != nil {
		return false
	}
	return cfg.TalkootEnabled != nil && *cfg.TalkootEnabled
}

// AWSCLIProfileEnabled reports user consent for the Bedrock CLI adapter.
func AWSCLIProfileEnabled() bool {
	cfg, err := LoadConfig()
	return err == nil && cfg.Providers["amazon-bedrock"].AWSCLICredentials
}

// DefaultSwarmRetentionDays is how long a finished swarm agent's record stays
// in the live tree when swarm_retention_days is not set.
//
// A week, because the record's value decays fast but not instantly: a person
// who wants to read what a sub-agent did wants it the same day or the next
// one, and the archive keeps the record afterwards rather than destroying it.
const DefaultSwarmRetentionDays = 7

// SwarmRetentionAge is how old a finished agent must be before the retention
// sweep archives it. Zero means the sweep is off, which is what a configured
// zero or negative value asks for.
//
// Read live per call, like AutoSwarmEnabled, so a config edit applies without
// restarting the session. A config that fails to load returns the default
// rather than zero: an unreadable file is not a request to disable anything.
func SwarmRetentionAge() time.Duration {
	days := DefaultSwarmRetentionDays
	if cfg, err := LoadConfig(); err == nil && cfg.SwarmRetentionDays != nil {
		days = *cfg.SwarmRetentionDays
	}
	if days <= 0 {
		return 0
	}
	return time.Duration(days) * 24 * time.Hour
}

// DefaultSwarmStallMinutes is the stall deadline when swarm_stall_minutes is
// not set. Half an hour is longer than a full CI run on this project's runner,
// and short enough that a wedged sub-agent does not hold a batch for a day.
const DefaultSwarmStallMinutes = 30

// SwarmStallDeadline is how long every open sub-agent of a batch must be
// silent before the session reports the batch anyway. Zero means the report
// is off. Read live per call, like SwarmRetentionAge, and an unreadable config
// returns the default rather than zero.
func SwarmStallDeadline() time.Duration {
	mins := DefaultSwarmStallMinutes
	if cfg, err := LoadConfig(); err == nil && cfg.SwarmStallMinutes != nil {
		mins = *cfg.SwarmStallMinutes
	}
	if mins <= 0 {
		return 0
	}
	return time.Duration(mins) * time.Minute
}

// SwarmIdleReapAfter is how long a sub-agent may stay idle after its task
// ended before terva stops it. Zero means off, which is the default: an
// unset key, a zero or negative value, and an unreadable config all return
// zero. This differs from SwarmStallDeadline on purpose, because this setting
// stops processes, and a broken config file is not a request to stop any.
func SwarmIdleReapAfter() time.Duration {
	cfg, err := LoadConfig()
	if err != nil || cfg.SwarmIdleReapMinutes == nil || *cfg.SwarmIdleReapMinutes <= 0 {
		return 0
	}
	return time.Duration(*cfg.SwarmIdleReapMinutes) * time.Minute
}

// AutoSwarmNudgeEnabled reports whether the proactive-delegation nudge (the
// swarm system addendum) should be injected. Independent of AutoSwarmEnabled
// and defaults ON (nil = true), so enabling auto-swarm keeps today's behavior;
// set auto_swarm_nudge=false to keep the tool but drop the nudge.
func AutoSwarmNudgeEnabled() bool {
	cfg, err := LoadConfig()
	if err != nil {
		return true
	}
	return cfg.AutoSwarmNudge == nil || *cfg.AutoSwarmNudge
}

// ProjectGoalCheckNames returns the preset names that the project
// configuration nearest cwd defines under goal_checks, sorted. It reads the
// names and never the commands, so nothing a cloned repository wrote there
// can run. A missing or unreadable file names nothing.
func ProjectGoalCheckNames(cwd string) []string {
	if cwd == "" {
		return nil
	}
	dir, err := filepath.Abs(cwd)
	if err != nil {
		return nil
	}
	for {
		for _, dirName := range envcompat.ProjectDirNames() {
			b, err := os.ReadFile(filepath.Join(dir, dirName, "config.json"))
			if err != nil {
				continue
			}
			var raw struct {
				GoalChecks map[string]json.RawMessage `json:"goal_checks"`
			}
			if json.Unmarshal(b, &raw) != nil {
				return nil
			}
			names := make([]string, 0, len(raw.GoalChecks))
			for name := range raw.GoalChecks {
				names = append(names, name)
			}
			sort.Strings(names)
			return names
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}
