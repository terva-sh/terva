// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render } from '@testing-library/preact'

import { App } from './app'
import { PACE_INTERVAL_MS } from './platform/conversation/pacer'
import type { GoalView } from './platform/ctrlproto/types'
import { fakeClient } from './platform/ctrlproto/testing'

// The goal panel reads the daemon's GoalView through goal.get and the goal
// event, and drives the goal through goal.start, goal.stop and goal.resume
// (docs/goals.md, stage 4 of docs/proposals/goal-driver.md).

function view(over: Partial<GoalView> = {}): GoalView {
  return {
    objective: 'make the tests pass',
    kind: 'plain',
    check_kind: 'command',
    check: 'go test ./...',
    tier: 'verified',
    state: 'running',
    rev: 1,
    attempts: 2,
    rung: 1,
    started: '2026-12-02T10:00:00Z',
    deadline: new Date(Date.now() + 2 * 3600_000 + 14 * 60_000 + 30_000).toISOString(),
    cost_at_start: 0,
    spent_usd: 1.8,
    last_output: 'FAIL: TestX\nexpected 2, got 3',
    ...over,
  }
}

// daemon holds what goal.get answers. A test moves it as the daemon would.
interface Daemon {
  goal: GoalView | null
}

function client(goal: GoalView | null = null, daemon: Daemon = { goal }) {
  daemon.goal = goal
  const current = {
    get value() {
      return daemon.goal
    },
    set value(g: GoalView | null) {
      daemon.goal = g
    },
  }
  const c = fakeClient({
    respond: (method: string, params: unknown) => {
      switch (method) {
        case 'sessions.list':
          return { sessions: [{ id: 's1', title: 'a session' }] }
        case 'goal.get':
          return { goal: current.value }
        case 'goal.start':
          current.value = view({ objective: (params as { objective: string }).objective, attempts: 0 })
          return { goal: current.value }
        case 'goal.stop':
          current.value = view({ state: 'ended', outcome: 'stopped', rev: 9, ended: '2026-12-02T10:30:00Z' })
          return { goal: current.value }
        default:
          return {}
      }
    },
  })
  return c
}

async function settle() {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve()
    })
  }
}

async function boot(c: ReturnType<typeof fakeClient>) {
  sessionStorage.setItem('terva_tab_session', 's1')
  render(<App createClient={() => c} />)
  await act(async () => {
    c.onReady({ features: ['workspace-events'] } as never)
  })
  await settle()
  // The panel reads the goal on a snapshot.
  await emit(c, { type: 'snapshot', snapshot: { messages: [], session: { id: 's1' } } })
}

async function type(text: string) {
  const box = document.querySelector('.composer textarea') as HTMLTextAreaElement
  await act(async () => {
    box.value = text
    box.dispatchEvent(new Event('input', { bubbles: true }))
    await Promise.resolve()
  })
  await act(async () => {
    fireEvent.keyDown(box, { key: 'Enter' })
  })
  await settle()
}

const panel = () => document.querySelector('.goal-panel')

// emit hands an event to the panel. Session events wait for the stream
// pacer's tick, so this waits for more than one.
async function emit(c: ReturnType<typeof fakeClient>, ev: unknown) {
  await act(async () => {
    c.emit('s1', ev as never)
    await new Promise((resolve) => setTimeout(resolve, 4 * PACE_INTERVAL_MS))
  })
  await settle()
}

