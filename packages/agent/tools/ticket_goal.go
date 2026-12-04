package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/terva-sh/git-ticket/ticket"

	"terva.sh/terva/packages/core"
)

// The ticket half of a ticket goal (docs/proposals/goal-driver.md, "Ticket
// goals"). The workspace's goal driver reads the ticket here, counts its
// acceptance criteria after each attempt, and seeds the task board through
// seedFromCriteria, the path ticket_claim takes. A task that closes then ticks
// its criterion through the checker that bindTaskBoard binds, so the goal and
// a claim share one bridge.

// GoalTicket is a ticket as a goal reads it.
type GoalTicket struct {
	ID          string
	Title       string
	Description string
	Criteria    []ticket.ChecklistItem
	tk          *ticket.Ticket
}

// Open counts the criteria that are not checked yet.
func (g *GoalTicket) Open() int {
	n := 0
	for _, c := range g.Criteria {
		if !c.Checked {
			n++
		}
	}
	return n
}

// TicketGoals reads tickets for the goal driver, through the store that the
// session's ticket tools use.
type TicketGoals struct{ core *TicketCore }

// TicketGoalsFor returns the goal reader of whatever ticket tools reg holds,
// or nil when it holds none. Every ticket tool shares one *TicketCore, so a
// --tools allowlist that keeps any of them keeps this.
func TicketGoalsFor(reg core.Registry) *TicketGoals {
	for _, t := range reg {
		if h, ok := t.(ticketCoreCarrier); ok {
			if tc := h.ticketCore(); tc != nil {
				return &TicketGoals{core: tc}
			}
		}
	}
	return nil
}

func (t *TicketGoals) get(ref string) (*ticket.Ticket, error) {
	s, err := t.core.open()
	if err != nil {
		return nil, err
	}
	return s.Get(context.Background(), ref)
}

// Read resolves ref, a full ID or a unique prefix, and reads the ticket.
func (t *TicketGoals) Read(ref string) (*GoalTicket, error) {
	tk, err := t.get(ref)
	if err != nil {
		return nil, err
	}
	return &GoalTicket{
		ID:          tk.ID,
		Title:       tk.Title,
		Description: strings.TrimSpace(tk.Body.Description),
		Criteria:    ticket.Checklist(tk.Body.AcceptanceCriteria),
		tk:          tk,
	}, nil
}

// Criteria counts the ticket's acceptance criteria and the checked ones.
func (t *TicketGoals) Criteria(id string) (checked, total int, err error) {
	tk, err := t.get(id)
	if err != nil {
		return 0, 0, err
	}
	for _, c := range ticket.Checklist(tk.Body.AcceptanceCriteria) {
		total++
		if c.Checked {
			checked++
		}
	}
	return checked, total, nil
}

// ErrNoTaskBoard is a seed into a session without the task tools. Nothing
// could then close a task, so no criterion could be checked.
var ErrNoTaskBoard = errors.New("no task board")

// Seed puts one task per unchecked criterion on board, the way a claim does,
// and returns how many it made. A board whose open tasks all came from this
// ticket already holds its work, perhaps from an earlier claim, so Seed keeps
// them and adds a task only for an unchecked criterion that no open task
// carries, such as one written after the claim. Open tasks of other work
// refuse the seed with seedFromCriteria's reason, because two lists of work
// mixed on one board cannot be told apart afterwards.
func (t *TicketGoals) Seed(board TaskBoard, g *GoalTicket) (int, error) {
	if board == nil {
		return 0, ErrNoTaskBoard
	}
	open, ours := 0, 0
	have := map[int]bool{}
	for _, task := range board.List() {
		if task.Status.IsTerminal() {
			continue
		}
		open++
		if task.Ticket == g.ID && task.Criterion > 0 {
			have[task.Criterion] = true
			ours++
		}
	}
	if open > 0 && open == ours {
		specs := criterionSpecs(g.ID, g.Criteria, have)
		if len(specs) == 0 {
			return 0, nil
		}
		made, err := board.Create(specs)
		if err != nil {
			return 0, err
		}
		return len(made), nil
	}
	rep := seedFromCriteria(board, g.tk)
	if rep == nil {
		return 0, ErrNoTaskBoard
	}
	if rep.Created == 0 {
		return 0, errors.New(rep.Skipped)
	}
	return rep.Created, nil
}
