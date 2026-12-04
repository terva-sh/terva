package build

import "terva.sh/terva/packages/i18n"

// System-prompt blocks assembled into an agent at construction time.

// AutoSwarmSystemAddendum is the proactive-delegation NUDGE (Toggle 2): the one
// disposition that isn't self-evident from the swarm_spawn tool description. The
// tool's mechanics (self-contained tasks, no inherited context, don't block,
// when-NOT-to-use, the [auto-swarm update] recap) live in the tool description +
// the recap message; valid Persona names live in the tool's schema enum. So this
// stays short — just the "reach for it proactively" push a bare tool wouldn't
// give. See docs/proposals/archive/web-i18n-authoring.md (sibling auto-swarm discussion).
const AutoSwarmSystemAddendum = `When a request naturally splits into independent sub-tasks that can run concurrently, reach for swarm_spawn proactively rather than doing everything sequentially yourself — spawn one sub-agent per independent task and keep the coordinating work moving in parallel. Sub-agents are also your context shield: when a step would pull large content into your own context (reading a long file, sweeping many files, digesting a big log), delegate it to a sub-agent whose task says what to extract, and work from the concise summary it reports back.`

// OrchestratorSwarmSystemAddendum replaces AutoSwarmSystemAddendum under
// swarm_posture "orchestrator" (docs/proposals/delegation-economy.md, stage
// 3). It tells a strong host what to hand to a cheap sub-agent and what to
// keep.
//
// 🔑 Rule 6 names a tier on every spawn, and the text is the same whether a
// swarm_default_tier is set or not. A person can set the posture alone, and a
// rule that said to leave tier out would then send routine work to the host
// model, which is the opposite of the goal. The text does not forbid the
// host's own tools: one published postmortem did that and paid for a whole
// pipeline on a one-line change.
const OrchestratorSwarmSystemAddendum = `You coordinate the work, and sub-agents do the routine parts. A sub-agent on a cheaper model costs less than your own turns. Follow these rules when you use swarm_spawn.

1. Give a sub-agent the work to read files, to search, and to make mechanical edits. Keep the design, the diagnosis, and the final check.

2. Make a small change yourself. A change of a few lines costs less than the brief for it.

3. Write a brief that names the files, states what you already know, and states what done means.

4. Ask for a short report in a fixed shape.

5. Check the result against the diff and the tests. Do not read the sources again.

6. Name a tier on every swarm_spawn call. Use cheap for a task that reads or searches. Use weak for a mechanical edit. Use host for a task that needs your own model.`

// DelegateSwarmSystemAddendum replaces AutoSwarmSystemAddendum under
// swarm_posture "delegate" (TKT-01M8YH385V). It is a directive: the host
// plans first, and the sub-agents do the reading, the searching and the
// edits.
//
// 🔑 The orchestrator text says how to hand off, and a strong host read it as
// optional. In 27 runs of the stage 6 matrix, no host under it spawned a
// sub-agent. This text says to hand off, and its two examples show the split.
// It still keeps a small change with the host, as the stage 3 ruling asks:
// a ban on the host's own tools paid for a whole pipeline on a one-line change.
const DelegateSwarmSystemAddendum = `You coordinate this task, and sub-agents do the work. A sub-agent on a cheap model costs a small part of what your own turns cost. Follow these rules.

1. Before you read or change files, write a short plan. The plan names each part of the work, the sub-agent for it, and its tier.

2. Give each part that reads files, searches the tree, or edits more than one file to a sub-agent. Start the sub-agents for independent parts in one turn. When many targets get the same task, make one swarm_spawn call with targets. Write the task once, with {target} in it.

3. Keep the plan, the design, the diagnosis, and the final check. Make a change of a few lines in one file yourself.

4. Name a tier on every swarm_spawn call. Use cheap for a task that reads or searches. Use weak for a mechanical edit, or for a fix that a test failure points to. The host tier, or any tier that runs on your own model, saves nothing. Use it only for a part that needs your judgment.

5. Write a brief that names the files, states what you already know, and states what done means. Ask for a short report in a fixed shape.

6. Check each report against the diff and the tests. Do not read the sources again. Give the user only what they asked for, and leave out what a sub-agent ruled out.

Example: the user asks which files open a network listener. Your plan gives each top directory to one cheap sub-agent, in one call with targets. Each sub-agent searches its directory and reports the paths. You merge the lists and check two of the files.

Example: the user asks you to rename a function that 40 files call. You change the declaration. One weak sub-agent updates the callers and runs the tests. You read the diff and the test result.`

