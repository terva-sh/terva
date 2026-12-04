import { useEffect, useState } from 'preact/hooks'

import { t } from '../../i18n'
import type { GoalView } from '../../platform/ctrlproto/types'
import {
  fmtUSD,
  goalAttempts,
  goalCriteria,
  goalMet,
  goalOutcomeLabel,
  goalSpend,
  goalTierLine,
  goalTimeLeft,
  goalTook,
  lastLines,
} from '../../platform/goal'

// GoalPanel shows the session's goal above the composer: the browser's half of
// the TUI's goal chip, /goal status, and end report (docs/goals.md). It reads
// the daemon's GoalView, from goal.get on a snapshot and from the goal event,
// and decides nothing itself.
//
// An open goal shows the objective, the attempt and rung, the time left, the
// spend, the check and the tier it ends on, and the tail of the last check
// output, with a stop button and, while paused, a resume button. An ended goal
// shows its report until the person dismisses it. A self-checked goal never
// reads as verified.
export function GoalPanel({
  goal,
  sessionCost,
  showEnded,
  listed,
  onStop,
  onResume,
  onDismiss,
}: {
  goal: GoalView | null
  sessionCost: number
  showEnded: boolean
  // listed says the ended view came from the goal event, which carries the
  // changed files. A verb's result does not, and an empty list and no list
  // look the same on the wire.
  listed: boolean
  onStop: () => void
  onResume: () => void
  onDismiss: () => void
}) {
  const open = !!goal && goal.state !== 'ended'
  // The time left moves with the clock, not with events.
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!open) return
    setNow(Date.now())
    const id = setInterval(() => setNow(Date.now()), 15_000)
    return () => clearInterval(id)
  }, [open])

  if (!goal) return null
  if (!open) return showEnded ? <GoalReport goal={goal} listed={listed} onDismiss={onDismiss} /> : null

  const spent = goalSpend(goal, sessionCost)
  const output = lastLines(goal.last_output, 12)
  return (
    <section class="goal-panel" aria-label={t('goal')}>
      <div class="goal-head">
        <span class={`goal-state goal-${goal.state}`}>{goal.state === 'paused' ? t('goal paused') : t('goal running')}</span>
        <span class="goal-meta">
          {t('attempt %d', goal.attempts + 1)} · {t('rung %d', Math.max(goal.rung, 1))} · {goalTimeLeft(goal, now)} ·{' '}
          {goal.max_cost_usd ? t('%s of %s', fmtUSD(spent), fmtUSD(goal.max_cost_usd)) : fmtUSD(spent)}
        </span>
        <span class="goal-actions">
          {goal.state === 'paused' && (
            <button type="button" class="goal-btn" onClick={onResume}>
              {t('resume')}
            </button>
          )}
          <button type="button" class="goal-btn" onClick={onStop}>
            {t('stop')}
          </button>
        </span>
      </div>
      <div class="goal-objective">{goal.objective}</div>
      {goal.kind === 'ticket' && (
        <div class="goal-ticket">
          <code>{goal.ticket}</code> · {goalCriteria(goal)}
        </div>
      )}
      <div class="goal-check">
        {goal.check_kind === 'command' ? (
          <>
            {t('check:')} <code>{goal.check}</code> · {goalTierLine(goal)}
          </>
        ) : (
          goalTierLine(goal)
        )}
      </div>
      {goal.reason && <div class="goal-reason">{t('reason: %s', goal.reason)}</div>}
      {output && (
        <details class="goal-output">
          <summary>{t('last check output')}</summary>
          <pre>{output}</pre>
        </details>
      )}
    </section>
  )
}

function GoalReport({ goal, listed, onDismiss }: { goal: GoalView; listed: boolean; onDismiss: () => void }) {
  const met = goalMet(goal)
  return (
    <section class={`goal-panel goal-report ${met ? 'goal-met' : 'goal-unmet'}`} aria-label={t('goal')}>
      <div class="goal-head">
        <span class="goal-state">{t('goal %s', goalOutcomeLabel(goal))}</span>
        <span class="goal-meta">
          {goalAttempts(goal)} · {goalTook(goal)} · {fmtUSD(goal.spent_usd)}
        </span>
        <span class="goal-actions">
          <button type="button" class="goal-btn" onClick={onDismiss}>
            {t('dismiss')}
          </button>
        </span>
      </div>
      <div class="goal-objective">{goal.objective}</div>
      {goal.kind === 'ticket' && (
        <div class="goal-ticket">
          <code>{goal.ticket}</code> · {goalCriteria(goal)}
        </div>
      )}
      {goal.reason && <div class="goal-reason">{t('reason: %s', goal.reason)}</div>}
      {!listed ? null : goal.changed_unknown ? (
        <div class="goal-changed">{t('terva could not track the changed files in this tree')}</div>
      ) : goal.changed && goal.changed.length > 0 ? (
        <details class="goal-changed" open={goal.changed.length <= 8}>
          <summary>{t('changed files, tests first')}</summary>
          <ul>
            {goal.changed.map((p) => (
              <li key={p}>
                <code>{p}</code>
              </li>
            ))}
          </ul>
        </details>
      ) : (
        <div class="goal-changed">{t('no files changed')}</div>
      )}
    </section>
  )
}
