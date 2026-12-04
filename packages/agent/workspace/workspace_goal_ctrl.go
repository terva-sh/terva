package workspace

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/goal"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/i18n"
)

// The goal verbs: ctrlproto.GoalController on the workspace. The driver is
// workspace_goal.go. These methods resolve the session, refuse a session that
// has no person at each turn, and turn the wire's params into a goalSpec.

var _ ctrlproto.GoalController = (*Workspace)(nil)

// GoalStart serves goal.start.
func (w *Workspace) GoalStart(_ context.Context, sess string, p ctrlproto.GoalStartParams) (ctrlproto.GoalResult, error) {
	s, err := w.resolve(sess)
	if err != nil {
		return ctrlproto.GoalResult{}, err
	}
	if err := w.goalAttended(s); err != nil {
		return ctrlproto.GoalResult{}, err
	}
	spec, err := goalSpecFromParams(p)
	if err != nil {
		return ctrlproto.GoalResult{}, err
	}
	if err := s.startGoal(spec); err != nil {
		// Only an open goal is a conflict with the session's state. A preset
		// that does not resolve or a broken goal_check_timeout is a request
		// that cannot succeed as written.
		code := ctrlproto.CodeBadRequest
		if errors.As(err, new(goalOpenError)) {
			code = ctrlproto.CodeConflict
		}
		return ctrlproto.GoalResult{}, ctrlproto.Errorf(code, "%s", err.Error())
	}
	return ctrlproto.GoalResult{Goal: s.goalView(false)}, nil
}

// GoalStop serves goal.stop.
func (w *Workspace) GoalStop(_ context.Context, sess string) (ctrlproto.GoalResult, error) {
	s := w.live(sess)
	if s == nil {
		return ctrlproto.GoalResult{}, ctrlproto.Errorf(ctrlproto.CodeNotFound, "%s", i18n.T("this session has no open goal"))
	}
	if err := s.stopGoal(); err != nil {
		return ctrlproto.GoalResult{}, ctrlproto.Errorf(ctrlproto.CodeNotFound, "%s", err.Error())
	}
	return ctrlproto.GoalResult{Goal: s.goalView(false)}, nil
}

// GoalResume serves goal.resume. A goal that ran out while it was paused ends,
// and the error names why. The result still carries the ended goal. Its
// changed files arrive with the goal event.
func (w *Workspace) GoalResume(_ context.Context, sess string) (ctrlproto.GoalResult, error) {
	s, err := w.resolve(sess)
	if err != nil {
		return ctrlproto.GoalResult{}, err
	}
	if err := w.goalAttended(s); err != nil {
		return ctrlproto.GoalResult{}, err
	}
	if err := s.resumeGoal(); err != nil {
		return ctrlproto.GoalResult{Goal: s.goalView(false)}, ctrlproto.Errorf(ctrlproto.CodeConflict, "%s", err.Error())
	}
	return ctrlproto.GoalResult{Goal: s.goalView(false)}, nil
}

// GoalGet serves goal.get. A cold session reports no goal. Its goal comes
// back, paused, once the session materializes. An ended goal lists its
// changed files, which costs one walk per goal, once.
func (w *Workspace) GoalGet(_ context.Context, sess string) (ctrlproto.GoalResult, error) {
	s := w.live(sess)
	if s == nil {
		return ctrlproto.GoalResult{}, nil
	}
	return ctrlproto.GoalResult{Goal: s.goalView(true)}, nil
}