describe('the goal panel', () => {
  beforeEach(() => {
    const store = new Map<string, string>()
    vi.stubGlobal('localStorage', {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, String(v)),
      removeItem: (k: string) => void store.delete(k),
      clear: () => store.clear(),
      key: (i: number) => [...store.keys()][i] ?? null,
      get length() {
        return store.size
      },
    })
  })

  afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
  })

  it('shows an open goal: objective, attempt, time left, spend, check, tier and output', async () => {
    const c = client(view())
    await boot(c)
    const text = panel()?.textContent ?? ''
    expect(text).toContain('goal running')
    expect(text).toContain('make the tests pass')
    expect(text).toContain('attempt 3')
    expect(text).toContain('2h14m left')
    expect(text).toContain('$1.80')
    expect(text).toContain('go test ./...')
    expect(text).toContain('ends as verified when the check passes')
    expect(panel()?.querySelector('.goal-output pre')?.textContent).toContain('expected 2, got 3')
  })

  it('names a self-checked goal as self-checked', async () => {
    const c = client(view({ check_kind: 'self', check: undefined, tier: 'self-checked' }))
    await boot(c)
    expect(panel()?.textContent).toContain('ends as self-checked')
    expect(panel()?.textContent).not.toContain('verified')
  })

  it('starts a goal from /goal with the TUI grammar', async () => {
    const c = client()
    await boot(c)
    expect(panel()).toBeNull()
    await type('/goal fix the build --check "just ci" --max-time 4h --max-cost $5')
    expect(c.last('goal.start')).toMatchObject({
      sess: 's1',
      params: { objective: 'fix the build', check: 'just ci', max_time: '4h', max_cost_usd: 5 },
    })
    expect(panel()?.textContent).toContain('fix the build')
  })

  it('starts a ticket goal from /goal TKT-…, and shows the ticket and its criteria', async () => {
    const c = client()
    await boot(c)
    await type('/goal TKT-01M8S9KXF --check "just ci"')
    expect(c.last('goal.start')).toMatchObject({ sess: 's1', params: { objective: '', ticket: 'TKT-01M8S9KXF', check: 'just ci' } })
    const tk = view({
      objective: 'Ticket goals',
      kind: 'ticket',
      ticket: 'TKT-01M8S9KXFZ32S6YKAAT9CX9XDA',
      criteria_checked: 2,
      criteria_total: 7,
      check_kind: 'self',
      check: undefined,
      tier: 'self-checked',
      rev: 5,
    })
    await emit(c, { type: 'goal', goal: tk })
    const text = panel()?.textContent ?? ''
    expect(text).toContain('TKT-01M8S9KXFZ32S6YKAAT9CX9XDA')
    expect(text).toContain('2 of 7 criteria checked')
    expect(text).toContain('self-checked when every criterion is checked')
    expect(text).not.toContain('verified')
  })

  it('refuses a /goal line that does not parse, and sends nothing', async () => {
    const c = client()
    await boot(c)
    await type('/goal fix it --check')
    expect(c.sent('goal.start')).toHaveLength(0)
  })

  it('stops and resumes through the buttons', async () => {
    const c = client(view({ state: 'paused', reason: 'a person interrupted the turn' }))
    await boot(c)
    expect(panel()?.textContent).toContain('goal paused')
    const resume = [...(panel()?.querySelectorAll('button') ?? [])].find((b) => b.textContent === 'resume')
    await act(async () => {
      fireEvent.click(resume!)
    })
    expect(c.last('goal.resume')?.sess).toBe('s1')
    const stop = [...(panel()?.querySelectorAll('button') ?? [])].find((b) => b.textContent === 'stop')
    await act(async () => {
      fireEvent.click(stop!)
    })
    await settle()
    expect(c.last('goal.stop')?.sess).toBe('s1')
  })

  it('shows the end report from the goal event, with the changed files, until dismissed', async () => {
    // goal.get answers with the ended goal, as the daemon does once it ends,
    // so the snapshot after the dismissal reads the same goal again.
    const end = view({ state: 'ended', outcome: 'verified', rev: 5, ended: '2026-12-02T10:40:00Z', changed: ['a_test.go', 'a.go'] })
    const daemon: Daemon = { goal: null }
    const c = client(view({ rev: 4 }), daemon)
    await boot(c)
    daemon.goal = end
    await emit(c, { type: 'goal', goal: end })
    const text = panel()?.textContent ?? ''
    expect(text).toContain('goal met and verified')
    expect(text).toContain('40m')
    expect(text).toContain('a_test.go')
    const dismiss = [...(panel()?.querySelectorAll('button') ?? [])].find((b) => b.textContent === 'dismiss')
    await act(async () => {
      fireEvent.click(dismiss!)
    })
    expect(panel()).toBeNull()
    // The next snapshot reads the same ended goal. The report stays closed.
    await emit(c, { type: 'snapshot', snapshot: { messages: [], session: { id: 's1' } } })
    expect(panel()).toBeNull()
  })

  // A stop's result and the end event travel on different paths. When the
  // event lands first, the result that follows carries no file list, and the
  // report keeps the event's.
  it('keeps the changed files when a stop result lands after the end event', async () => {
    const end = view({ state: 'ended', outcome: 'stopped', rev: 9, ended: '2026-12-02T10:30:00Z', changed: ['a_test.go'] })
    let release: (r: unknown) => void = () => {}
    const c = fakeClient({
      respond: (method: string) => {
        switch (method) {
          case 'sessions.list':
            return { sessions: [{ id: 's1', title: 'a session' }] }
          case 'goal.get':
            return { goal: view() }
          case 'goal.stop':
            return new Promise((resolve) => {
              release = resolve
            })
          default:
            return {}
        }
      },
    })
    await boot(c)
    const stop = [...(panel()?.querySelectorAll('button') ?? [])].find((b) => b.textContent === 'stop')
    await act(async () => {
      fireEvent.click(stop!)
    })
    await emit(c, { type: 'goal', goal: end })
    expect(panel()?.textContent).toContain('a_test.go')
    const { changed: _, ...unlisted } = end
    await act(async () => {
      release({ goal: unlisted })
    })
    await settle()
    expect(panel()?.textContent).toContain('a_test.go')
    expect(panel()?.textContent).not.toContain('no files changed')
  })

  it('does not move back to an older revision', async () => {
    const c = client(view({ rev: 4, state: 'paused' }))
    await boot(c)
    await emit(c, { type: 'goal', goal: view({ rev: 3, state: 'running' }) })
    expect(panel()?.textContent).toContain('goal paused')
  })

  it('shows no report for a goal that ended before the tab opened the session', async () => {
    const c = client(view({ state: 'ended', outcome: 'stopped', ended: '2026-12-02T10:30:00Z' }))
    await boot(c)
    expect(panel()).toBeNull()
    await type('/goal status')
    expect(panel()?.textContent).toContain('goal stopped')
  })

  it('labels a goal nudge as a note from terva', async () => {
    const c = client(view())
    await boot(c)
    await emit(c, {
      type: 'user_message',
      message: { role: 'user', source: 'goal:nudge', content: [{ type: 'text', text: '[goal] The goal is not met yet.' }] },
    })
    const note = document.querySelector('.sys-note.sourced')
    expect(note?.querySelector('.sys-tag')?.textContent).toBe('from terva · goal')
    expect(document.querySelector('.msg.user')).toBeNull()
  })
})
