package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
)

// spawnTargetPlaceholder is the text in a fan-out task that each target
// replaces.
const spawnTargetPlaceholder = "{target}"

// maxSpawnTargets bounds one fan-out call. The swarm's own concurrency limit
// still applies to each spawn.
const maxSpawnTargets = 8

// fanOut starts one sub-agent for each of a.Targets, with the task template's
// {target} replaced by that target (TKT-01M8YH38AS).
//
// 🔑 Each target goes through Execute as a single spawn, with the same
// tier, persona, schema and route. The fan-out adds no second path, so
// trust, the route check, the rung record and step-up stay what one spawn
// does. It saves the host the cost of N briefs, which is why a host did the
// many-target work itself.
//
// The checks that can fail for the whole call run before any spawn. A spawn
// that fails part-way stops the fan-out, and the result names what started.
func (t *SwarmSpawnTool) fanOut(ctx context.Context, a swarmSpawnArgs, progress func(string)) (core.ToolResult, error) {
	targets, msg := checkSpawnTargets(a)
	if msg != "" {
		return toolErr("swarm_spawn: " + msg), nil
	}

	var started, notStarted []string
	var sb strings.Builder
	for i, target := range targets {
		if err := ctx.Err(); err != nil {
			notStarted = append(notStarted, targets[i:]...)
			fmt.Fprintf(&sb, "target %q: not started, the call was cancelled\n", target)
			break
		}
		one := a
		one.Targets = nil
		one.Task = strings.ReplaceAll(a.Task, spawnTargetPlaceholder, target)
		raw, err := json.Marshal(one)
		if err != nil {
			return core.ToolResult{}, fmt.Errorf("swarm_spawn: %w", err)
		}
		res, err := t.Execute(ctx, raw, progress)
		text := spawnResultText(res)
		if err != nil {
			text = err.Error()
		}
		if err != nil || res.IsError {
			notStarted = append(notStarted, targets[i:]...)
			fmt.Fprintf(&sb, "target %q: not started: %s\n", target, strings.TrimSpace(text))
			break
		}
		started = append(started, target)
		fmt.Fprintf(&sb, "target %q:\n%s\n", target, strings.TrimSpace(text))
		// The person allowed degraded sub-agents for this call once. The
		// rest of the call keeps that answer, so the gate does not ask N
		// times about one decision.
		if t.Trusted != nil && !t.Trusted() {
			a.AllowUntrusted = true
		}
	}

	var head string
	switch {
	case len(notStarted) == 0:
		head = fmt.Sprintf("swarm_spawn: started %d sub-agents, one for each target.\n\n", len(started))
	case len(started) == 0:
		return toolErr("swarm_spawn: no sub-agent started.\n\n" + sb.String()), nil
	default:
		head = fmt.Sprintf("swarm_spawn: started %d of %d sub-agents, and then stopped. These targets have no sub-agent: %s. The started sub-agents keep running.\n\n",
			len(started), len(targets), strings.Join(notStarted, ", "))
	}
	return core.ToolResult{Content: []provider.Content{provider.TextBlock{Text: head + sb.String()}}}, nil
}

// checkSpawnTargets validates a fan-out call before any spawn. It returns the
// trimmed targets, or a refusal.
func checkSpawnTargets(a swarmSpawnArgs) ([]string, string) {
	if !strings.Contains(a.Task, spawnTargetPlaceholder) {
		return nil, "with targets, the task is a template, and it must hold " + spawnTargetPlaceholder + ". The tool puts each target in its place."
	}
	if len(a.Targets) > maxSpawnTargets {
		return nil, fmt.Sprintf("targets holds %d items, and one call takes at most %d. Split the list into several calls.", len(a.Targets), maxSpawnTargets)
	}
	if strings.TrimSpace(a.Ticket) != "" {
		return nil, "ticket and targets do not go together, because one ticket is claimed for one sub-agent. Spawn the ticket on its own."
	}
	seen := make(map[string]bool, len(a.Targets))
	out := make([]string, 0, len(a.Targets))
	for _, raw := range a.Targets {
		target := strings.TrimSpace(raw)
		if target == "" {
			return nil, "targets holds an empty item. Give each target a value."
		}
		if seen[target] {
			return nil, fmt.Sprintf("targets holds %q twice. Give each target once.", target)
		}
		seen[target] = true
		out = append(out, target)
	}
	return out, ""
}

// spawnResultText is the text of one spawn's result.
func spawnResultText(r core.ToolResult) string {
	var sb strings.Builder
	for _, c := range r.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			sb.WriteString(tb.Text)
		}
	}
	return sb.String()
}