// goalAttended refuses a session that has no person at each turn: one that a
// talkoot drives, and a swarm sub-agent's session. A caller that holds steer
// is refused as well, because steer lets a caller drive a team, not attend
// each of its turns.
//
// 🔑 A swarm sub-agent runs in its own process, which serves no ctrlproto,
// and a session id resolves only inside the sessions directory. So no wire
// call reaches a sub-agent's session today. The check on the swarm root
// keeps that true if a later change lets the workspace open one.
func (w *Workspace) goalAttended(s *wsSession) error {
	if w.SteersTalkoot(s.id) {
		return ctrlproto.Errorf(ctrlproto.CodeForbidden, "%s", i18n.T("a talkoot drives this session, so it cannot run a goal; a goal needs a person at each turn"))
	}
	if w.isSwarmSession(s) {
		return ctrlproto.Errorf(ctrlproto.CodeForbidden, "%s", i18n.T("this is a swarm sub-agent's session, so it cannot run a goal; a goal needs a person at each turn"))
	}
	return nil
}

// isSwarmSession reports whether s's file lives under the swarm root, where
// every sub-agent keeps its session.
func (w *Workspace) isSwarmSession(s *wsSession) bool {
	if w.swarm == nil || s.sess == nil || s.sess.Path == "" {
		return false
	}
	root := w.swarm.Root()
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, s.sess.Path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// goalSpecFromParams parses the wire's durations into a goalSpec.
func goalSpecFromParams(p ctrlproto.GoalStartParams) (goalSpec, error) {
	spec := goalSpec{Objective: p.Objective, Check: p.Check, MaxCostUSD: p.MaxCostUSD, Ticket: strings.TrimSpace(p.Ticket)}
	var err error
	if spec.CheckTimeout, err = goalDuration("check_timeout", p.CheckTimeout); err != nil {
		return spec, err
	}
	if spec.MaxTime, err = goalDuration("max_time", p.MaxTime); err != nil {
		return spec, err
	}
	switch {
	case spec.Ticket != "" && strings.TrimSpace(spec.Objective) != "":
		return spec, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("a ticket goal takes its objective from the ticket; give an objective or a ticket, not both"))
	case spec.Ticket != "":
		spec.Kind = goal.KindTicket
	case strings.TrimSpace(spec.Objective) == "":
		return spec, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("a goal needs an objective"))
	}
	if spec.MaxCostUSD < 0 || math.IsNaN(spec.MaxCostUSD) || math.IsInf(spec.MaxCostUSD, 0) {
		return spec, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("the cost cap must be a finite amount of zero or more"))
	}
	return spec, nil
}

func goalDuration(field, raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("%s needs a positive duration such as 20m or 4h, not %q", field, raw))
	}
	return d, nil
}

// goalView is the session's goal for a client, or nil. With walk, an ended
// goal lists the files it changed. The list is taken once, at the first such
// view after the end, and kept. Without walk, the view carries the list only
// when it was already taken.
//
// 🔑 goal.stop and goal.resume do not walk. ctrlproto handles one
// connection's commands in order, so a walk inside a verb would hold back
// the next command on that connection, a cancel among them. The end event
// takes the list on its own goroutine.
func (s *wsSession) goalView(walk bool) *ctrlproto.GoalView {
	d := &s.goal
	d.mu.Lock()
	if d.g == nil {
		d.mu.Unlock()
		return nil
	}
	g := *d.g
	start, changed, unknown, have := d.start, d.changed, d.changedUnknown, d.changedTaken
	d.mu.Unlock()

	if g.State == goal.StateEnded && !have && walk {
		changed, unknown = goalChangedFiles(start)
		d.mu.Lock()
		// The goal can change hands while the walk runs. Keep the list only
		// for the goal it was taken for.
		if d.g != nil && d.g.Started.Equal(g.Started) && d.g.State == goal.StateEnded {
			d.changed, d.changedUnknown, d.changedTaken = changed, unknown, true
		}
		d.mu.Unlock()
	}

	return goalViewOf(&g, changed, unknown, have || walk, s.agent.Cost().CostUSD)
}

