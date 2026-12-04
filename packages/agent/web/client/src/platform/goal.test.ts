import { describe, expect, it } from 'vitest'

import type { GoalView } from './ctrlproto/types'
import {
  fmtGoalDur,
  goalCriteria,
  goalFields,
  goalOutcomeLabel,
  goalSpend,
  goalTierLine,
  goalViewIsStale,
  parseGoalCommand,
  parseGoalStart,
} from './goal'

// The /goal grammar is the TUI's (packages/agent/modes/goal_slash.go). These
// cases are the TUI's own, so the two parsers cannot drift apart quietly.

describe('goalFields', () => {
  it('quotes like a shell', () => {
    expect(goalFields(`fix it --check "go test ./..." --x 'a b' c\\ d`)).toEqual([
      { s: 'fix', literal: false },
      { s: 'it', literal: false },
      { s: '--check', literal: false },
      { s: 'go test ./...', literal: true },
      { s: '--x', literal: false },
      { s: 'a b', literal: true },
      { s: 'c d', literal: false },
    ])
  })

  it('leaves a word a flag when the quote comes after its first character', () => {
    expect(goalFields(`--check="go test ./..." \\--x`)).toEqual([
      { s: '--check=go test ./...', literal: false },
      { s: '--x', literal: true },
    ])
  })

  it('keeps a backslash inside double quotes unless it escapes " \\ $ or `', () => {
    expect(goalFields(`--check "grep -E 'a\\.b' \\"x\\" \\\\ \\$HOME" 'c\\d' e\\f`)).toEqual([
      { s: '--check', literal: false },
      { s: `grep -E 'a\\.b' "x" \\ $HOME`, literal: true },
      { s: 'c\\d', literal: true },
      { s: 'ef', literal: false },
    ])
  })

  it('refuses a quote with no end', () => {
    expect(() => goalFields(`fix "it`)).toThrow(/no end/)
  })
})

describe('parseGoalStart', () => {
  it('reads the flags in any order after the objective', () => {
    const p = parseGoalStart(
      goalFields(
        `--max-time 4h make the provider tests pass --check "go test ./packages/provider/..." --max-cost $10 --check-timeout=20m`,
      ),
    )
    expect(p).toEqual({
      objective: 'make the provider tests pass',
      check: 'go test ./packages/provider/...',
      check_timeout: '20m',
      max_time: '4h',
      max_cost_usd: 10,
    })
  })

  it.each([`fix --nope 1`, `fix --check`, `--check x`, `fix --max-cost lots`, `fix --max-cost -1`, `fix --max-cost 0x10`, `fix --check ""`])(
    'refuses %s',
    (bad) => {
      expect(() => parseGoalStart(goalFields(bad))).toThrow()
    },
  )

  it('keeps a quoted flag-like word in the objective', () => {
    const p = parseGoalStart(goalFields(`make "--verbose" work --max-time 1h`))
    expect(p.objective).toBe('make --verbose work')
    expect(p.max_time).toBe('1h')
  })

  it('keeps a quoted value after =', () => {
    const p = parseGoalStart(goalFields(`fix it --check="go test ./..." --max-time='2h'`))
    expect(p).toMatchObject({ objective: 'fix it', check: 'go test ./...', max_time: '2h' })
  })
})

describe('parseGoalCommand', () => {
  it('reads a lone subcommand', () => {
    expect(parseGoalCommand('status')).toEqual({ kind: 'status' })
    expect(parseGoalCommand(' STOP ')).toEqual({ kind: 'stop' })
    expect(parseGoalCommand('resume')).toEqual({ kind: 'resume' })
  })

  it('reads a quoted subcommand word, or one with more words, as an objective', () => {
    expect(parseGoalCommand('"status"')).toEqual({ kind: 'start', params: { objective: 'status' } })
    expect(parseGoalCommand('stop the crash')).toEqual({ kind: 'start', params: { objective: 'stop the crash' } })
  })

  it('reads a lone unquoted ticket ID or prefix as a ticket goal', () => {
    expect(parseGoalCommand('TKT-01M8S9KXF --check "just ci"')).toEqual({
      kind: 'start',
      params: { objective: '', ticket: 'TKT-01M8S9KXF', check: 'just ci' },
    })
    expect(parseGoalCommand('--max-time 2h IDEA-01M8AB --max-cost 3')).toEqual({
      kind: 'start',
      params: { objective: '', ticket: 'IDEA-01M8AB', max_time: '2h', max_cost_usd: 3 },
    })
    expect(parseGoalCommand('ISO-8601')).toEqual({ kind: 'start', params: { objective: 'ISO-8601' } })
    expect(parseGoalCommand('RFC-003339')).toEqual({ kind: 'start', params: { objective: 'RFC-003339' } })
    expect(parseGoalCommand('"TKT-01M8S9KXF"')).toEqual({ kind: 'start', params: { objective: 'TKT-01M8S9KXF' } })
    expect(parseGoalCommand('finish TKT-01M8S9KXF')).toEqual({ kind: 'start', params: { objective: 'finish TKT-01M8S9KXF' } })
    expect(parseGoalCommand('WIP-TEST')).toEqual({ kind: 'start', params: { objective: 'WIP-TEST' } })
  })

  it('refuses an empty line with the usage', () => {
    expect(() => parseGoalCommand('  ')).toThrow(/usage/)
  })
})

