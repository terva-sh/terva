package ctrlproto

import (
	"context"
	"encoding/json"
)

// StatusResult is the payload of a [MethodStatusGet] response: what the
// terva_status tool reports for the session, read with no model call.
//
// 🔑 The verb runs the session's own terva_status tool and returns its result
// whole. It does not build a second report from the same sources. A client
// that reads a figure here and a model that calls the tool in the same moment
// see one answer, and a field that the tool gains reaches this verb with no
// change to the wire.
type StatusResult struct {
	// Text is the tool's text result, as the model reads it.
	Text string `json:"text"`
	// Details is the tool's structured result. The tool owns its keys, and
	// docs/cli.md lists them. A program reads a figure from here, because the
	// text is prose and its wording changes.
	Details json.RawMessage `json:"details,omitempty"`
}

// StatusController serves [MethodStatusGet].
//
// OPTIONAL, like SessionStateController: a service that does not implement it
// answers CodeUnsupported, so the verb does not ripple out to every
// WorkspaceService implementer.
type StatusController interface {
	// SessionStatus runs sess's terva_status tool and returns its result. It
	// reaches no provider and changes no state. A session that is not live, or
	// one that carries no terva_status tool, is an error and not an empty
	// result: an empty status would read as a session that spent nothing.
	SessionStatus(ctx context.Context, sess string) (StatusResult, error)
}
