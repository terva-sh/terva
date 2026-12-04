package build

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/mode"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// AdvisorSystemAddendum tells the host model that it has an advisor and when
// to ask. It rides the system prompt exactly when the tool is registered, so
// the prompt never names a tool that the session lacks.
const AdvisorSystemAddendum = "You have an advisor. " +
	"The `advisor` tool asks a stronger model for advice, and that model reads this whole conversation. " +
	"Call it before your first write in a task that is not trivial. " +
	"Call it when the work does not converge, for example after the same test fails two times. " +
	"Call it before you tell the user that you completed the task. " +
	"The tool takes no arguments, and the user set a limit on the calls in one turn."

// AdvisorAddendum renders the addendum through the prompt catalog.
func AdvisorAddendum() string { return i18n.P("advisor.addendum", AdvisorSystemAddendum) }

// advisorNote prints one line for each distinct reason the advisor block is
// set and the tool is absent. A session rebuilds its tools many times, and the
// same line each time would bury the first one.
var advisorNotes sync.Map

func advisorNote(reason string) {
	if _, seen := advisorNotes.LoadOrStore(reason, true); !seen {
		fmt.Fprintf(os.Stderr, "terva: advisor: %s. The advisor tool is not registered.\n", reason)
	}
}

// advisorTool returns the advisor tool of a host session, or nil when the
// session gets none.
//
// A session gets the tool when all of these hold:
//
//   - The person set `advisor` in the user file, with a provider and a model.
//     config.Advisor reads that file alone, so a project cannot set it.
//   - The session is a host. A swarm sub-agent never gets the tool: the host
//     decides when advice is worth its price, and a sub-agent with an advisor
//     is a second strong model that nobody asked for.
//   - The session has the base workspace tools. Chat and play have no task to
//     take advice on, and --no-tools means no tools.
//   - The advisor's route resolves strictly, with a credential.
//
// 🔑 The route resolves here and not at the first call. A route that cannot
// resolve then never registers a tool, and the system prompt never promises
// advice that every call would refuse.
func advisorTool(args Args) *tools.AdvisorTool {
	if args.Mode == mode.SwarmAgent || !HasBaseWorkspaceTools(args) {
		return nil
	}
	p := config.Advisor()
	if !p.On {
		if p.Problem != "" {
			advisorNote(p.Problem)
		}
		return nil
	}
	alt, err := resolveAdvisor(p, args.CWD)
	if err != nil {
		advisorNote(err.Error())
		return nil
	}
	window := 0
	if m, merr := modelreg.FindModel(alt.Provider, alt.Model); merr == nil {
		window = m.EffectiveContextWindow()
	}
	providerName := alt.Provider
	return &tools.AdvisorTool{
		Route: tools.AdvisorRoute{
			Provider:  alt.Provider,
			Model:     alt.Model,
			Reasoning: p.Reasoning,
			MaxUses:   p.MaxUses,
			MaxTokens: p.MaxTokens,
		},
		Connect: func() (provider.Client, string, int, error) {
			return alt.NewClient(), providerName, window, nil
		},
	}
}

// resolveAdvisor resolves the advisor's route, and refuses any route but the
// one the person named.
//
// 🚨 Resolve substitutes and does not fail: an unknown model becomes the
// default of the catalog, and a model of another provider moves the provider.
// For an advisor that is the wrong answer twice. The person would pay for a
// model they did not choose, and the conversation would go to a provider they
// did not name. The classifier's route makes the same two checks.
//
// NoTools stops the recursion. This call resolves a second route from inside
// Resolve, and a route with no tools gets no advisor of its own.
func resolveAdvisor(p config.AdvisorPolicy, cwd string) (Resolved, error) {
	return ResolveStrictRoute(p.Provider, p.Model, cwd)
}

// ResolveStrictRoute resolves a route that a person named, on a provider that
// may not be the session's. It refuses a provider or a model that resolves to
// another one, and a provider with no credential. A rung of swarm_tiers on
// another provider and the advisor both resolve through it, so neither sends
// a transcript to a route nobody named or bills a fallback in its place.
func ResolveStrictRoute(providerID, model, cwd string) (Resolved, error) {
	if strings.TrimSpace(model) == "" {
		return Resolved{}, errNoModelFor(providerID)
	}
	alt, err := Resolve(Args{Mode: mode.Print, Provider: providerID, Model: model, CWD: cwd, NoTools: true, NoExt: true, NoMCP: true, NoSkill: true}, true)
	if err != nil {
		return Resolved{}, fmt.Errorf("resolving %s/%s: %w", providerID, model, err)
	}
	if !strings.EqualFold(alt.Provider, providerID) {
		return Resolved{}, fmt.Errorf("asked for provider %q and resolved %q, and a transcript does not go to a provider nobody named", providerID, alt.Provider)
	}
	if !strings.EqualFold(alt.Model, model) {
		return Resolved{}, fmt.Errorf("asked for model %q and resolved %q, and the fallback is not billed in its place", model, alt.Model)
	}
	if !alt.HasCredential() {
		return Resolved{}, fmt.Errorf("no credential for provider %q", providerID)
	}
	return alt, nil
}

// CheckTierRoute returns the check that a spawn runs on a rung of another
// provider: the model is in that provider's catalog, and the route resolves
// strictly, with a credential, from cwd.
func CheckTierRoute(cwd string) func(providerID, model string) error {
	return func(providerID, model string) error {
		if strings.TrimSpace(model) == "" {
			return errNoModelFor(providerID)
		}
		if _, err := modelreg.FindModel(providerID, model); err != nil {
			return fmt.Errorf("model %q is not in the catalog of provider %q", model, providerID)
		}
		_, err := ResolveStrictRoute(providerID, model, cwd)
		return err
	}
}

// errNoModelFor refuses a route that names a provider and no model. A rung of
// swarm_tiers can name a provider alone, and then takes that provider's
// built-in model for the rung. A provider with none has no model to run.
func errNoModelFor(providerID string) error {
	return fmt.Errorf("no model is named for provider %q, and it has no built-in model for this rung; name the model in the rung", providerID)
}
