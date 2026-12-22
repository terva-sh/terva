// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render } from '@testing-library/preact'

import { SettingsBody, settingSections } from './app'
import type { SettingItem, SettingsView } from './platform/ctrlproto/types'

// The settings pane renders one section per wire group.
//
// The compatibility rule cuts both ways and is the reason most of these exist.
// Items stay one flat array ordered group by group, so a client that ignores
// groups renders what it always did; and a client that knows groups must not
// lose an item whose group it cannot place. A dropped row is invisible, which
// is exactly the failure a settings pane cannot afford.

const item = (key: string, group?: string): SettingItem => ({
  key,
  label: `Label ${key}`,
  type: 'bool',
  value: 'false',
  description: `What ${key} does.`,
  ...(group ? { group } : {}),
})

const view = (over: Partial<SettingsView> = {}): SettingsView => ({
  groups: [
    { id: 'security', label: 'Security & trust', description: 'who may run what' },
    { id: 'context', label: 'Context & prompt' },
  ],
  items: [item('approval', 'security'), item('trust', 'security'), item('lazy_tools', 'context')],
  ...over,
})

afterEach(cleanup)

describe('settingSections', () => {
  it('follows the order the daemon declared, not the order items happen to arrive in', () => {
    const secs = settingSections(view())
    expect(secs.map((s) => s.id)).toEqual(['security', 'context'])
    expect(secs[0].items.map((i) => i.key)).toEqual(['approval', 'trust'])
    expect(secs[0].description).toBe('who may run what')
  })

  // The failure this bucket exists for: someone adds a setting and forgets to
  // assign it a group. It must show up somewhere a person can see.
  it('collects an undeclared or absent group into a trailing labelled bucket', () => {
    const secs = settingSections(
      view({ items: [item('approval', 'security'), item('orphan', 'nonexistent'), item('nameless')] }),
    )
    expect(secs.map((s) => s.id)).toEqual(['security', ''])
    const bucket = secs[secs.length - 1]
    expect(bucket.label).toBeTruthy()
    expect(bucket.items.map((i) => i.key)).toEqual(['orphan', 'nameless'])
  })

  // A daemon that predates groups sends none. One header reading "other" over
  // the whole pane would be worse than no header at all.
  it('renders a groupless view as one bare section', () => {
    const secs = settingSections({ items: [item('approval'), item('trust')] })
    expect(secs).toHaveLength(1)
    expect(secs[0].label).toBeUndefined()
    expect(secs[0].items).toHaveLength(2)
  })

  // Conditional items mean a declared group can be empty this session.
  it('drops a declared group that has no items', () => {
    const secs = settingSections(view({ items: [item('lazy_tools', 'context')] }))
    expect(secs.map((s) => s.id)).toEqual(['context'])
  })

  it('keeps every item exactly once', () => {
    const v = view({ items: [item('approval', 'security'), item('orphan', 'nope'), item('lazy_tools', 'context')] })
    const seen = settingSections(v).flatMap((s) => s.items.map((i) => i.key))
    expect(seen.sort()).toEqual(['approval', 'lazy_tools', 'orphan'])
  })
})

