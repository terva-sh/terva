import { t, tn } from '../i18n'
import type { GoalStartParams, GoalView } from './ctrlproto/types'

// A session's goal as the panel reads it: the /goal line, the rule that keeps
// a late view from moving the panel backwards, and the labels. Each piece
// mirrors packages/agent/modes/goal_slash.go, so a person reads and types the
// same goal in the browser as in the TUI. docs/goals.md is the user guide.

export function goalUsage(): string {
  return t(
    'usage: /goal <objective | ticket ID> [--check CMD | --check @preset] [--check-timeout D] [--max-time D] [--max-cost N] | status | stop | resume',
  )
}

// GoalWord is one word of a /goal line. `literal` says that its first
// character was quoted or escaped, so the word is never a flag or a
// subcommand. A quote later in the word does not count: --check="go test" is
// still the --check flag.
export interface GoalWord {
  s: string
  literal: boolean
}

// goalFields splits a /goal line into words the way a shell does for quotes:
// "a b" and 'a b' are one word. Outside quotes a backslash keeps the next
// character. Inside double quotes it does so only before ", \, $ and `, and
// stays otherwise, so --check "grep 'a\.b'" reaches the check as typed. Inside
// single quotes it is an ordinary character. A quote with no end throws.
export function goalFields(line: string): GoalWord[] {
  const out: GoalWord[] = []
  let cur = ''
  let inWord = false
  let literal = false
  let quote = ''
  let escaped = false
  for (const r of line) {
    if (escaped) {
      if (quote === '"' && !'"\\$`'.includes(r)) cur += '\\'
      cur += r
      escaped = false
    } else if (r === '\\' && quote !== "'") {
      if (!inWord) literal = true
      escaped = true
      inWord = true
    } else if (quote) {
      if (r === quote) quote = ''
      else cur += r
    } else if (r === '"' || r === "'") {
      if (!inWord) literal = true
      quote = r
      inWord = true
    } else if (r === ' ' || r === '\t' || r === '\n') {
      if (inWord) {
        out.push({ s: cur, literal })
        cur = ''
        inWord = false
        literal = false
      }
    } else {
      cur += r
      inWord = true
    }
  }
  if (quote) throw new Error(t('a quote in the /goal line has no end'))
  if (escaped) cur += '\\'
  if (inWord) out.push({ s: cur, literal })
  return out
}

const goalFlags = ['--check', '--check-timeout', '--max-time', '--max-cost']

