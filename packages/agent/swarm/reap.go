package swarm

import "time"

// ReapIdle stops each live agent whose last task ended at least after ago and
// that has taken no turn since. It returns the ids it stopped, in creation
// order. after of zero or less does nothing, which is the "off" setting.
//
// A child is a daemon: after task_end it waits on its inbox with Status
// running, and it holds its own extension processes while it waits. Quiet
// time alone cannot tell such a child from one inside a slow tool, which is
// why the retention sweep (SweepRetention) never touches a live agent. The
// task state can tell them apart. An agent in the middle of a task is never
// idle, however quiet, so it is never a candidate here.
//
// The stop is Stop's: the inbox shutdown first, then the context cancel after
// StopGrace. The agent ends as killed and keeps its record, so Resume can
// revive it. An agent that Config.Retain keeps is skipped, because its host
// sends it more work later.
func (f *Swarm) ReapIdle(after time.Duration) []string {
	if f == nil || after <= 0 {
		return nil
	}
	now := f.cfg.Now()
	var stopped []string
	for _, a := range f.List() {
		if f.cfg.Retain != nil && f.cfg.Retain(a) {
			continue
		}
		// 🔑 The condition runs under the agent's lock, in the same critical
		// section as the status change. A turn that starts between a check
		// and a stop would otherwise lose its task.
		idleLongEnough := func() bool { return a.reapableLocked(now, after) }
		if f.stopIf(a, "stopped: idle", idleLongEnough) {
			stopped = append(stopped, a.ID)
		}
	}
	return stopped
}
