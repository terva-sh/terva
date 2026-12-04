package tools

import (
	"encoding/json"
	"slices"
	"testing"
)

// Both spawn tools advertise the tier ladder to the model as a schema enum, and
// both spelled it out as a literal. A literal drifts silently in the direction
// that matters: resolveSpawnRoute validates nothing, so a rung the ladder has
// and the enum omits still WORKS — the model is simply never told it may ask.
// That is how `cheap` reached actor_spawn as a tier the resolver honoured and
// the schema denied.
//
// The ladder is the authority for both.
//
// swarm_spawn offers one value more. `host` is a route and not a rung: it asks
// for the host model, which a spawn needs a word for once the user sets a
// default tier. An actor's tier comes from its casting, with no default under
// it, so actor_spawn offers the ladder alone.
func TestSpawnSchemasOfferEveryLadderTier(t *testing.T) {
	for _, tc := range []struct {
		name   string
		schema json.RawMessage
		also   []string
	}{
		{"swarm_spawn", (&SwarmSpawnTool{}).Schema(), []string{TierHost}},
		{"actor_spawn", (&ActorSpawnTool{Cast: map[string]CastMember{"a": {}}}).Schema(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var schema map[string]any
			if err := json.Unmarshal(tc.schema, &schema); err != nil {
				t.Fatalf("schema is not valid JSON: %v", err)
			}
			props, ok := schema["properties"].(map[string]any)
			if !ok {
				t.Fatal("schema has no properties object")
			}
			tier, ok := props["tier"].(map[string]any)
			if !ok {
				t.Fatal("schema has no tier property")
			}
			raw, ok := tier["enum"].([]any)
			if !ok {
				t.Fatal("tier is a free string — the model gets no list of tiers at all")
			}
			var got []string
			for _, e := range raw {
				got = append(got, e.(string))
			}
			want := append(slices.Clone(SwarmTierNames()), tc.also...)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("tier enum = %v, want the ladder and %v: %v", got, tc.also, want)
			}
		})
	}
}