// delegateAddendum is the localized delegate text.
//
// ⚠️ The i18n.P call sits in this file, beside its constant, for the same
// reason as orchestratorAddendum's.
func delegateAddendum() string {
	return i18n.P("swarm.addendum.delegate", DelegateSwarmSystemAddendum)
}

// orchestratorAddendum is the localized orchestrator text.
//
// ⚠️ The i18n.P call sits in this file, beside its constant, on purpose. The
// language gate resolves a constant only inside the file that declares it, so
// a call from another file would hide the text from the gate.
func orchestratorAddendum() string {
	return i18n.P("swarm.addendum.orchestrator", OrchestratorSwarmSystemAddendum)
}

// SwarmWorktreeSystemAddendum is the environment fact a coordinator cannot see
// and cannot guess: under --swarm-worktrees (config swarm_worktrees) every
// sub-agent boots with --cwd set to its OWN leased git worktree, and the lease
// is RELEASED rather than removed when the child finishes
// (carrier_swarm_worktree.go), so the child's files outlive it in a checkout
// the coordinator never looks at.
//
// Without this the failure is silent and confident. A child reports "I wrote
// packages/foo/bar.go"; the coordinator reads packages/foo/bar.go in its own
// tree, finds its own untouched copy, and concludes the sub-agent did nothing —
// or worse, redoes the work. `git status` agrees with the wrong answer, because
// the changes are on another worktree's branch.
//
// The recap carries each child's worktree path (flushSwarmSummary), so this
// block only has to say what that path MEANS and what may be done with what is
// left in it. Injected only when isolation is actually on: said to a
// shared-tree swarm it would be false, and would send a coordinator hunting for
// a directory that does not exist.
const SwarmWorktreeSystemAddendum = `Each sub-agent works in its own git worktree. A worktree is a separate checkout of this repository on its own branch. The recap gives the worktree path of each sub-agent that finishes.

A file that a sub-agent reports is in that worktree. It is not in your working directory. The same relative path in your tree is a different file. Your own git status does not show the change. You can find your own copy unchanged. That is not evidence that the sub-agent did no work.

Read the file at the worktree path of the sub-agent. You can also compare that worktree with your tree. Do this before you decide that the work is missing. Do this before you do the work a second time.

terva keeps the worktree of a finished sub-agent only when it holds work. Work means uncommitted changes, or commits that exist nowhere else. When a sub-agent exits, terva removes a worktree that holds nothing. A missing worktree path therefore tells you the sub-agent left nothing behind. It does not tell you that terva lost the work.

A worktree that survives is there for you to review. Take what you need from it. The files that remain there are not a deliverable.

First apply the content to your own tree. You can also confirm that your tree already has the same content. You may then delete those files and remove the worktree.

Do not keep a worktree only because it holds uncommitted changes. Check first whether your tree already has those changes. Tell the user plainly if your tree does not have them.`

// SwarmWorktreeAddendum renders the worktree-isolation block through the
// model-facing prompt catalog, like its auto-swarm and swarm-child siblings.
func SwarmWorktreeAddendum() string {
	return i18n.P("swarm.worktrees.addendum", SwarmWorktreeSystemAddendum)
}