// goalViewOf builds the wire view of g. list says that changed and unknown
// hold the goal's changed files, and an ended goal carries them only then.
func goalViewOf(g *goal.Goal, changed []string, unknown, list bool, costNow float64) *ctrlproto.GoalView {
	v := &ctrlproto.GoalView{
		Objective:       g.Objective,
		Kind:            string(g.Kind),
		Ticket:          g.Ticket,
		CriteriaChecked: g.CriteriaChecked,
		CriteriaTotal:   g.CriteriaTotal,
		CheckKind:       "self",
		Tier:            string(goal.OutcomeSelfChecked),
		State:           string(g.State),
		Outcome:         string(g.Outcome),
		Reason:          g.Reason,
		Rev:             g.Rev,
		Attempts:        g.Attempts,
		Rung:            g.Rung,
		Started:         g.Started,
		Deadline:        g.Deadline,
		Ended:           g.Ended,
		MaxCostUSD:      g.MaxCostUSD,
		CostAtStart:     g.CostAtStart,
		SpentUSD:        goalSpent(g, costNow),
		LastOutput:      goal.Tail(g.LastOutput, goalOutputTail),
	}
	if g.Check != nil {
		v.CheckKind, v.Check, v.Tier = "command", goalCheckLabel(g.Check), string(goal.OutcomeVerified)
	}
	if g.State == goal.StateEnded && list {
		v.Changed, v.ChangedUnknown = changed, unknown
	}
	return v
}

// goalChangedFiles lists what changed since the goal's start snapshot, test
// files first. unknown is true when the differ could not track the tree.
func goalChangedFiles(start *tools.WorkspaceDiffer) (changed []string, unknown bool) {
	if !start.Tracking() {
		return nil, true
	}
	for _, c := range start.Diff() {
		changed = append(changed, filepath.ToSlash(c.Path))
	}
	return goal.OrderChanged(changed), false
}

// broadcastGoal tells every client the goal's new state. The view of an ended
// goal walks the tree for its changed files, so that broadcast runs on its own
// goroutine: an end can come from the usage observer, and a walk there would
// hold up the stream.
//
// 🔑 The end's view is built from the goal and the start snapshot as they
// were at the end, not from the session's goal when the walk finishes. A
// person can stop a goal and start the next one before the walk ends, and
// the first goal still gets its end report. A client orders the two by the
// goal's start time.
func (s *wsSession) broadcastGoal() {
	if s.hub == nil {
		return
	}
	d := &s.goal
	d.mu.Lock()
	if d.g == nil {
		d.mu.Unlock()
		return
	}
	g := *d.g
	start := d.start
	d.mu.Unlock()
	if g.State != goal.StateEnded {
		// The goal can end between the snapshot and the view. The end has
		// its own broadcast with the changed files, so this one stays
		// quiet rather than send an end without them.
		if v := s.goalView(false); v != nil && v.State != string(goal.StateEnded) {
			s.broadcast(ctrlproto.Event{WireEvent: core.WireEvent{Type: ctrlproto.EventGoal}, Goal: v})
		}
		return
	}
	go func() {
		changed, unknown := goalChangedFiles(start)
		d.mu.Lock()
		if d.g != nil && d.g.Started.Equal(g.Started) && d.g.State == goal.StateEnded && !d.changedTaken {
			d.changed, d.changedUnknown, d.changedTaken = changed, unknown, true
		}
		d.mu.Unlock()
		v := goalViewOf(&g, changed, unknown, true, s.agent.Cost().CostUSD)
		s.broadcast(ctrlproto.Event{WireEvent: core.WireEvent{Type: ctrlproto.EventGoal}, Goal: v})
	}()
}

// goalSpent is the goal's spend: up to its end once it ended, so later work
// in the session does not count. The driver stamps Ended and CostAtEnd
// together, so a stamped end freezes the spend even at a cost of zero.
func goalSpent(g *goal.Goal, costNow float64) float64 {
	if g.State == goal.StateEnded && !g.Ended.IsZero() {
		return g.Spent(g.CostAtEnd)
	}
	return g.Spent(costNow)
}
