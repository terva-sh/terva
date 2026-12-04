package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/modelfiles"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/agent/raati"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/i18n"

	"terva.sh/terva/packages/privfs"
)

// modelsScaffold is the starter $TERVA_HOME/models.json written by
// `terva models init`. It is valid JSON (the loader uses strict
// encoding/json, so no comments are possible) and demonstrates the
// thing the docs call out as non-obvious: the openai-compatible
// provider stores ONE endpoint per /login, but models.json can carry
// as many endpoints as you like — each model entry pins its own
// baseUrl, so the two entries below point at two different servers and
// both show up in /model at once.
//
// Placeholder ids/urls are deliberately obvious so an unedited file
// fails loudly against a real server rather than silently "working".
const modelsScaffold = `{
  "providers": {
    "openai-compatible": {
      "models": [
        {
          "id": "REPLACE-with-a-model-id-your-server-serves",
          "name": "My Local Model",
          "reasoning": false,
          "contextWindow": 32768,
          "maxTokens": 4096,
          "baseUrl": "http://localhost:1234/v1",
          "capabilities": { "image-input": false }
        },
        {
          "id": "REPLACE-with-a-second-model-id",
          "name": "Second Endpoint",
          "reasoning": false,
          "contextWindow": 131072,
          "maxTokens": 8192,
          "baseUrl": "http://localhost:8000/v1"
        }
      ]
    }
  }
}
`

// runModelsCommand dispatches `terva models ...`. Returns (handled=true,
// err) if rawArgs starts with "models"; otherwise (handled=false, nil)
// so the main router falls through to the regular flag parser. Mirrors
// the dispatch shape of runUpdateCommand / runExtCommand so the router
// in cli.go stays uniform.
func runModelsCommand(rawArgs []string) (handled bool, err error) {
	if len(rawArgs) == 0 || rawArgs[0] != "models" {
		return false, nil
	}
	rest := rawArgs[1:]
	if len(rest) == 0 {
		printModelsHelp()
		return true, nil
	}
	switch rest[0] {
	case "-h", "--help", "help":
		printModelsHelp()
		return true, nil
	case "init":
		force := false
		for _, a := range rest[1:] {
			switch a {
			case "-f", "--force":
				force = true
			case "-h", "--help":
				printModelsHelp()
				return true, nil
			default:
				printModelsHelp()
				return true, i18n.Errorf("unknown flag for `models init`: %s", a)
			}
		}
		return true, runModelsInit(force)
	case "endpoints":
		apply := false
		for _, a := range rest[1:] {
			switch a {
			case "--apply":
				apply = true
			case "-h", "--help":
				printModelsHelp()
				return true, nil
			default:
				printModelsHelp()
				return true, i18n.Errorf("unknown flag for `models endpoints`: %s", a)
			}
		}
		return true, runModelsEndpoints(apply)
	case "tiers":
		all := false
		for _, a := range rest[1:] {
			switch a {
			case "--all":
				all = true
			case "-h", "--help":
				printModelsHelp()
				return true, nil
			default:
				printModelsHelp()
				return true, i18n.Errorf("unknown flag for `models tiers`: %s", a)
			}
		}
		return true, runModelsTiers(all)
	default:
		printModelsHelp()
		return true, i18n.Errorf("unknown models subcommand: %s", rest[0])
	}
}

func printModelsHelp() {
	fmt.Fprintln(helpOut, i18n.H("help.models", `terva models — manage your custom model catalog ($TERVA_HOME/models.json)

usage:
  terva models init            scaffold a models.json you can edit
  terva models init --force     overwrite an existing models.json
  terva models endpoints        suggest config.json named endpoints from
                                your models.json baseUrl entries
  terva models endpoints --apply  add those endpoints to config.json
  terva models tiers            show the weak/medium/strong sub-agent model
                                each provider resolves to (and how to set it)
  terva models tiers --all      include providers you're not logged into
  terva models help             show this help

notes:
  * models.json lets you register models that aren't in the built-in
    catalog, or pin exact context/max-token sizes for local and
    OpenAI-compatible endpoints. See docs/providers.md.
  * Each entry's "baseUrl" pins that model to a specific endpoint, so a
    single models.json can point at several servers at once — unlike
    '/login', which stores only one openai-compatible endpoint.
  * After editing, run 'terva --list-models' to confirm your entries load
    (they show source: user).`))
}