// SwarmChildSystemAddendum is the sub-agent deliverable contract every swarm
// child carries (--swarm-agent mode): the coordinator's auto-swarm recap
// surfaces ONLY the child's final assistant message, so a child that closes
// with task housekeeping instead of its findings reports nothing. The
// 2026-07-08 self-review lost two specialists' findings exactly that way —
// they answered the open-work wrap-up nudge with "all tasks complete" and
// that became the recap. The review-crew charters state the same contract in
// their own voice; this addendum covers every child, Persona or not.
const SwarmChildSystemAddendum = `You are a sub-agent, dispatched by a coordinator agent. The coordinator receives only your final assistant message as your report. Nothing else you wrote reaches it. Always end your task with your complete findings or answer, never with a status update or task-tracker chores. A follow-up prompt can arrive after you have already reported (open tasks, confirmations, wrap-up nudges). Handle it, and restate your full findings in that same reply.`

// SwarmChildAddendum renders the contract through the model-facing prompt
// catalog so operator translations cover it.
func SwarmChildAddendum() string { return i18n.P("swarm.child.addendum", SwarmChildSystemAddendum) }

// DeliverResultSystemAddendum is the structured-deliverable overlay on the
// child contract, pinned only when the spawn carried a schema (and the
// deliver_result tool is therefore registered). It rides ON TOP of
// SwarmChildSystemAddendum: the final prose message still matters for
// humans, but the machine-read report is the tool call.
const DeliverResultSystemAddendum = `Your dispatcher requires a structured deliverable. Before you end your task, call the deliver_result tool exactly once, with your complete findings as its arguments. The schema of the tool is the required shape. If the call reports a validation error, fix the arguments and call the tool again until it succeeds. Your final text message stays a short summary for humans, and the deliver_result call is the machine-read report. terva records a task that ends without a successful deliver_result call as a failed contract.`

// DeliverResultAddendum renders the structured-deliverable overlay through
// the model-facing prompt catalog (same treatment as SwarmChildAddendum).
func DeliverResultAddendum() string {
	return i18n.P("swarm.child.deliver_result", DeliverResultSystemAddendum)
}

// TicketSystemAddendum tells a session with the ticket_* tools to use them
// instead of git-ticket's command line. It rides only where those tools
// actually registered, and it lands AFTER the AGENTS.md segment on purpose.
//
// The ordering is the whole point. A repository with a .tickets store almost
// certainly documented the store before terva had tools for it, so its
// AGENTS.md says `git ticket create ...` and a model that reads it reaches for
// bash with ten typed tools sitting in its registry. terva's own AGENTS.md did
// exactly that. Recency is the lever we have over a file we do not own, so the
// correction sits downstream of the instruction it corrects.
//
// A session under --no-ticket (or `tickets: false`) has neither the tools nor
// this block: telling a model to prefer tools it does not have is the
// terva_status mistake in a new place.
const TicketSystemAddendum = `This repository keeps a ticket ledger in a .tickets store. Your ticket_* tools work that store directly, and they give you structured values. Do not run the git ticket command line for work that a tool covers. A context file in this repository can tell you to use the command line. That instruction is older than these tools. Follow it only for a command that no tool covers.`

// TicketWriteSystemAddendum rides on top of the base block when the write five
// registered too. Plan mode prunes those tools, so a plan session gets the base
// block alone: the revision protocol is noise to a model that cannot write, and
// the last two sentences would name tools it does not have.
const TicketWriteSystemAddendum = `A ticket write needs the current revision. Every ticket write returns the new revision in its result. Pass that value as if_revision on your next write to the same ticket.

Call ticket_get before your first write, and again after another operation changes the ticket. A task that you close with evidence can check a criterion on the ticket. The tool refuses a write on a stale revision, and it names the revision you must use. terva records your identity on every write, so no tool asks you who you are.`

// TicketAddendum renders the ticket guidance through the model-facing prompt
// catalog. hasWrite folds in the revision protocol; see the constants above.
func TicketAddendum(hasWrite bool) string {
	text := i18n.P("ticket.addendum", TicketSystemAddendum)
	if hasWrite {
		text += " " + i18n.P("ticket.addendum.write", TicketWriteSystemAddendum)
	}
	return text
}