// goalTicketRef matches a ticket ID or a prefix of one, as git-ticket writes
// it: a series of two to eight characters, a hyphen, and at least six
// characters of a ULID, which begins with a digit. isGoalTicketRef also wants
// a letter in the ULID part, so ISO-8601 or RFC-003339 stays an objective. A
// lone unquoted word of this shape starts a ticket goal. A quoted one stays an
// objective.
const goalTicketRef = /^[A-Za-z][A-Za-z0-9]{1,7}-([0-9][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{5,25})$/

function isGoalTicketRef(w: string): boolean {
  const m = goalTicketRef.exec(w)
  return !!m && /[A-HJKMNP-TV-Z]/i.test(m[1])
}

// parseGoalStart turns the words after /goal into goal.start params. The
// flags can come in any order after the objective, as --flag value or
// --flag=value. A quoted word is always part of the objective. It throws with
// the reason a person reads.
export function parseGoalStart(words: GoalWord[]): GoalStartParams {
  const p: GoalStartParams = { objective: '' }
  const objective: string[] = []
  let literal = false
  for (let n = 0; n < words.length; n++) {
    const w = words[n].s
    if (words[n].literal || !w.startsWith('--') || w === '--') {
      objective.push(w)
      literal ||= words[n].literal
      continue
    }
    const eq = w.indexOf('=')
    const name = eq < 0 ? w : w.slice(0, eq)
    let val = eq < 0 ? '' : w.slice(eq + 1)
    if (!goalFlags.includes(name)) throw new Error(t('unknown flag %s; %s', name, goalUsage()))
    if (eq < 0) {
      if (n + 1 >= words.length) throw new Error(t('%s needs a value', name))
      n++
      val = words[n].s
    }
    switch (name) {
      case '--check':
        if (!val.trim()) throw new Error(t('--check needs a command or @preset; leave it out for a self-checked goal'))
        p.check = val
        break
      case '--check-timeout':
        p.check_timeout = val
        break
      case '--max-time':
        p.max_time = val
        break
      case '--max-cost': {
        const raw = val.startsWith('$') ? val.slice(1) : val
        // Go's ParseFloat refuses what Number accepts: an empty string, hex,
        // and trailing junk. The pattern keeps the two parsers in step.
        const f = /^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$/.test(raw.trim()) ? Number(raw) : NaN
        if (!Number.isFinite(f) || f < 0) throw new Error(t('--max-cost needs an amount in US dollars, such as 10, not "%s"', val))
        p.max_cost_usd = f
        break
      }
    }
  }
  if (objective.length === 1 && !literal && isGoalTicketRef(objective[0])) {
    p.ticket = objective[0]
    return p
  }
  p.objective = objective.join(' ')
  if (!p.objective) throw new Error(t('a goal needs an objective; %s', goalUsage()))
  return p
}

// GoalCommand is what a /goal line asks for.
export type GoalCommand =
  | { kind: 'status' }
  | { kind: 'stop' }
  | { kind: 'resume' }
  | { kind: 'start'; params: GoalStartParams }

// parseGoalCommand reads the text after /goal. A lone unquoted status, stop or
// resume is a subcommand. Anything else starts a goal. It throws with the
// reason a person reads.
export function parseGoalCommand(arg: string): GoalCommand {
  const words = goalFields(arg.trim())
  if (words.length === 0) throw new Error(goalUsage())
  if (words.length === 1 && !words[0].literal) {
    const sub = words[0].s.toLowerCase()
    if (sub === 'status' || sub === 'stop' || sub === 'resume') return { kind: sub }
  }
  return { kind: 'start', params: parseGoalStart(words) }
}

const instant = (s: string | undefined): number => (s ? Date.parse(s) : NaN)

// goalViewIsStale reports whether v would move the panel back from cur: v is
// of an older goal, an earlier revision of the same goal, or an open view of a
// goal cur holds as ended. A verb's result and the goal event travel on
// different paths, so either can land late.
export function goalViewIsStale(cur: GoalView | null, v: GoalView): boolean {
  if (!cur) return false
  const vs = instant(v.started)
  const cs = instant(cur.started)
  if (vs < cs) return true
  if (vs !== cs) return false
  return v.rev < cur.rev || (cur.state === 'ended' && v.state !== 'ended')
}

// goalSpend is what the goal has spent: the larger of the spend its last view
// carried and what the session's cost now says, so the panel moves with each
// response between goal events. An ended goal's spend is frozen at its end.
export function goalSpend(g: GoalView, sessionCost: number): number {
  if (g.state === 'ended') return g.spent_usd
  return Math.max(g.spent_usd, sessionCost - g.cost_at_start)
}

// goalOutcomeLabel names an ended goal's outcome. A self-checked goal never
// reads as verified.
export function goalOutcomeLabel(g: GoalView): string {
  switch (g.outcome) {
    case 'verified':
      return t('met and verified')
    case 'self-checked':
      return t('met and self-checked')
    case 'blocked':
      return t('blocked')
    case 'out-of-time':
      return t('out of time')
    case 'out-of-budget':
      return t('out of budget')
    case 'stopped':
      return t('stopped')
    case 'stuck':
      return t('stuck on rung 3')
  }
  return g.outcome ?? ''
}

// goalCriteria is a ticket goal's criteria count, such as "1 of 3 criteria
// checked", or empty for a plain goal.
export function goalCriteria(g: GoalView): string {
  if (g.kind !== 'ticket') return ''
  return t('%d of %d criteria checked', g.criteria_checked ?? 0, g.criteria_total ?? 0)
}

// goalTierLine says what a met goal ends as. A self-checked goal never reads
// as verified, and a ticket goal names its criteria as the self-check.
export function goalTierLine(g: GoalView): string {
  const ticket = g.kind === 'ticket'
  if (g.check_kind === 'command') {
    return ticket ? t('ends as verified when every criterion is checked and the check passes') : t('ends as verified when the check passes')
  }
  return ticket
    ? t('no check · ends as self-checked when every criterion is checked; the model checks a criterion when it closes its task')
    : t('no check · ends as self-checked on the model’s own claim')
}

// goalMet reports whether an ended goal met its objective.
export function goalMet(g: GoalView): boolean {
  return g.outcome === 'verified' || g.outcome === 'self-checked'
}

// fmtGoalDur prints a span the way a person writes one: 2h14m, 14m, 40s.
export function fmtGoalDur(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000))
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m`
  const h = Math.floor(s / 3600)
  const m = Math.floor((s - h * 3600) / 60)
  return `${h}h${String(m).padStart(2, '0')}m`
}

export function fmtUSD(v: number): string {
  return `$${v.toFixed(2)}`
}

// goalAttempts is the end report's attempt count.
export function goalAttempts(g: GoalView): string {
  return tn(g.attempts, '%d attempt', '%d attempts')
}

// goalTimeLeft is the open goal's time line: the time left, or paused.
export function goalTimeLeft(g: GoalView, now: number): string {
  if (g.state === 'paused') return t('paused')
  return t('%s left', fmtGoalDur(instant(g.deadline) - now))
}

// goalTook is how long an ended goal ran.
export function goalTook(g: GoalView): string {
  const took = instant(g.ended) - instant(g.started)
  return fmtGoalDur(Number.isFinite(took) ? took : 0)
}

// lastLines is the tail of a check output: the last n lines.
export function lastLines(out: string | undefined, n: number): string {
  const all = (out ?? '').trim().split('\n')
  return all.slice(Math.max(0, all.length - n)).join('\n')
}