// runModelsInit writes the starter scaffold to $TERVA_HOME/models.json.
// It refuses to clobber an existing file unless force is set, so a user
// who already has a hand-tuned catalog can't lose it to a stray
// `terva models init`.
func runModelsInit(force bool) error {
	path := UserModelsPath()
	if !force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("models.json already exists at %s (pass --force to overwrite)", path)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("check %s: %w", path, err)
		}
	}
	if err := privfs.MkdirAll(filepath.Dir(path)); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	if err := privfs.WriteFileMode(path, []byte(modelsScaffold), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	fmt.Printf("wrote %s\n", path)
	fmt.Println("  edit it to add your endpoints, then run `terva --list-models` to verify")
	return nil
}

// runModelsEndpoints inspects models.json for OpenAI-compatible entries that
// pin a baseUrl (the pre-named-endpoints multi-backend pattern) and proposes a
// config.json "endpoints" block — one named endpoint per distinct base URL, so
// per-endpoint discovery can replace the hand-listed models. With apply it
// merges the endpoints into config.json (additive; never clobbers an existing
// one). The now-redundant models.json entries are only FLAGGED, never deleted —
// the user decides what to keep for per-model overrides.
//
// The proposed JSON goes to stdout (pipeable); guidance goes to stderr.
func runModelsEndpoints(apply bool) error {
	path := UserModelsPath()
	f, err := modelfiles.ReadUserModelsFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	// Distinct base URLs (first-seen order) + the models pinned to each.
	type epInfo struct {
		ctx    int
		models []string
	}
	var order []string
	byURL := map[string]*epInfo{}
	for _, m := range f.Providers["openai-compatible"].Models {
		bu := strings.TrimSpace(m.BaseURL)
		if bu == "" {
			continue
		}
		e := byURL[bu]
		if e == nil {
			e = &epInfo{}
			byURL[bu] = e
			order = append(order, bu)
		}
		if m.ContextWindow > e.ctx {
			e.ctx = m.ContextWindow
		}
		e.models = append(e.models, m.ID)
	}
	if len(order) == 0 {
		fmt.Fprintf(os.Stderr, "No OpenAI-compatible models with a baseUrl found in %s.\n", path)
		fmt.Fprintln(os.Stderr, "(Nothing to migrate — named endpoints are for the multi-baseUrl models.json pattern.)")
		return nil
	}

	// Name each endpoint from its host, avoiding collisions with built-in
	// providers and with each other.
	used := map[string]bool{}
	eps := map[string]config.EndpointConfig{}
	nameFor := map[string]string{}
	for _, bu := range order {
		name := build.EndpointNameFor(bu, used)
		nameFor[bu] = name
		eps[name] = config.EndpointConfig{BaseURL: bu, ContextWindow: byURL[bu].ctx}
	}

	fmt.Fprintf(os.Stderr, "Found %d OpenAI-compatible endpoint(s) in %s.\n\n", len(order), path)

	if apply {
		added, err := mergeEndpointsIntoConfig(eps)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Added %d endpoint(s) to %s. Relaunch to discover their models.\n\n", added, config.ConfigPath())
	} else {
		block, _ := json.MarshalIndent(map[string]any{"endpoints": eps}, "", "  ")
		fmt.Fprintf(os.Stderr, "Add this to %s (or run with --apply):\n\n", config.ConfigPath())
		fmt.Println(string(block)) // stdout: the pasteable block
		fmt.Fprintln(os.Stderr)
	}

	fmt.Fprintln(os.Stderr, "These models.json entries become redundant once the endpoints exist")
	fmt.Fprintln(os.Stderr, "(discovery lists them) — remove the ones you don't need for per-model overrides:")
	for _, bu := range order {
		for _, id := range byURL[bu].models {
			fmt.Fprintf(os.Stderr, "  - openai-compatible/%s  (%s → endpoint %q)\n", id, bu, nameFor[bu])
		}
	}
	if !apply {
		fmt.Fprintln(os.Stderr, "\nRe-run with --apply to add the endpoints to config.json automatically")
		fmt.Fprintln(os.Stderr, "(models.json is left untouched for you to trim).")
	}
	return nil
}