describe('SettingsBody', () => {
  it('gives each group a heading and puts its rows under it', () => {
    const { container } = render(<SettingsBody v={view()} onAction={vi.fn()} />)

    const heads = [...container.querySelectorAll('.set-group-label')].map((e) => e.textContent)
    expect(heads).toEqual(['Security & trust', 'Context & prompt'])

    const groups = container.querySelectorAll('.set-group')
    expect(groups).toHaveLength(2)
    expect(groups[0].querySelectorAll('.set-row')).toHaveLength(2)
    expect(groups[1].querySelectorAll('.set-row')).toHaveLength(1)
  })

  // The TUI elides an unfocused description because it pays for it in terminal
  // rows. A scrolling pane does not, so the web keeps them all.
  it('keeps the full description on every row', () => {
    const { container } = render(<SettingsBody v={view()} onAction={vi.fn()} />)
    const descs = [...container.querySelectorAll('.set-desc')].map((e) => e.textContent)
    expect(descs).toEqual(['What approval does.', 'What trust does.', 'What lazy_tools does.'])
  })

  it('draws no heading when the view carries no groups', () => {
    const { container } = render(<SettingsBody v={{ items: [item('approval')] }} onAction={vi.fn()} />)
    expect(container.querySelectorAll('.set-group-head')).toHaveLength(0)
    expect(container.querySelectorAll('.set-row')).toHaveLength(1)
  })

  // The daemon sends the advisor item only while the session holds the advisor
  // tool. The pane has no code for it: it shows the item as it shows any other,
  // and that is the web client's whole notice that a call sends the
  // conversation to another model. One option, so the pane offers no change.
  it('shows the advisor model while the daemon sends its item, and nothing otherwise', () => {
    const advisor: SettingItem = {
      key: 'advisor',
      label: 'Advisor model',
      type: 'enum',
      value: 'anthropic claude-opus-5-5',
      options: [{ value: 'anthropic claude-opus-5-5', label: 'anthropic claude-opus-5-5' }],
      description: 'The stronger model that this session can ask for advice.',
      note: 'read-only here',
      group: 'security',
    }
    const on = render(<SettingsBody v={view({ items: [item('approval', 'security'), advisor] })} onAction={vi.fn()} />)
    const row = [...on.container.querySelectorAll('.set-row')].find((r) => r.textContent?.includes('Advisor model'))
    expect(row).toBeTruthy()
    const options = [...row!.querySelectorAll('option')].map((o) => o.textContent)
    expect(options).toEqual(['anthropic claude-opus-5-5'])
    expect(row!.querySelector('.set-note')?.textContent).toBe('read-only here')
    cleanup()

    const off = render(<SettingsBody v={view()} onAction={vi.fn()} />)
    expect(off.container.textContent).not.toContain('Advisor')
  })

  // The daemon sends the tier_providers item only while a rung of the host's
  // ladder names another provider. The pane shows it as any other item, and
  // that is the web client's notice that a rung sends work to a second vendor.
  it('shows the other provider of a tier rung while the daemon sends its item, and nothing otherwise', () => {
    const provs: SettingItem = {
      key: 'tier_providers',
      label: 'Swarm tiers on another provider',
      type: 'enum',
      value: 'deepseek',
      options: [{ value: 'deepseek', label: 'deepseek' }],
      description: 'A rung of swarm_tiers names another provider.',
      note: 'read-only here',
      group: 'security',
    }
    const on = render(<SettingsBody v={view({ items: [item('approval', 'security'), provs] })} onAction={vi.fn()} />)
    const row = [...on.container.querySelectorAll('.set-row')].find((r) => r.textContent?.includes('Swarm tiers on another provider'))
    expect(row).toBeTruthy()
    expect([...row!.querySelectorAll('option')].map((o) => o.textContent)).toEqual(['deepseek'])
    cleanup()

    const off = render(<SettingsBody v={view()} onAction={vi.fn()} />)
    expect(off.container.textContent).not.toContain('another provider')
  })

  // The daemon sends the swarm_posture item only while the session's prompt
  // holds the orchestrator text. The pane shows it as any other item, and that
  // is the web client's notice that the model was told to delegate.
  it('shows the orchestrator posture while the daemon sends its item, and nothing otherwise', () => {
    const posture: SettingItem = {
      key: 'swarm_posture',
      label: 'Swarm posture',
      type: 'enum',
      value: 'orchestrator',
      options: [{ value: 'orchestrator', label: 'orchestrator' }],
      description: 'The system prompt of this session tells the model to hand routine work to cheaper sub-agents.',
      note: 'read-only here',
      group: 'agents',
    }
    const on = render(<SettingsBody v={view({ items: [item('approval', 'security'), posture] })} onAction={vi.fn()} />)
    const row = [...on.container.querySelectorAll('.set-row')].find((r) => r.textContent?.includes('Swarm posture'))
    expect(row).toBeTruthy()
    const options = [...row!.querySelectorAll('option')].map((o) => o.textContent)
    expect(options).toEqual(['orchestrator'])
    cleanup()

    const off = render(<SettingsBody v={view()} onAction={vi.fn()} />)
    expect(off.container.textContent).not.toContain('Swarm posture')
  })

  // Grouping changed where a row is drawn, not what clicking it sends.
  it('still fires settings/set for the row that was toggled', () => {
    const onAction = vi.fn()
    const { container } = render(<SettingsBody v={view()} onAction={onAction} />)
    const toggles = container.querySelectorAll<HTMLButtonElement>('.set-toggle')
    toggles[toggles.length - 1].click()
    expect(onAction).toHaveBeenCalledWith('settings', 'set', { key: 'lazy_tools', value: 'true' })
  })
})

// A numeric enum keeps its suggestions and gains a typed field bounded by the
// item's input (TKT-01MABQ3RD46KPH282C2BATQYXP).
describe('SettingsBody — a typed value beside the suggestions', () => {
  const cap: SettingItem = {
    key: 'stage_cap.suggest',
    label: 'Suggest a reply: length',
    type: 'enum',
    value: '0',
    options: [
      { value: '0', label: '1200 (default)' },
      { value: '4800', label: '4800' },
    ],
    input: { min: 64, max: 131072, unit: 'tokens' },
  }
  const mount = (items: SettingItem[]) => {
    const onAction = vi.fn()
    render(<SettingsBody v={{ items }} onAction={onAction} />)
    return onAction
  }
  const box = () => document.querySelector('.set-number-input') as HTMLInputElement
  const type = (v: string) => {
    fireEvent.input(box(), { target: { value: v } })
    fireEvent.blur(box())
  }

  it('keeps the suggestions and bounds the field', () => {
    mount([cap])
    expect(document.querySelectorAll('select.set-input option').length).toBe(2)
    expect(box().title).toContain('64')
    expect(box().title).toContain('131072')
    expect(document.querySelector('.set-unit')?.textContent).toBe('tokens')
  })

  it('sends a typed value inside the bounds', () => {
    const onAction = mount([cap])
    type('65536')
    expect(onAction).toHaveBeenCalledWith('settings', 'set', { key: 'stage_cap.suggest', value: '65536' })
    expect(box().value).toBe('')
  })

  it('refuses a value outside the bounds or not whole, and sends nothing', () => {
    const onAction = mount([cap])
    for (const bad of ['10', '131073', '600.5', '1e', 'abc']) {
      type(bad)
      expect(document.querySelector('.set-problem')?.textContent).toContain('64')
    }
    expect(onAction).not.toHaveBeenCalled()
  })

  it('sends nothing for an empty field or the current value', () => {
    const onAction = mount([{ ...cap, value: '4800' }])
    type('')
    type('4800')
    expect(onAction).not.toHaveBeenCalled()
  })

  it('draws no field for an enum without bounds', () => {
    mount([{ ...cap, input: undefined }])
    expect(box()).toBeNull()
  })
})
