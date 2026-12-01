package worker

import (
	"fmt"
	"os/exec"
	"sort"
	"sync"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/core/permission"
)

// Backend is how to drive one coding agent that is not terva — the moral
// equivalent of a providerSpec row, and registered the same way.
//
// It is a spec, not an interface, for the reason providerSpec is: a backend is
// a handful of decisions, not a hierarchy, and a struct of functions makes the
// full surface of "what a backend must answer for" readable in one screen.
// Anything a backend does NOT need to customise, it leaves nil and inherits.
//
// The contract was extracted from what ONE real backend needs, driven against
// the actual binary (see docs/proposals/archive/external-agent-workers.md, "Probed
// against the real CLI"). It is deliberately not more general than that. A
// second backend will bend it, and bending it against a real second case beats
// guessing at one now.
type Backend struct {
	// Name is the label a SpawnRequest carries. It is what the swarm persists,
	// so renaming one strands every agent already spawned on it.
	Name string

	// SelfAssembles splits the table in two, and it is the whole asymmetry this
	// package exists to manage.
	//
	// TRUE (config-transitive — terva driving terva): the worker re-derives
	// persona, tools, project instructions, skills, lore, and trust FROM THE
	// SAME DISK AND CONFIG, because it is the same harness. Capability parity
	// IS config parity. The parent passes flags and a task, never a rendered
	// prompt.
	//
	// FALSE (config-opaque — every foreign agent): it inherits nothing from us.
	// Its capability comes from its own install; terva can NARROW it with policy
	// flags but cannot extend it, and terva's config means nothing to it.
	// Everything it learns from us arrives as briefing text — which is exactly
	// why that text is scrubbed.
	SelfAssembles bool

	// Command builds the child process. The Briefing is already composed and
	// scrubbed; this renders it into argv, env, and stdin for one vendor's CLI.
	Command func(d Dispatch) (*exec.Cmd, error)

	// Translate maps ONE line of the child's stdout into zero or more events in
	// terva's swarm vocabulary. Returning no events is normal and means "nothing
	// terva models" — the raw line is retained regardless, so a translator is
	// never the reason something is lost.
	//
	// It must be a PURE FUNCTION of the line. That is what lets a captured
	// stream be replayed through it as a golden fixture, and what lets a stream
	// recorded under one CLI version be re-translated after an upgrade.
	//
	// A turn's end is a task_end event, with an error when the turn did not
	// finish. When something asked the turn to stop, such as a person's
	// interrupt, the event also carries interrupted: true. A talkoot pauses
	// a member whose turn ended in an error as failed, and an interrupt
	// without that mark reads as a failure.
	Translate func(line []byte) []Event

	// Opening is the text of the FIRST user turn — the one that delivers the
	// task, sent on the child's stdin right after it starts (and only on a first
	// run; a revival's session already holds it). It exists because a backend
	// splits the briefing across two channels its own way: Claude Code carries
	// the identity in --append-system-prompt, so its opening turn is the WORK
	// alone (Briefing.Instructions) and repeating the identity here would say it
	// twice. Nil means "send the whole briefing" (Briefing.Text) — the right
	// default for a backend with no separate system-prompt channel.
	//
	// The returned string is encoded into a stdin frame by Steer, so a backend
	// that sets Opening must also set Steer.
	Opening func(b Briefing) string

	// Steer encodes a follow-up user turn as a frame on the child's stdin. Nil
	// means the backend cannot be steered once started, and the supervisor will
	// say so rather than silently dropping the message. The runner also uses it
	// to encode the opening turn (see Opening).
	//
	// The frame must end in a NEWLINE. writeStdin writes what it is given
	// verbatim, and every worker reads its stdin a line at a time, so a frame
	// without one either leaves the worker parked mid-line or merges with
	// whatever is written next — a turn and an approval arriving as one
	// unparseable line. Pinned by TestEveryBackendFramesItsLines.
	Steer func(text string) ([]byte, error)

	// Interrupt encodes a request to stop the child's in-flight turn as a frame
	// on its stdin. The child stays alive and takes the next turn. Nil means the
	// backend has no mid-turn interrupt, and the runner says so on a cancel
	// rather than killing the worker. It shares stdin with Steer, so a backend
	// that sets Interrupt must also set Steer, and the frame must end in a
	// newline.
	Interrupt func() ([]byte, error)

	// RecognizeAsk inspects a translated event and, if it is an approval request
	// from the worker, returns the Ask and true. Nil means this backend never
	// asks for approval over its event stream — its worker either cannot be
	// gated interactively, or (claude, terva:portable) rides a different carrier
	// (an MCP permission tool). Only the config-transitive terva backend asks on
	// the wire, because only it speaks terva's own rpc ask/approve protocol.
	//
	// When set, the runner routes each Ask to the orchestrator's Confirmer (the
	// human's card) and replies with EncodeApprove, so a worker's tool-approval
	// reaches the same place the orchestrator's own tool approvals do.
	RecognizeAsk func(ev Event) (Ask, bool)

	// EncodeApprove encodes a decision as the reply frame for the child's stdin,
	// correlated to the Ask's id. Required when RecognizeAsk is set, and
	// NEWLINE-TERMINATED for the reason Steer is — these two share the pipe.
	EncodeApprove func(askID string, d permission.ConfirmDecision) ([]byte, error)

	// ApprovalSocket says this backend gates tool use through terva's MCP
	// approval bridge rather than the rpc-native ask carrier. When true, the
	// runner opens a per-worker unix socket (0600 — perms are the auth), serves
	// approval questions from it (routing to the orchestrator's Confirmer, the
	// SAME terminus RecognizeAsk uses), and hands its path to Command as
	// Dispatch.ApprovalSocket. Command then points the CLI's permission tool at a
	// `terva mcp-approval-bridge --socket <path>` (claude's --permission-prompt-
	// tool, terva:portable's --approval-tool).
	//
	// Mutually exclusive with RecognizeAsk: a backend asks over ITS wire or over
	// the socket, never both. terva (config-transitive) uses the wire; claude and
	// terva:portable (config-opaque) use the socket.
	ApprovalSocket bool

	// TeamBridge says Command can put the Talkoot MCP bridge on the worker's
	// MCP config (decision 0023). When the host gives the runner a Team, the
	// runner opens a second 0600 socket beside the approval one and hands its
	// path to Command as Dispatch.TeamSocket. A member without its seat tools
	// cannot answer its team, so a worker whose bridge did not load must stop.
	// Either the backend's Translate reports the worker's MCP servers on
	// agent_ready as mcp_servers, a map from server name to status, and the
	// runner stops the worker (claude), or the worker exits by itself (`terva
	// rpc --team-socket`).
	TeamBridge bool

	// Cursor mints the resume token BEFORE the process starts, from the agent
	// id. Nil means the backend cannot resume.
	//
	// Minting rather than scraping is not a style preference. A child that dies
	// before it announces its session id — a bad flag, a missing credential, an
	// OOM — would leave a scraped-cursor agent with no cursor and therefore no
	// way back. Minting means the cursor is durable before there is a process to
	// lose. (Claude Code takes `--session-id <uuid>`; verified against 2.1.209.)
	Cursor func(agentID string) string

	// ReportsCost says the child's events carry a dollar figure for its work:
	// claude's result has total_cost_usd, and the terva backends emit usage
	// events with a cumulative cost. A Talkoot roster refuses a member on a
	// backend without it unless the member sets turns_per_day, because a spend
	// cap on a driver that reports no spend is a cap that never trips. False is
	// the safe default for a new backend.
	ReportsCost bool

	// ReportsReads says the worker emits a user_message event when a user
	// turn enters its conversation, and not before, with each text the turn
	// takes as a text block. A user_message whose data sets replay false is
	// one the worker wrote itself, and reads nothing. A Talkoot member then takes a queued envelope's chain when
	// its turn reads the text, as a native member does. Without it, the member
	// takes the chain when the worker accepts the text, which is early for a
	// busy worker. False is the safe default for a new backend.
	ReportsReads bool

	// TurnPerText says every text the worker takes ends in a turn end of its
	// own, a text that arrives while a turn runs included, and a turn that
	// fails still ends. A Talkoot member then holds its working slot until
	// the worker has ended a turn for each text it was sent. Without it, the
	// slot frees at the first turn end, because a backend that folds queued
	// texts into one turn would never end the rest, and the member would
	// hold its slot for good. False is the safe default for a new backend.
	TurnPerText bool

	// Tools maps a tools allowlist in terva's names onto the names the
	// backend's own allowlist flag takes, and refuses a name it cannot
	// express. Nil means the backend has no allowlist that covers every tool,
	// and a Talkoot roster that sets tools for it is refused (TKT-01M39VWN6).
	//
	// 🔑 The flag must remove tools, never approve them. Claude Code's
	// --allowedTools pre-approves the tools it names, so it could widen past
	// the posture. --tools restricts the built-in set.
	Tools func(names []string) ([]string, error)

	// CheckModel refuses model, a terva model id, when the backend cannot
	// run it, and its error names the ids the backend takes. Nil means the
	// backend passes every id through, as the terva backends do. A spawn
	// still hands a refused id over, and the backend falls back to its own
	// default. A model change refuses it (see the CheckModel function),
	// because the user asked for that model by name.
	CheckModel func(model string) error

	// Installed reports whether this machine can run the backend now, such as
	// whether its binary is on PATH. Nil means always, as for the terva
	// backends, which run this binary. The Talkoot recruiter offers only an
	// installed driver. Nothing refuses a dispatch on it: the child's own
	// failure to start says more than a guess made in advance.
	Installed func() bool
}

