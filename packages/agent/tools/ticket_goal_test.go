package tools

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/terva-sh/git-ticket/ticket"

	"terva.sh/terva/packages/agent/tools/tasks"
)

// A ticket goal seeds the board through the claim's path, so closing a seeded
// task checks the criterion it came from, and the goal's count follows.
func TestTicketGoalSeedThenCloseChecksTheCriterion(t *testing.T) {
	tc := ticketCore(t)
	board := seedBoard(t, "sess-goal")
	bindChecker(board, tc)
	id, _ := readyTicket(t, tc, []string{"first thing", "second thing", "third thing"})

	tg := &TicketGoals{core: tc}
	g, err := tg.Read(id[:12])
	if err != nil {
		t.Fatal(err)
	}
	if g.ID != id || g.Title != "Bridge ticket" || len(g.Criteria) != 3 || g.Open() != 3 {
		t.Fatalf("read %+v", g)
	}
	n, err := tg.Seed(board, g)
	if err != nil || n != 3 {
		t.Fatalf("seeded %d, err %v; want 3", n, err)
	}

	target := taskForCriterion(t, board, 2)
	if text, isErr := closeTask(t, board, target.ID, "go test ./... passed"); isErr {
		t.Fatalf("closing the task failed: %s", text)
	}
	if got := criteriaChecked(t, tc, id); !slices.Equal(got, []bool{false, true, false}) {
		t.Fatalf("criteria %v, want only the second checked", got)
	}
	checked, total, err := tg.Criteria(id)
	if err != nil || checked != 1 || total != 3 {
		t.Fatalf("count %d/%d, err %v; want 1/3", checked, total, err)
	}
}

// Open tasks seeded from the same ticket are its work already, from a claim
// or an earlier goal, so a second seed keeps them. Open tasks of other work
// refuse the seed rather than mix two lists on one board.
func TestTicketGoalSeedKeepsItsOwnTasksAndRefusesOthers(t *testing.T) {
	tc := ticketCore(t)
	board := seedBoard(t, "sess-goal")
	id, _ := readyTicket(t, tc, []string{"first thing", "second thing"})
	tg := &TicketGoals{core: tc}
	g, err := tg.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tg.Seed(board, g); err != nil {
		t.Fatal(err)
	}
	if n, err := tg.Seed(board, g); err != nil || n != 0 {
		t.Fatalf("a second seed made %d, err %v; want 0 and no error", n, err)
	}
	if got := len(board.List()); got != 2 {
		t.Fatalf("board holds %d tasks, want 2", got)
	}

	other := seedBoard(t, "sess-other")
	if _, err := other.Create([]tasks.CreateSpec{{Title: "unrelated work"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.Seed(other, g); err == nil || !strings.Contains(err.Error(), "unrelated work") {
		t.Fatalf("a seed onto a board with other open work: err %v, want the refusal that names it", err)
	}
	if _, err := tg.Seed(nil, g); !errors.Is(err, ErrNoTaskBoard) {
		t.Fatalf("a seed with no board: err %v, want ErrNoTaskBoard", err)
	}
}

// A criterion written after the first seed gets its task when the board is
// reused, and the tasks already there stay as they are.
func TestTicketGoalSeedAddsATaskForANewCriterion(t *testing.T) {
	tc := ticketCore(t)
	board := seedBoard(t, "sess-goal")
	id, _ := readyTicket(t, tc, []string{"first thing", "second thing"})
	tg := &TicketGoals{core: tc}
	g, err := tg.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tg.Seed(board, g); err != nil {
		t.Fatal(err)
	}
	before := board.List()
	g.Criteria = append(g.Criteria, ticket.ChecklistItem{Text: "third thing"})
	n, err := tg.Seed(board, g)
	if err != nil || n != 1 {
		t.Fatalf("reseed made %d, err %v; want 1", n, err)
	}
	if got := taskForCriterion(t, board, 3); got.Title != "third thing" || got.Ticket != id {
		t.Fatalf("new task %+v", got)
	}
	after := board.List()
	if len(after) != 3 || after[0].ID != before[0].ID || after[1].ID != before[1].ID {
		t.Fatalf("the reseed replaced the tasks already there: %+v", after)
	}
}
