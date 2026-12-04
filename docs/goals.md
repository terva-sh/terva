# Goals

A goal keeps a session at work on one task until a check passes. You set an
objective, an optional check command, and a budget. After each turn, terva
decides whether the goal is met. When it is not, terva sends the model the
next nudge, so you do not have to type "keep going" each time the model
stops.

A goal is for a task that stops often but needs no new information from you:
a test suite that fails in several places, a build that breaks in a new way
after each fix, a migration with many small steps. A goal adds no authority.
The session keeps its approval mode, and every tool call and every check run
gets the same approval decision it gets without a goal.

The design record is `docs/proposals/goal-driver.md`, which the development
tree carries.

## Start a goal

Type `/goal` and the objective in the TUI:

```text
/goal make the provider tests pass on the new retry policy --check "go test ./packages/provider/..." --max-time 4h --max-cost 10
```

terva runs the check once before the first prompt. When the check already
passes, the goal ends as verified at once, with no model call. Otherwise,
terva sends the objective to the model as the first message, and the session
runs a normal turn.

| Flag | Value | Default |
|---|---|---|
| `--check CMD` | the command that decides the goal. It passes when it exits 0. Quote a command that has spaces. | none: a self-check |
| `--check @name` | a preset from `goal_checks` in your user configuration | |
| `--check-timeout D` | the limit on one run of the check, such as `20m` | `goal_check_timeout`, else `10m` |
| `--max-time D` | the wall clock, such as `4h`. It runs through pauses and approval prompts. | `8h` |
| `--max-cost N` | the most the goal may spend, in US dollars | no cap |

The flags can come in any order after the objective. Put the objective in
quotes when it contains a word that starts with `--`.

## Work a ticket to done

In a workspace with a `.tickets` store, give a ticket ID in place of the
objective:

```text
/goal TKT-01M8S9KXF --max-time 4h
```

A unique prefix of the ID works, as it does with `git ticket`. terva then does
these steps:

1. It takes the objective from the ticket's title. The first message carries
   the ticket's description and its acceptance criteria.
2. It puts one task for each unchecked criterion on the session's task list,
   the same tasks that `ticket_claim` makes. When the list already holds open
   tasks from that ticket, terva keeps them.
3. After each turn, it counts the checked criteria. The model checks a
   criterion when it closes the task made from it, with the evidence.

The goal is met when every criterion is checked. With `--check`, the check
must pass as well, and the goal ends as verified. Without `--check`, the goal
ends as self-checked when the last criterion is checked. The model makes no
`done` call for that, and a `done` call does not end a ticket goal. A passing
check does not end a ticket goal while a criterion is open, and that includes
the check before the first prompt.

The criteria are a self-check: the model closes the tasks, and nothing
outside the model confirms the work. Add `--check` when that is not enough.

terva refuses a ticket goal, and says why, in these cases:

- the ticket has no acceptance criteria, or every criterion is already
  checked. A goal on such a ticket would end at its first evaluation.
- an unchecked criterion has no text. No task can check it, so the goal could
  never be met.
- the session has no ticket tools or no task tools, such as a session started
  with `--no-ticket`.
- the task list holds open tasks of other work. Archive them with
  `task_archive`, then start the goal again.

To start a goal whose objective looks like a ticket ID, put the objective in
quotes.

## Watch it run

While a goal is open, the status bar shows a chip such as:

```text
goal 3 · 2h14m left · $1.80 · check: command
```

The chip shows the attempt, the time left on the wall clock, the spend since
the goal started, and the check kind: `command` for an external check, `self`
for a self-check. A paused goal shows `paused` in place of the time left. A
ticket goal adds the ticket and its criteria count, such as
`TKT-01M8S9KXF criteria 2/7`.

`/goal status` prints the objective, the state, the attempts, the rung of the
nudge ladder, the time and the spend, the tier the goal ends on when it is
met, and the last lines of the last check output.

Each message that terva sends for the goal shows as a note from terva with the
label "goal", never as your words. A session replay shows it the same way.