// command builds the child for d. A tools list on a backend with no Tools
// mapping is refused rather than dropped, so a list never widens to the
// posture's full set on its way to a worker.
func (b Backend) command(d Dispatch) (*exec.Cmd, error) {
	if d.Tools != nil && b.Tools == nil {
		return nil, fmt.Errorf("backend %s cannot narrow a worker's tools, and the dispatch carries a tools list", b.Name)
	}
	return b.Command(d)
}

// Dispatch is everything Command needs to build a child: what to say, where to
// say it, and under what constraints.
type Dispatch struct {
	// Briefing is the composed, scrubbed payload. For a SelfAssembles backend
	// it is mostly ignored — that worker re-derives its own context — and the
	// Task is what crosses.
	Briefing Briefing

	// Dir is the leased worktree the child runs in.
	Dir string

	// Cursor is the resume token, minted at spawn. Resuming says whether this
	// dispatch is a revival (use the cursor) or a first run (establish it).
	Cursor   string
	Resuming bool

	// ApprovalSocket is the unix-socket path the worker's MCP approval bridge
	// dials to reach the orchestrator's Confirmer. Non-empty only for a backend
	// with ApprovalSocket set (and only when the runner could open it); Command
	// puts a `terva mcp-approval-bridge --socket <path>` on the worker's MCP
	// config and names its tool to the CLI's permission flag. Empty means "no
	// approval carrier wired" — the worker's own headless default (deny) applies.
	ApprovalSocket string

	// TeamSocket is the unix-socket path the worker's Talkoot bridge dials to
	// reach its member's seat. Non-empty only for a backend with TeamBridge
	// whose runner has a Team. Command then puts a `terva mcp-talkoot-bridge
	// --socket <path>` on the worker's MCP config, or passes the path to a
	// terva worker as --team-socket.
	TeamSocket string

	// SessionPath is the per-agent session file the worker persists its
	// conversation to (the swarm's <root>/agents/<id>/session.json). A terva
	// backend passes it as `terva rpc --session <path>`, so the worker's rpc
	// session is durable: it is created on first run and REOPENED on a revival,
	// which — paired with Resuming suppressing the re-sent opening turn — is how a
	// terva worker resumes with its transcript intact. This is terva's resume
	// mechanism (a session file it owns), the analog of the claude backend's
	// minted Cursor. Empty means no persistence (the process holds the
	// conversation in memory only, and a revival starts blank).
	SessionPath string

	// Tools narrows the child to these tools, in terva's names. Nil means
	// the posture's full set. A non-nil empty list narrows to nothing, so a
	// list that loses its entries on the way fails closed. Only a backend
	// with a Tools mapping reads it.
	Tools []string
}

