package build

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/provider"
)

// The status tool reports the step-up while the user file turns it on. A
// project file that sets the key changes nothing.
func TestTheStatusToolReportsTheStepUp(t *testing.T) {
	for _, c := range []struct {
		name, user, project string
		want                bool
	}{
		{"on", `{"swarm_step_up": true}`, "", true},
		{"off", `{}`, "", false},
		{"a project file", `{}`, `{"swarm_step_up": true}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := postureSession(t, c.user, c.project)
			st, ok := r.ToolRegistry["terva_status"].(*tools.StatusTool)
			if !ok {
				t.Fatal("the session has no status tool")
			}
			if st.SwarmStepUp != c.want {
				t.Fatalf("status tool step-up = %v, want %v", st.SwarmStepUp, c.want)
			}
			res, err := st.Execute(context.Background(), json.RawMessage(`{}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			var text string
			for _, b := range res.Content {
				if tb, ok := b.(provider.TextBlock); ok {
					text += tb.Text
				}
			}
			if got := strings.Contains(text, "swarm step-up: on"); got != c.want {
				t.Errorf("the report names the step-up = %v, want %v:\n%s", got, c.want, text)
			}
		})
	}
}
