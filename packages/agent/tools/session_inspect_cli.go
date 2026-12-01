package tools

import (
	"context"
	"encoding/json"
	"strings"

	"terva.sh/terva/packages/provider"
)

// SessionInspectArgs is the argument set of the session_inspect tool, for a
// caller outside the tool loop: the `terva session inspect` command. The
// fields and their zero values mean what the tool's wire fields mean.
type SessionInspectArgs struct {
	SessionID    string
	Path         string
	EventKinds   []string
	ToolName     string
	FailuresOnly bool
	Limit        int
	Cursor       int
	Expand       int
	TextOffset   int
	Stats        bool
}

// InspectSession runs the session_inspect tool once and returns its text.
// isErr is true when the tool refused the call or found nothing to read.
//
// 🔑 It goes through Execute, not a copy of it. The command and the tool then
// share the renderer, the redaction, the bounds and the refusals, so the two
// cannot drift. The tool has no agent here, so a call must name a session.
func InspectSession(ctx context.Context, tervaHome, cwd string, a SessionInspectArgs) (text string, isErr bool, err error) {
	raw, err := json.Marshal(sessionInspectArgs{
		SessionID: a.SessionID, Path: a.Path,
		EventKinds: a.EventKinds, ToolName: a.ToolName, FailuresOnly: a.FailuresOnly,
		Limit: a.Limit, Cursor: a.Cursor, Expand: a.Expand, TextOffset: a.TextOffset,
		Stats: a.Stats,
	})
	if err != nil {
		return "", false, err
	}
	t := &SessionInspectTool{TervaHome: tervaHome, CWD: cwd}
	res, err := t.Execute(ctx, raw, nil)
	if err != nil {
		return "", false, err
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			b.WriteString(tb.Text)
		}
	}
	return b.String(), res.IsError, nil
}

// ResolveSessionID maps an id to a transcript the way session_inspect does:
// this project's sessions first, then a swarm sub-agent, then the other
// projects. swarmChild is true for a sub-agent.
func ResolveSessionID(tervaHome, cwd, id string) (path string, swarmChild bool, err error) {
	if id == "" {
		return "", false, errNoSessionID
	}
	t := &SessionInspectTool{TervaHome: tervaHome, CWD: cwd}
	path, _, swarmChild, err = t.resolvePath(context.Background(), id)
	return path, swarmChild, err
}

type cliError string

func (e cliError) Error() string { return string(e) }

const errNoSessionID = cliError("name a session id")