// Event is one thing that happened, in terva's swarm vocabulary rather than a
// vendor's. Type and Data mirror swarm.Event's shape deliberately: the swarm
// package must not import this one (it is a supervisor and knows nothing about
// backends), so the runner that bridges them does the conversion.
type Event struct {
	Type string
	Data map[string]any
}

// Ask is one tool-approval request a worker surfaced — the wire-level analog of
// a permission.Confirmer prompt. The runner routes it to the orchestrator's human and
// replies with the backend's EncodeApprove, correlated by ID.
type Ask struct {
	ID      string // the backend's correlation id, echoed back in the reply
	Tool    string // the tool the worker wants to run
	Preview string // a one-line summary of its arguments
}

var (
	mu       sync.RWMutex
	registry = map[string]Backend{}
)

// Register adds a backend to the table. It panics on a duplicate name, because
// a silently-shadowed backend would route agents to the wrong runner and there
// is no recovering from that at runtime.
//
// It panics on a half-wired spec for the same reason. The inter-field contracts
// above used to be prose alone, and every way of breaking them produces a worker
// that HANGS rather than one that errors: a missing Steer makes pumpStdin close
// the child's stdin outright, a RecognizeAsk without EncodeApprove leaves the
// worker parked on an approval nothing will answer, and both carriers at once
// gates the same tool twice. None of those surface as a failure anyone can read.
//
// Backends register from init(), so a spec that cannot work fails the binary at
// startup instead of one dispatch, months later, in the field.
func Register(b Backend) {
	mu.Lock()
	defer mu.Unlock()
	if b.Name == "" {
		panic("worker: backend with no name")
	}
	if _, dup := registry[b.Name]; dup {
		panic("worker: duplicate backend " + b.Name)
	}
	if err := b.validate(); err != nil {
		panic("worker: " + err.Error())
	}
	registry[b.Name] = b
}