// runModelsTiers prints the weak/medium/strong sub-agent model each provider
// resolves to for swarm_spawn's `tier` parameter, and — for providers with no
// mapping (gateways terva can't guess) — the config.json block to set one.
// Resolution is shown UNCAPPED; at spawn time a tier is capped to the host
// model's own strength.
func runModelsTiers(all bool) error {
	cfg, _ := config.LoadConfig()
	overrides := build.SwarmTierMap(cfg.SwarmTiers)

	// Which providers to show: logged-in (default) or every known provider.
	// "Logged in" = a resolvable credential, plus ollama (needs no auth).
	show := map[string]bool{}
	for _, p := range build.ProviderIDs() {
		if all {
			show[p] = true
			continue
		}
		if _, _, err := build.ResolveCredential(p, ""); err == nil {
			show[p] = true
		}
	}
	show["ollama"] = true
	// Always include a provider the user has explicitly configured tiers for.
	for p := range overrides {
		show[p] = true
	}

	// Stable order: knownProviders first (registry order), then extras sorted.
	var order []string
	seen := map[string]bool{}
	for _, p := range build.ProviderIDs() {
		if show[p] {
			order = append(order, p)
			seen[p] = true
		}
	}
	var extra []string
	for p := range show {
		if !seen[p] {
			extra = append(extra, p)
		}
	}
	sort.Strings(extra)
	order = append(order, extra...)

	ranks := tools.SwarmTierNames()
	fmt.Println("Swarm sub-agent tiers — the model `swarm_spawn` resolves for each `tier`.")
	fmt.Println("(shown uncapped; at spawn time a tier is capped to the host model's own strength)")
	fmt.Println()

	// The default tier, before the tables that say what it resolves to. A
	// value that names no tier is reported here and nowhere else: a spawn
	// treats it as absent, so this command is where a typing mistake shows.
	configured := config.SwarmDefaultTier()
	defaultTier, haveDefault := tools.SwarmDefaultTier(configured)
	// Under the delegate posture a call with no valid default takes cheap
	// (tools.SpawnDefaultTier). A new session reads the posture at its start.
	noDefault := "the host model"
	if config.DelegatePostureActive() {
		noDefault = "cheap, because swarm_posture is delegate (in a new session)"
	}
	switch {
	case haveDefault:
		fmt.Printf("Default tier: %s (swarm_default_tier). A `swarm_spawn` call that names no tier, no model\n", defaultTier)
		fmt.Println("and no provider uses it. Each provider below shows the model it resolves to there.")
	case configured != "":
		fmt.Printf("Default tier: none. swarm_default_tier is %q, which names no tier (%s).\n", configured, strings.Join(ranks, ", "))
		fmt.Printf("The value is ignored, and a `swarm_spawn` call that names no tier uses %s.\n", noDefault)
	default:
		fmt.Println("Default tier: none (swarm_default_tier is not set). A `swarm_spawn` call that names no")
		fmt.Printf("tier uses %s.\n", noDefault)
	}
	fmt.Println()

	for _, p := range order {
		_, picks, sources := tools.SwarmTierTable(p, overrides)
		// Every rung, not the first three. A provider with only `cheap` pinned
		// has a mapping — `tier: cheap` resolves there — and reporting "tier is
		// ignored" would be false in the one direction that matters, since the
		// reader's next move is to configure what is already configured.
		mapped := false
		for _, pick := range picks {
			if !pick.IsZero() {
				mapped = true
				break
			}
		}
		header := p
		if !mapped {
			header += "   (no tier mapping — `tier` is ignored; sub-agents use the host model)"
		}
		fmt.Println(header)

		for i, name := range ranks {
			pick := picks[i]
			// A rung that names a provider and resolves no model is shown with
			// its note, because a spawn on it refuses. Only an unset rung is a
			// dash.
			if pick.Model == "" && pick.Provider == "" {
				fmt.Printf("  %-7s —\n", name)
				continue
			}
			fmt.Printf("  %-7s %-52s %s\n", name, tierRowRoute(p, pick), tierRowNote(p, pick, sources[i], hasTierCredential))
		}
		if haveDefault {
			fmt.Println("  " + defaultTierLine(defaultTier, ranks, picks))
		}
		if !mapped {
			printTierScaffold(p)
		}
		fmt.Println()
	}
	fmt.Printf("Configure per provider in %s under \"swarm_tiers\". See docs/models.md.\n", config.ConfigPath())

	// The strong rungs above are also what a raati auto panel draws from, and
	// "which models will actually sit on the panel" has nowhere else to be
	// asked. Printed unconditionally, including when the feature is off —
	// finding out that it is off is the most common reason to look.
	fmt.Println()
	fmt.Print(build.AutoPanelReport(cfg, len(raati.DefaultPanel())))
	return nil
}

