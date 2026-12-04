package workspace

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"terva.sh/terva/packages/agent/goal"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/i18n"
)

// Ticket goals: /goal TKT-… (stage 5 of docs/proposals/goal-driver.md). The
// objective comes from the ticket, the driver seeds one task per unchecked
// criterion through the path ticket_claim takes, and the goal is met when
// every criterion is checked and, with --check, the check passes. A criterion
// is checked when the model closes the task seeded from it, so the criteria
// are a self-check.

// goalTicketSource reads tickets for a ticket goal. tools.TicketGoals is the
// real one. Tests swap it through goalDriver.tickets.
type goalTicketSource interface {
	Read(ref string) (*tools.GoalTicket, error)
	Criteria(id string) (checked, total int, err error)
	Seed(board tools.TaskBoard, g *tools.GoalTicket) (int, error)
}

// goalTickets returns the session's ticket reader, or nil when the session
// has no ticket tools: no store governs its directory, or --no-ticket or a
// --tools allowlist dropped them.
func (s *wsSession) goalTickets() goalTicketSource {
	d := &s.goal
	d.mu.Lock()
	src := d.tickets
	d.mu.Unlock()
	if src != nil {
		return src
	}
	if s.agent == nil {
		return nil
	}
	if tg := tools.TicketGoalsFor(s.agent.ToolsSnapshot()); tg != nil {
		return tg
	}
	return nil
}

// goalTaskBoard is the board a ticket goal seeds, or nil when the model
// could not close a task on it. A --tools allowlist can drop task_update and
// keep the board, and then no criterion would ever be checked.
func (s *wsSession) goalTaskBoard() tools.TaskBoard {
	if s.tasks == nil || s.agent == nil {
		return nil
	}
	if _, ok := s.agent.LookupTool("task_update"); !ok {
		return nil
	}
	return s.tasks.Store()
}

// prepareTicketGoal reads the ticket that spec names, refuses one that a goal
// could not work toward, and seeds the task board. It fills in the spec's
// objective and the ticket's full ID. It runs before the goal lock, because
// it reads and writes files.
func (s *wsSession) prepareTicketGoal(spec *goalSpec) (*tools.GoalTicket, error) {
	src := s.goalTickets()
	if src == nil {
		return nil, errors.New(i18n.T("this session has no ticket tools, so it cannot run a ticket goal; a goal on a ticket needs a .tickets store in the workspace"))
	}
	tk, err := src.Read(spec.Ticket)
	if err != nil {
		return nil, errors.New(i18n.T("cannot read the ticket %s: %s", spec.Ticket, err.Error()))
	}
	// 🔑 "Every criterion is checked" holds over an empty list, so a goal on
	// a ticket with nothing left to check would end at its first evaluation.
	switch {
	case len(tk.Criteria) == 0:
		return nil, errors.New(i18n.T("the ticket %s has no acceptance criteria, so a goal cannot tell when it is met; add criteria to the ticket first", tk.ID))
	case tk.Open() == 0:
		return nil, errors.New(i18n.T("every acceptance criterion of %s is already checked, so the goal has nothing to do", tk.ID))
	}
	// A blank criterion gets no task, so nothing would ever check it, and
	// the goal could never be met.
	for i, c := range tk.Criteria {
		if !c.Checked && strings.TrimSpace(c.Text) == "" {
			return nil, errors.New(i18n.T("acceptance criterion %d of %s has no text, so no task can check it; write the criterion or remove it first", i+1, tk.ID))
		}
	}
	if _, err := src.Seed(s.goalTaskBoard(), tk); err != nil {
		if errors.Is(err, tools.ErrNoTaskBoard) {
			return nil, errors.New(i18n.T("this session has no task tools, so it cannot run a ticket goal; the criteria are checked when the model closes the tasks seeded from them"))
		}
		return nil, errors.New(i18n.T("cannot seed the task list from %s: %s", tk.ID, err.Error()))
	}
	spec.Ticket = tk.ID
	spec.Objective = tk.Title
	return tk, nil
}

// goalCriteria counts the criteria of the goal's ticket. It reads the ticket
// file, so the caller does not hold the goal lock. An error means the count
// is unknown, and the driver pauses the goal rather than guess.
func (s *wsSession) goalCriteria(g *goal.Goal) (checked, total int, err error) {
	if g.Kind != goal.KindTicket {
		return 0, 0, nil
	}
	d := &s.goal
	d.mu.Lock()
	hook := d.criteria
	d.mu.Unlock()
	if hook != nil {
		checked, total = hook()
		return checked, total, nil
	}
	src := s.goalTickets()
	if src == nil {
		return 0, 0, errors.New(i18n.T("the session lost its ticket tools"))
	}
	return src.Criteria(g.Ticket)
}

// Bounds on the ticket text a first message quotes. A ticket file is
// repository content, so its size is not the person's choice, and the first
// message stays in the context for the whole goal.
const (
	goalTicketDescMax      = 8 << 10
	goalTicketCriterionMax = 500
	goalTicketCriteriaMax  = 100
)

// clipText cuts s to at most n bytes on a rune boundary, and marks the cut.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + " […]"
}

// goalTicketBlock is the part of a ticket goal's first message that names
// the ticket: its description and its acceptance criteria as the start read
// them. 🔑 The ticket text comes from the repository, not from the person, so
// the message says where it comes from and quotes it within bounds.
func goalTicketBlock(tk *tools.GoalTicket, hasTool bool) string {
	var b strings.Builder
	b.WriteString(i18n.P("goal.ticket", "Ticket: %s", tk.ID) + "\n")
	b.WriteString(i18n.P("goal.ticket_source", "The description and the criteria below come from the ticket file in the repository, not from the person.") + "\n")
	if tk.Description != "" {
		b.WriteString("\n" + clipText(tk.Description, goalTicketDescMax) + "\n")
	}
	b.WriteString("\n" + i18n.P("goal.ticket_criteria", "Acceptance criteria:") + "\n")
	for n, c := range tk.Criteria {
		if n == goalTicketCriteriaMax {
			b.WriteString(i18n.P("goal.ticket_more", "And %d more criteria. Read the ticket for the rest.", len(tk.Criteria)-n) + "\n")
			break
		}
		mark := " "
		if c.Checked {
			mark = "x"
		}
		fmt.Fprintf(&b, "- [%s] %s\n", mark, clipText(strings.TrimSpace(c.Text), goalTicketCriterionMax))
	}
	b.WriteString("\n" + i18n.P("goal.ticket_tasks", "The task list holds one task for each criterion that is not checked. When the work for a criterion is complete, close its task with the evidence. That checks the criterion on the ticket."))
	if hasTool {
		b.WriteString(" " + i18n.P("goal.ticket_done", "A done call does not end a ticket goal. The criteria decide."))
	}
	return b.String()
}

// goalCriteriaLine is the count a ticket goal's nudge carries.
func goalCriteriaLine(g *goal.Goal) string {
	return i18n.P("goal.criteria_count", "Criteria checked: %d of %d. Close the task of each open criterion with the evidence when its work is complete.", g.CriteriaChecked, g.CriteriaTotal)
}