// validate enforces the spec's inter-field contracts — the ones a caller can
// break by omission rather than by writing something wrong.
//
// Split from Register so a test can state a bad spec and read the refusal,
// rather than recovering from a panic to find out which rule fired.
//
// Deliberately NOT checked here: that Steer and EncodeApprove return
// newline-terminated frames. Checking it means CALLING them, at package init,
// with invented arguments — which would make "safe to invoke at init with fake
// input" a new unwritten contract, the exact shape of the problem this is
// fixing. TestEveryBackendFramesItsLines calls them instead, where invented
// arguments are what tests are for.
func (b Backend) validate() error {
	switch {
	case b.Command == nil:
		return fmt.Errorf("backend %q has no Command: nothing can build its child process", b.Name)
	case b.Translate == nil:
		return fmt.Errorf("backend %q has no Translate: every line of its output would be discarded", b.Name)
	case b.Opening != nil && b.Steer == nil:
		return fmt.Errorf("backend %q sets Opening but not Steer: the opening turn is encoded BY Steer, "+
			"and pumpStdin closes stdin outright when Steer is nil — the task would never reach the worker", b.Name)
	case b.Interrupt != nil && b.Steer == nil:
		return fmt.Errorf("backend %q sets Interrupt but not Steer: pumpStdin closes stdin outright when Steer "+
			"is nil, so the interrupt frame would have no pipe to travel on", b.Name)
	case b.RecognizeAsk != nil && b.EncodeApprove == nil:
		return fmt.Errorf("backend %q recognises approval asks but cannot answer them (no EncodeApprove): "+
			"a gated worker would block forever on a verdict nothing writes back", b.Name)
	case b.ApprovalSocket && b.RecognizeAsk != nil:
		return fmt.Errorf("backend %q carries approvals on BOTH the MCP socket and its own wire: "+
			"a backend asks over one or the other, never both", b.Name)
	}
	return nil
}

// Lookup resolves a backend by name.
//
// An unknown name is an ERROR, never a fallback to native. A dispatch that
// asked for a Claude worker and silently got a terva one would run, and produce
// plausible work, and be wrong about what it was — the exact failure this design
// spends all its effort avoiding elsewhere.
func Lookup(name string) (Backend, error) {
	mu.RLock()
	defer mu.RUnlock()
	b, ok := registry[name]
	if !ok {
		return Backend{}, fmt.Errorf("worker: unknown backend %q (known: %v)", name, namesLocked())
	}
	return b, nil
}

// Names lists the registered backends, sorted. The tasks surface sends it to
// the board and the TUI as TaskList.Backends, the set a human may spawn
// against. The `swarm_spawn` schema carries no enum: its `backend` is a free
// string, and AllowSpawn refuses a name that is not registered when the tool
// runs.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	return namesLocked()
}

func namesLocked() []string {
	out := make([]string, 0, len(registry))
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// AllowSpawn reports whether a foreign worker backend may be spawned right now:
// external workers must be enabled AND the backend registered. It is the single
// gate every foreign spawn consults — the swarm_spawn tool (via workspace's
// allowWorkerBackend), the board's tasks-surface spawn, and the TUI's /swarm
// command — so the policy cannot drift between initiators. The config knob is
// read LIVE, so toggling it applies to the next spawn without a rebuild. Native
// spawns carry an empty name and must never reach here; this is for foreign only.
func AllowSpawn(name string) error {
	if !config.ExternalWorkersEnabled() {
		return fmt.Errorf("external workers are off — enable external_workers before dispatching to %q", name)
	}
	if _, err := Lookup(name); err != nil {
		return err
	}
	return nil
}

// CheckModel refuses a model change that the backend name cannot carry out.
// A spawn lets a backend drop an id it cannot map and run its default. A
// model change must not, because the agent would then restart on a model
// nobody picked while the status line reports the one the user named.
func CheckModel(name, model string) error {
	b, err := Lookup(name)
	if err != nil {
		return err
	}
	if b.CheckModel == nil {
		return nil
	}
	return b.CheckModel(model)
}
