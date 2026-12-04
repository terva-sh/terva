# Watchers: wake a session when something changes

A session that waits on something outside it can set a **watcher**. A
watcher runs a shell command on a schedule, with no model. When the output
changes, terva starts a turn in that session, and the turn reads the old
output and the new one. A check that finds nothing new costs no model call.

Use a watcher for a state that changes in minutes or hours: a CI run, a
deploy, a review request, a ticket list. An agent that would otherwise poll
with `sleep` in a loop spends a model call at each look, and it holds its turn
open while it waits.

A watcher of a session is apart from a talkoot watcher. A
[talkoot routine](talkoot.md#approve-work-on-a-schedule) of the kind
`watcher` belongs to a team and wakes a team member. A session watcher
belongs to one session and wakes that session. Both run the command the same
way.

## Turn watchers on

Watchers are off until your user configuration turns them on. Add the
`session_watchers` key to `~/.terva/config.json` (or `$TERVA_HOME/config.json`):

```json
{
  "session_watchers": {
    "per_session": 3,
    "turns_per_day": 6,
    "spend_usd_per_day": 1
  }
}
```

| Field | Meaning | Default |
|---|---|---|
| `per_session` | The most watchers one session may hold, the paused ones included. Watchers are off below 1. | required |
| `turns_per_day` | The most turns one watcher may start in a day. A watcher may ask for fewer, and never for more. | 6 |
| `spend_usd_per_day` | The most that the turns of one watcher may spend in a day, in dollars. A watcher may ask for less, and never for more. | 1 |

The daemon reads the key again at each check. Remove it, and each watcher
stops at its next time and waits, unchanged, until you add the key back.
Lower a cap, and it binds the watchers that you approved before. A higher
cap does not raise a watcher past what you approved.

A project's `.terva/config.json` cannot set the key, in a trusted project
too. A watcher starts turns that no person typed, and a cloned repository
must not decide that.

Watchers need the daemon. Run `terva web` or `terva serve`, and use a session
there. A watcher fires from the daemon's
[timer service](scheduled-jobs.md#the-daemons-timer-service), which keeps it
across a restart. The plain terminal (`terva` with no daemon) ends with its
window, so it refuses a watcher and says why.

## Set a watcher

The agent sets a watcher with the `watch` tool. You can ask it to: "watch the
CI run of this branch and tell me when it ends."

A call gives:

- `command`: the shell command of each check, on one line, at most 1,024
  bytes. Join its parts with `;` or `&&`.
- `schedule`: when the command runs, in the forms that a routine takes:
  `every 10m`, `daily 07:30`, `weekdays 09:00 Europe/Helsinki`. A check runs
  at most every two minutes.
- `reason`: one line that says what the watcher waits for. Each of its turns
  reads it.
- `ends_in_hours`: how long the watcher lives, from 1 to 720 hours. The
  default is one week, so a watcher that a session forgot stops by itself.
- `turns_per_day` and `spend_usd_per_day`: lower caps than the key's, when
  the work needs fewer turns.

**You approve each call.** The `watch` tool asks in every approval mode
except `yolo`, and plan mode refuses it. The approval shows the command in
full, the directory that it runs in, the schedule, the end, and both caps,
exactly as the daemon stores them. A call that the daemon would refuse says
so in the approval.

An "always" answer does not carry over to the next call. The session does not
keep a grant for this tool, a saved rule is not written, and an
[approval classifier](permissions.md#the-approval-classifier) cannot approve
the call for you. Each watcher is a new grant of authority, so each one gets
your answer. A deny rule or a denial by the classifier still refuses the
call.

Write the command so that it prints only the state that you wait for. A time,
a duration or a count that moves changes the output at each check, and each
change starts a turn. Filter such text out:

```sh
gh run list --branch feat/import --limit 1 --json status,conclusion -q '.[0] | "\(.status) \(.conclusion)"'
```

The first check records the output that later checks compare with. It starts
no turn.

## What the command may do

The command runs under the same confinement as a talkoot watcher's
([talkoot.md](talkoot.md#what-a-watchers-command-may-do)). It cannot change a
file outside its own state directory. It can read any file that you can
read, and it can reach the network and local sockets, because a watcher such
as `gh` or `tea` reads a server. The command starts in the session's
directory, and `TMPDIR` points inside the state directory.

A watcher runs only on Linux with Landlock and on macOS. Another host refuses
the call, and the approval says why.

## What a change does

When the output differs from the last one that the session heard of, the
daemon writes the two outputs to files and queues a text into the session.
The text names the watcher, its reason, its command, and the two files. The
read tool marks the text of those files as outside data, because a server
wrote it and not you.

A change goes only into an idle session. While a turn works, the change waits,
and the next check finds it again. A turn that you started keeps its own
authority, and a watcher's text never arrives in the middle of it.

The session does not need to be open. The daemon opens the session to queue
the change, and a client that opens it later sees the turn in its history. A
session that another terva holds open cannot take the change, and the change
waits for the next check.

## A watcher's turn has no person present

A turn that a watcher started runs with less authority than one that you
started.

- **It cannot merge.** The [unattended merge rule](permissions.md#the-unattended-merge-rule)
  holds, as for a talkoot routine. The turn may push its own branch and open
  a pull request.
- **It cannot set a watcher.** No person is present to approve one.
- **It takes no earlier grant.** An "always" answer that you gave in this
  session, and an approval by the
  [approval classifier](permissions.md#the-approval-classifier), do not
  answer its calls. A call that would ask you asks, and the turn waits for
  your answer. Rules and the approval mode still hold.
- **Its sub-agents carry the mark of unattended work.** Their gate holds the
  merge rule, and each of their review requests is refused.
- **It stops at its watcher's caps.** A change past `turns_per_day` waits for
  the next day. A turn whose spend passes `spend_usd_per_day` stops at its
  next step, and the session shows why. A turn that cancels its own watcher
  keeps that watcher's spend cap until you write.

The session stays in that state until you write to it. A report on
sub-agents does not end it. Your next message makes the session yours again.

## A failed command pauses the watcher

A command that exits with a failure, runs past two minutes, or prints more than
256 KiB pauses its watcher. The daemon removes the watcher's timer and keeps
its record with the cause, and it tells the session in a turn. A session at
work hears of it at its next step.

The text of the failure goes into the watcher's `paused.txt`, and not into
the session's prompt, because a server can write it. The read tool marks the
file as outside data. The **Watchers** pane shows that text to you.

A paused watcher runs no check. Cancel it. If the work still needs a watcher,
fix the command and set a new one, which you approve again.

## See and cancel the watchers

- The agent lists the session's watchers with the `watchers` tool, and
  cancels one with `cancel` and its id. That tool only lists and takes
  authority away, so it runs with no approval, in plan mode too.
- In the web app, a session that holds a watcher has a **Watchers** pane. It
  shows each watcher's command, schedule, end, and what it spent today, with
  a **Cancel** button.
- In the terminal, `/watchers` lists them, and `/watchers cancel <id>` stops
  one.
- The **Timers** pane lists each watcher's timer with the other timers of the
  daemon.

A cancel removes the timer, stops a check at work, and removes the watcher's
files. Deleting or archiving the session cancels each of its watchers.

## Where the files are

Each watcher keeps a directory under
`$TERVA_HOME/timers/<daemon>/sessions/<session>/<watcher>/`:

| Path | What it holds |
|---|---|
| `watcher.json` | The watcher as you approved it, and the counts of its day |
| `seen.txt` | The output that the session last heard of |
| `state/` | The one directory that the command may write to |
| `changes/` | The two files of each of the last few changes |
| `paused.txt` | The text of the failure that paused the watcher |

## See also

- [always-on.md](always-on.md): a team that works while you are away
- [scheduled-jobs.md](scheduled-jobs.md): a job on a system timer, and the
  daemon's timer service
- [permissions.md](permissions.md): approval modes, the merge rule, and the
  classifier