function view(over: Partial<GoalView> = {}): GoalView {
  return {
    objective: 'x',
    kind: 'plain',
    check_kind: 'self',
    tier: 'self-checked',
    state: 'running',
    rev: 1,
    attempts: 0,
    rung: 0,
    started: '2026-12-02T10:00:00Z',
    deadline: '2026-12-02T18:00:00Z',
    cost_at_start: 1,
    spent_usd: 0,
    ...over,
  }
}

describe('goalViewIsStale', () => {
  it('keeps the newer goal, the higher revision, and an end', () => {
    const cur = view({ rev: 4, state: 'paused' })
    expect(goalViewIsStale(null, cur)).toBe(false)
    expect(goalViewIsStale(cur, view({ rev: 3 }))).toBe(true)
    expect(goalViewIsStale(cur, view({ rev: 5 }))).toBe(false)
    expect(goalViewIsStale(cur, view({ started: '2026-12-02T09:00:00Z', rev: 9 }))).toBe(true)
    expect(goalViewIsStale(cur, view({ started: '2026-12-02T11:00:00Z', rev: 1 }))).toBe(false)
    const ended = view({ rev: 6, state: 'ended', outcome: 'stopped' })
    expect(goalViewIsStale(ended, view({ rev: 7, state: 'running' }))).toBe(true)
  })

  it('compares start times as instants, not as text', () => {
    const cur = view({ started: '2026-12-02T10:00:00.5Z', rev: 2 })
    // The same instant, written with an offset: one goal, an older revision.
    expect(goalViewIsStale(cur, view({ started: '2026-12-02T11:00:00.5+01:00', rev: 1 }))).toBe(true)
  })
})

describe('labels', () => {
  it('never calls a self-checked goal verified', () => {
    expect(goalOutcomeLabel(view({ state: 'ended', outcome: 'self-checked' }))).toBe('met and self-checked')
    expect(goalOutcomeLabel(view({ state: 'ended', outcome: 'verified' }))).toBe('met and verified')
    expect(goalOutcomeLabel(view({ state: 'ended', outcome: 'stuck' }))).toBe('stuck on rung 3')
  })

  it('names a ticket goal’s criteria as its self-check, never as verified', () => {
    const tk = view({ kind: 'ticket', ticket: 'TKT-01M8', criteria_checked: 1, criteria_total: 3 })
    expect(goalCriteria(tk)).toBe('1 of 3 criteria checked')
    expect(goalTierLine(tk)).toContain('self-checked when every criterion is checked')
    expect(goalTierLine(tk)).not.toContain('verified')
    expect(goalTierLine({ ...tk, check_kind: 'command', check: 'just ci' })).toBe(
      'ends as verified when every criterion is checked and the check passes',
    )
    expect(goalCriteria(view())).toBe('')
  })

  it('writes a span the way a person does', () => {
    expect(fmtGoalDur(40_000)).toBe('40s')
    expect(fmtGoalDur(14 * 60_000)).toBe('14m')
    expect(fmtGoalDur((2 * 60 + 14) * 60_000)).toBe('2h14m')
    expect(fmtGoalDur(-5)).toBe('0s')
  })

  it('follows the session cost while open, and freezes it at the end', () => {
    expect(goalSpend(view({ spent_usd: 0.5 }), 3)).toBe(2)
    expect(goalSpend(view({ spent_usd: 0.5 }), 1.2)).toBe(0.5)
    expect(goalSpend(view({ state: 'ended', spent_usd: 0.5 }), 9)).toBe(0.5)
  })
})
