package build

import (
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/lazytools"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
)

// ModelSwap is the model-swap event: everything that has to move when a live
// session changes model, and — in ApplyModelSwap — the order it moves in.
//
// The fields ARE the list, for the same reason TrustSurfaces' are. Four hosts
// performed this sequence, each spelling it out, and two of them carried four
// separate comments naming the copy they were made from ("mirroring
// Workspace.switchModel", "Mirrors Workspace.switchModel in the web/ctrlproto
// path", "Mirrors Workspace.switchModel (web) and the ACP path"). A comment
// pointing at another file is what a codebase writes when it has no way to say
// "these are the same event".
//
// They had already drifted. The daemon re-pointed every host-routed dispatch
// tool after a swap so a sub-agent spawned next inherits the CURRENT model; the
// other three did not, and the ACP same-endpoint id swap skipped it as well.
// That was harmless only by accident of registration — swarm_spawn, actor_spawn
// and raati_convene are built in workspace_session.go and exist nowhere else —
// and nothing anywhere recorded that as the reason. tools/host_routed.go already
// pins the TOOL side of this contract with compile-time assertions; this is the
// host side of the same contract.
type ModelSwap struct {
	// Agent is the agent being moved. Its usage snapshot is read from here and
	// its tool registry re-pointed through it, even when Swap does the actual
	// client assignment.
	Agent *core.Agent

	// Client is the new provider client, or nil for a SAME-ENDPOINT ID SWAP:
	// the current client keeps serving and only the model id moves. That
	// distinction decides two of the steps below, which is why it is expressed
	// as "is there a new client" rather than a bool a caller can forget to set.
	Client provider.Client

	// Provider, Model, AuthMethod, BaseURL are the target's identity.
	// AuthMethod and BaseURL are read only on the new-client path — an id swap
	// performs no Resolve, so a caller has nothing truthful to put in them, and
	// writing the zero value into terva_status would erase an identity that is
	// still correct.
	Provider, Model, AuthMethod, BaseURL string

	// Swap overrides how the client, provider and model reach the agent. Bot
	// mode is the only caller that needs it: one swap has to fan out across
	// every per-chat agent, which it does through its Loop. Nil means
	// Agent.SetClientAndModel.
	Swap func(client provider.Client, providerID, model string)

	// Session is the durable session to record the new route on, or nil for a
	// host that has none.
	//
	// 🪤 This was a host tail (see After) and drifted exactly as everything else
	// on this struct did before it moved here: of the hosts holding a session,
	// bot mode never recorded, so a bot that switched model wrote every later
	// turn under the OLD route and resumed onto it. The record belongs to the
	// event because "the agent moved" and "the file says where it moved" are
	// one fact, and a host cannot opt out of half of it.
	//
	// A no-op when the route is unchanged (Session.UpdateModel), which is what
	// makes it safe on the resume path, where the swap is onto the model the
	// file already names.
	//
	// ACP is the one host that leaves this nil on purpose: its swap arrives as
	// a closure built by acp_mode.go, one layer above the package that owns the
	// durable session, so it records in acp/config.go right after invoking the
	// closure. Setting this there too would write the row twice.
	Session *session.Session

	// ActivationContinuation is the effective activation-continuation setting for
	// the TARGET provider: its providers.<id>.activation_continuation override if
	// it has one, otherwise the global engine feature. Resolve it with
	// build.ActivationContinuationFor, which applies that precedence.
	//
	// Nil means the caller has no opinion, and the agent keeps whatever it is on.
	// Every host that can reach a config should set it, because the whole point
	// of a per-provider setting is that a swap re-resolves it: leaving it nil on
	// a cross-provider swap keeps the OLD provider's answer, which is the bug the
	// setting exists to avoid.
	//
	// It must be the effective value and not the raw keyword, because a swap ONTO
	// a provider with no override has to restore the global rather than leave the
	// previous provider's override standing.
	ActivationContinuation *bool

	// After is this host's own tail: telling clients, refreshing a menu —
	// whatever genuinely only it has. Recording the model is NOT that; use
	// Session above.
	After func()
}

