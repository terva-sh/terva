package workspace

import (
	"fmt"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/i18n"
)

// largeLogTaskRunes is how much of a task the notice quotes.
const largeLogTaskRunes = 48

// largeLogNotice says which sub-agent event logs are larger than
// swarm.LargeLogBytes, and how to archive one. One log names its agent,
// task and size. Several give a count and name the largest, so the notice
// stays one line however many logs there are.
func largeLogNotice(logs []swarm.LargeLog) string {
	if len(logs) == 0 {
		return ""
	}
	big := logs[0]
	for _, l := range logs[1:] {
		if l.Bytes > big.Bytes {
			big = l
		}
	}
	task := shortTask(big.Task)
	if len(logs) == 1 {
		return i18n.P("swarm.large_log.one",
			"sub-agent %s (%q) has a %s event log. /swarm archive %s compresses it.",
			big.ID, task, logSize(big.Bytes), big.ID)
	}
	return i18n.P("swarm.large_log.many",
		"%d sub-agent event logs are larger than %s. The largest is %s (%q) at %s. /swarm archive <id> compresses one.",
		len(logs), logSize(swarm.LargeLogBytes), big.ID, task, logSize(big.Bytes))
}

func shortTask(task string) string {
	r := []rune(task)
	if len(r) <= largeLogTaskRunes {
		return task
	}
	return string(r[:largeLogTaskRunes-1]) + "…"
}

// logSize writes n in MiB, or in GiB from 1 GiB up.
func logSize(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", n>>20)
}
