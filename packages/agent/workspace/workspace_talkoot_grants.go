package workspace

import (
	"errors"
	"fmt"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/talkoot"
)

// grantKind names an answer that gives authority (decision 0029 rule 21).
// Every other answer that a person gives is a question.
type grantKind string

const (
	grantNone    grantKind = ""
	grantRoutine grantKind = "routine's approval"
	grantRoster  grantKind = "roster change"
	// grantMergeToken is the release of the person's merge token for one
	// merge (decision 0029 rule 16). TKT-01M7N39E7 applies it.
	grantMergeToken grantKind = "release of the merge token"
)

// The surfaces that a decision comes from.
const (
	surfaceApp  = "app"
	surfaceChat = "chat"
)

// errGrantUnverified is the refusal of a grant from chat that came from a
// device the connector did not verify.
var errGrantUnverified = errors.New("talkoot: a grant from chat counts only from a verified device")

// grantFrom says where a person's decision came from. The host reads it where
// the decision is applied, and nowhere else.
type grantFrom struct {
	// surface is surfaceApp for a terva client of the daemon, and
	// surfaceChat for an answer that a chat connector carried.
	surface string
	// service is the connector's name, for an answer from chat.
	service string
	// verified is true when the connector proved that the answer came from
	// a device that the person's own identity signed. Only a chat answer
	// sets it.
	verified bool
}

// grantFromApp is a decision from the web app, the terminal, or the command
// line. 🔑 It reads no chat state, so a grant from the app works whether or
// not a chat is connected.
var grantFromApp = grantFrom{surface: surfaceApp}

// via is the surface as a grant's room line records it.
func (g grantFrom) via() string {
	if g.surface == surfaceChat {
		return talkoot.GrantViaChatPrefix + g.service
	}
	return talkoot.GrantViaApp
}

// device is the device trust as a grant's room line records it.
func (g grantFrom) device() string {
	if g.surface == surfaceChat && g.verified {
		return talkoot.DeviceVerified
	}
	return ""
}

// proposalGrant classifies a decision on a proposal. An approval is a grant:
// of a routine when the proposal asks for one, and of a roster change
// otherwise. A decline takes no authority, so it is not a grant.
func proposalGrant(p talkoot.Proposal, decision string) grantKind {
	switch {
	case decision != ctrlproto.TalkootDecisionApprove:
		return grantNone
	case p.Routine != nil:
		return grantRoutine
	default:
		return grantRoster
	}
}

// checkGrant refuses a grant that did not come from the app or from a verified
// device. 🚨 The zero value of grantFrom is a chat answer with no proof, so a
// caller that forgets to fill it is refused, and is not let through.
func checkGrant(kind grantKind, from grantFrom) error {
	if kind == grantNone || from.surface == surfaceApp {
		return nil
	}
	if from.surface == surfaceChat && from.verified {
		return nil
	}
	return fmt.Errorf("%w. A %s is a grant, and this answer did not come from a device that you verified. Open the Talkoot app to decide", errGrantUnverified, kind)
}