In terva web, type the same `/goal` line in the composer. A panel above the
composer shows the goal, with stop and resume buttons, and the end report. The
[web interface guide](web-interface.md#the-goal-panel) describes it.

## Stop, pause, and resume

- `/goal stop` ends the goal. It cancels the goal's running turn, check, or
  wait.
- An interrupt (esc) pauses the goal. terva does not prompt again over you.
- A message that you type during a goal goes ahead of the next nudge.
- `/goal resume` resumes a paused goal. The nudge ladder starts again at
  rung 1.
- After a restart, a goal that was running comes back paused. A goal whose
  wall clock ran out while terva was down ends as out of time.
- A goal whose wall clock or cost cap ran out while it was paused ends when
  you try to resume it, and terva says why.

## How a goal ends

terva shows one end report when a goal ends. It names the outcome, the
attempts, the time, and the cost, and it lists the files the goal changed with
the test files first.

| Outcome | What it means |
|---|---|
| verified | the external check passed |
| self-checked | the goal had no check, and the model said the work is complete, or the model checked the last criterion of a ticket goal |
| blocked | the model said that a person must act, and gave the reason |
| out of time | the wall clock ran out |
| out of budget | the cost cap ran out |
| stopped | you stopped it |
| stuck on rung 3 | the check failed the same way three times in a row |

A verified goal means that the check command passed. It does not mean that
the tests are unchanged. The model can edit or delete a test to make a check
pass, so read the test files at the top of the changed list.

A self-checked goal ends on the model's own claim. Every surface labels it
self-checked, never verified. Add `--check` when the claim is not enough.

## The goal tool

While a goal runs, the model has one more tool, `goal`. It leaves the tool
set when the goal pauses or ends. The tool changes no file and grants no
authority, so it runs with no prompt, in plan mode too.

| Action | Arguments | Effect |
|---|---|---|
| `done` | `evidence` | asks terva to evaluate the goal after the turn. With a check, the check decides. Without one, the goal ends as self-checked. On a ticket goal, the criteria decide. |
| `blocked` | `reason` | ends the goal and the turn, and shows you the reason |
| `wait` | `duration`, `reason` | ends the turn. terva waits with no model call, runs the check, and evaluates the goal. The time left on the wall clock caps the wait. |

The tool joins the tool set when the goal starts, which falls at a turn
boundary. The next turn writes the prompt cache once, and terva shows a
notice that the prompt was rebuilt. The same happens when the goal pauses or
ends.

## The nudge ladder

| Rung | When | The nudge |
|---|---|---|
| 1 | the first failure, or a new failure | continue, with the objective and the tail of the check output |
| 2 | the same failure twice in a row | list what blocks you, then try a different approach |
| 3 | the same failure three times in a row | the goal stops as stuck |

terva compares two check outputs after it replaces each run of digits with
one placeholder, so a duration or a timestamp does not count as progress. A
goal without a check climbs when the workspace has not changed since the last
nudge.

## Checks

A check runs through the session's own `bash` tool. In `workspace` and `yolo`
it runs with no prompt. In `auto-edit` and `ask` it asks you first, so a goal
in those modes waits for you at each check. In `plan` the policy refuses it,
and the goal pauses. A refused approval pauses the goal. A check that cannot
run pauses the goal too, because it says nothing about the work.

A check that runs past its timeout is a failure. The output names the
timeout, so you can raise it with `--check-timeout`.

### Presets

Keep the checks you use often in your user configuration:

```json
{
  "goal_checks": {
    "ci": "just ci",
    "pr": "scripts/pr-green.sh"
  },
  "goal_check_timeout": "15m"
}
```

Then start a goal with `--check @ci`. terva reads `goal_checks` and
`goal_check_timeout` from user configuration only. A preset that only project
configuration defines fails, and the message says why: a cloned repository
must not choose a command that terva runs in a loop. The model sees a preset
as its `@name`, and the command stays in your configuration.

### Check the current state, then return

A check reports the current state and returns. It must not wait for a slow
external process. A check that waits for CI holds its timeout for the whole
CI run, and a slow runner turns a pending run into a false failure.

To drive a pull request to green, write a check that asks whether its
statuses pass now, and exits nonzero while they are pending or red:

```bash
#!/bin/sh
# scripts/pr-green.sh: exit 0 only when every status on the PR passes.
state=$(gh pr checks --json state --jq '[.[].state] | unique | join(",")')
[ "$state" = "SUCCESS" ]
```

```text
/goal get the PR green --check @pr --max-time 6h
```

While CI runs, the model calls the `goal` tool with `wait` and a duration.
terva then sleeps with no model call, runs the check again, and does not
climb the ladder on the attempt after a wait. The wait counts against the
wall clock.

## Who can start a goal

A person starts a goal, in a session they attend. A routine and a wake
cannot start one or resume one. A wake that reaches a session with a paused
goal runs as an ordinary message and leaves the goal paused.

A session that a talkoot drives cannot run a goal, and a swarm sub-agent's
session cannot either, because neither has a person at each turn.

## Control plane

A client drives a goal with the `goal.start`, `goal.stop`, `goal.resume`, and
`goal.get` verbs, and follows it with the `goal` event. The
[controllers reference](controllers.md) documents the parameters and the
`GoalView` payload.