// defaultTierLine says what the default tier resolves to on one provider: the
// model of that rung, or the host model where the provider has none.
func defaultTierLine(defaultTier string, ranks []string, picks []tools.TierPick) string {
	for i, name := range ranks {
		if name != defaultTier || i >= len(picks) {
			continue
		}
		if picks[i].IsZero() {
			break
		}
		return fmt.Sprintf("default %s → %s", defaultTier, picks[i].Label())
	}
	return fmt.Sprintf("default %s → not available here; a spawn with no tier uses the host model", defaultTier)
}

// printTierScaffold shows the config block to pin tiers for a provider that has
// none, plus a few candidate model ids from its catalog to choose from.
func printTierScaffold(providerID string) {
	fmt.Printf("  pin them in %s:\n", config.ConfigPath())
	// Built from the ladder's own rung names rather than a literal list. The
	// hardcoded "weak/medium/strong" here went stale the day `cheap` landed,
	// and it went stale silently: the scaffold still parsed, still pasted, and
	// just quietly omitted a rung.
	var rungs []string
	for _, name := range tools.SwarmTierNames() {
		rungs = append(rungs, fmt.Sprintf("%q: \"...\"", name))
	}
	fmt.Printf("    \"swarm_tiers\": { %q: { %s } }\n", providerID, strings.Join(rungs, ", "))
	var ids []string
	for _, m := range modelreg.ModelsForProvider(providerID) {
		ids = append(ids, m.ID)
		if len(ids) >= 8 {
			break
		}
	}
	if len(ids) > 0 {
		fmt.Printf("  candidates: %s  (`terva --list-models` for the full list)\n", strings.Join(ids, ", "))
	}
	// The scaffold above assumes three models to choose between. A provider
	// serving one good model has none, which used to mean no ladder at all —
	// so say the other shape exists, right where someone is looking for it.
	if len(ids) == 1 {
		fmt.Printf("  one model? a rung can name an effort instead: { \"weak\": { %q: \"...\", \"reasoning\": \"off\" } }\n", "model")
	}
}

// mergeEndpointsIntoConfig adds eps to config.json's endpoints map, skipping any
// name that already exists (never clobbers). Returns how many were added.
func mergeEndpointsIntoConfig(eps map[string]config.EndpointConfig) (int, error) {
	// The merge runs INSIDE MutateConfig, not before it: an endpoint that
	// another writer added between a load and a save is one this would not have
	// seen, and "never clobbers" would then clobber it.
	added := 0
	err := config.MutateConfig(func(cfg *config.Config) {
		added = 0
		if cfg.Endpoints == nil {
			cfg.Endpoints = map[string]config.EndpointConfig{}
		}
		for name, ep := range eps {
			// Store the canonical spelling: an id Resolve cannot find is worse
			// than no endpoint at all, because it looks configured.
			name = build.CanonicalEndpointID(name)
			if _, exists := cfg.Endpoints[name]; exists {
				continue
			}
			cfg.Endpoints[name] = ep
			added++
		}
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}

// tierRowRoute names the provider and the model of one rung. Every row names
// its provider, so a rung on another provider reads apart from the rest.
func tierRowRoute(ladderProvider string, pick tools.TierPick) string {
	on := pick.RouteProvider(ladderProvider)
	pick.Provider = ""
	return strings.TrimSpace(on + " " + pick.Label())
}

// tierRowNote is where a rung came from, and why it cannot run: a model that
// is not in its provider's catalog, or a provider on another rung with no
// credential. A spawn on such a rung refuses, so this is where a person finds
// out first.
func tierRowNote(ladderProvider string, pick tools.TierPick, source string, hasCredential func(string) bool) string {
	note := source
	on := pick.RouteProvider(ladderProvider)
	if source == "override" && pick.Model != "" {
		catalog := map[string]bool{}
		for _, m := range modelreg.ModelsForProvider(on) {
			catalog[m.ID] = true
		}
		if len(catalog) > 0 && !catalog[pick.Model] {
			note += ", NOT in the catalog of " + on
		}
	}
	if pick.Provider != "" && pick.Model == "" {
		note += ", NO model: " + pick.Provider + " has no built-in model for this rung (a spawn on this rung refuses)"
	}
	if pick.Provider != "" && !hasCredential(pick.Provider) {
		note += ", NO credential for " + pick.Provider + " (a spawn on this rung refuses)"
	}
	return note
}

// hasTierCredential reports whether a credential resolves for a provider.
func hasTierCredential(providerID string) bool {
	_, _, err := build.ResolveCredential(providerID, "")
	return err == nil
}
