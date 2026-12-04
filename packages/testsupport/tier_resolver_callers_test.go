package testsupport

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// tierResolverCallers are the files that resolve a swarm tier or read the
// ladder. A rung of swarm_tiers can name another provider (TKT-01M8K144YT), so
// a caller that takes the model and keeps the host provider sends a model id
// to a provider that does not serve it. Each file that routes work has a test
// with a rung on another provider that fails when it drops the provider. A
// file that only shows the ladder says so.
//
// A new caller joins this list in the same change that adds its own test of a
// rung on another provider.
var tierResolverCallers = []string{
	"packages/agent/build/classifier.go",                // the classifier's weak rung
	"packages/agent/build/raati_autopanel.go",           // the autopanel's strong rungs
	"packages/agent/modelscmd.go",                       // terva models tiers, which only shows the ladder
	"packages/agent/ticketgroom.go",                     // the groomer's weak rung
	"packages/agent/tools/actor_spawn.go",               // an actor's tier, through the spawn's route
	"packages/agent/tools/raati_bindings.go",            // raati level 1 seats, and their route check
	"packages/agent/tools/swarm_spawn.go",               // swarm_spawn, and ResolveTierRoute
	"packages/agent/tools/swarm_step_up.go",             // the step to the next rung, through the spawn's route
	"packages/agent/tools/swarm_tier.go",                // the definitions
	"packages/agent/workflowcmd_on.go",                  // the workflow host, through ResolveTierRoute
	"packages/agent/workspace/workspace_modeltiers.go",  // the web tier editor, which shows and pins host models only
	"packages/agent/workspace/workspace_talkoot_run.go", // a talkoot member's tier
}

// tierResolverCalls are the calls that resolve a tier or read the ladder.
var tierResolverCalls = []string{"ResolveSwarmTier(", "ResolveTierRoute(", "resolveSpawnRoute(", "SwarmTierLadder(", "SwarmTierTable("}

// No file outside the list calls the tier resolver.
func TestEveryTierResolverCallerIsKnown(t *testing.T) {
	root := "../.."
	var found []string
	err := filepath.WalkDir(filepath.Join(root, "packages"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if SkipScanDir(root, path, d) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		for _, call := range tierResolverCalls {
			if strings.Contains(src, call) {
				rel, _ := filepath.Rel(root, path)
				found = append(found, filepath.ToSlash(rel))
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("no file calls the tier resolver, so this guard is looking in the wrong place")
	}
	for _, f := range found {
		if !slices.Contains(tierResolverCallers, f) {
			t.Errorf("%s resolves a swarm tier and is not a known caller. A rung can name another provider: route to pick.Provider with the model, add a test with such a rung, and add the file here.", f)
		}
	}
	for _, f := range tierResolverCallers {
		if !slices.Contains(found, f) {
			t.Errorf("%s is listed as a tier resolver caller and no longer calls it; drop it from the list", f)
		}
	}
}