// ApplyModelSwap moves one agent onto a different model.
//
// The order carries one hard constraint and one soft one. HARD: the usage
// snapshot is read from the OLD client and seeded into the NEW one before the
// new one is installed, or the status meters blank until the next turn's headers
// arrive. SOFT: everything the model can SEE of its own routing — terva_status,
// the dispatch tools — is re-pointed after the swap itself, so nothing observes
// a half-moved agent.
//
// Every step is nil-safe and no-ops where it does not apply, which is what lets
// the careful version be the only version: a host with no host-routed tools runs
// an empty loop rather than being trusted to remember it has none.
func ApplyModelSwap(s ModelSwap) {
	if s.Agent == nil {
		return
	}

	if s.Client != nil {
		// 1. Carry the passively-observed usage across the rebuild. The seeder
		//    rejects a foreign provider's snapshot itself, so this is safe on a
		//    cross-provider swap and merely does nothing.
		if snap, ok := provider.ClientUsage(s.Agent.Client()); ok {
			provider.SeedClientUsage(s.Client, snap)
		}
		// 2. Install the new client, provider and model. The provider moves
		//    with them, or the engine keeps resolving the model under the old
		//    provider's catalog entry and compacts against its window.
		if s.Swap != nil {
			s.Swap(s.Client, s.Provider, s.Model)
		} else {
			s.Agent.SetClientAndModel(s.Client, s.Provider, s.Model)
		}
		// 3. A client swap keeps the agent's registry, so terva_status still
		//    reports the PREVIOUS provider identity — and because
		//    FindModel(oldProvider, newModel) then misses, it also loses the
		//    context-window size. Only on this path: see AuthMethod's note.
		if st, ok := s.Agent.LookupTool("terva_status"); ok {
			if stt, ok := st.(*tools.StatusTool); ok {
				stt.SetProvider(s.Provider, s.AuthMethod, s.BaseURL)
			}
		}
	} else {
		// Same endpoint, new id: the client is still correct, and so is
		// everything derived from its identity.
		s.Agent.SetModel(s.Model)
	}

	// 4. Re-resolve the per-provider activation-continuation override, now that
	//    the agent is on the new route. It goes through the same setter the
	//    build funnel uses, so a swap and a fresh session cannot disagree. The
	//    agent's own runLoop snapshots this once per Prompt, so a swap arriving
	//    mid-Prompt (the stuck-loop escalation path) takes effect on the NEXT
	//    Prompt rather than changing the semantics under a running turn.
	if s.ActivationContinuation != nil {
		lazytools.Of(s.Agent).SetContinuation(*s.ActivationContinuation)
	}

	// 5. Re-point every host-routed dispatch tool, on BOTH paths — an id swap
	//    changes what a sub-agent should inherit just as much as a rebuild
	//    does. Generic over tools.HostRouted so this covers swarm_spawn,
	//    actor_spawn, raati_convene and anything added later without a fifth
	//    host having to learn about it.
	for _, tl := range s.Agent.ToolsSnapshot() {
		if hr, ok := tl.(tools.HostRouted); ok {
			hr.SetHost(s.Provider, s.Model)
		}
	}

	// 6. Re-derive read's image-input verdict from the target model, on BOTH
	//    paths. Resolve bakes it into the ReadTool once, so without this a
	//    session that launched on a model without image input kept answering
	//    "pixels were NOT sent" after a switch to a vision model, until some
	//    unrelated rebuild re-resolved the tool set. A target the registry
	//    cannot find leaves the verdict alone: Resolve refuses such a model,
	//    so there is no better answer to put in its place.
	if rt, ok := s.Agent.LookupTool("read"); ok {
		if r, ok := rt.(*tools.ReadTool); ok {
			if m, err := modelreg.FindModel(s.Provider, s.Model); err == nil {
				r.SetSupportsVision(m.Has(provider.CapImageInput))
			}
		}
	}

	// 7. Record the new route, AFTER the agent is actually on it. A session
	//    file that named a model the agent had not moved to would resume onto
	//    the wrong one, and the swap above can still be a partial move if a
	//    host's Swap fans out and fails halfway.
	if s.Session != nil {
		_ = s.Session.UpdateModel(s.Provider, s.Model)
	}

	// 8. Whatever only this host has.
	if s.After != nil {
		s.After()
	}
}
