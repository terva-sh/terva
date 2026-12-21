// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/preact'
import type { ModelInfo } from '../../platform/ctrlproto/types'
import { ModelPicker } from './ModelPicker'
import { refreshSummary } from './refresh'

// The web half of models.refresh: a proxy's model set changed while the
// daemon runs, and the picker re-lists one provider, or all of them.

const models: ModelInfo[] = [{ id: 'claude-x', provider: 'cpa' }]

const picker = (over: Partial<Parameters<typeof ModelPicker>[0]> = {}) => (
  <ModelPicker
    groups={[['cpa', models]]}
    favorites={[]}
    current=""
    onSwitch={() => {}}
    onToggleFavorite={() => {}}
    onToggleHidden={() => {}}
    onSetDefault={() => {}}
    onEdit={() => {}}
    onClose={() => {}}
    {...over}
  />
)

afterEach(cleanup)

describe('ModelPicker refresh', () => {
  it('refreshes the provider whose header was clicked, without switching model', () => {
    const onRefresh = vi.fn()
    const onSwitch = vi.fn()
    render(picker({ onRefresh, onSwitch }))
    fireEvent.click(screen.getByLabelText('Refresh cpa models'))
    expect(onRefresh).toHaveBeenCalledWith('cpa')
    expect(onSwitch).not.toHaveBeenCalled()
  })

  it('refreshes every provider from the footer, with no hidden models', () => {
    const onRefresh = vi.fn()
    render(picker({ onRefresh }))
    fireEvent.click(screen.getByText('⟳ Refresh model lists'))
    expect(onRefresh).toHaveBeenCalledWith('')
  })

  it('disables every refresh control while one runs', () => {
    render(picker({ onRefresh: () => {}, refreshing: 'cpa' }))
    expect((screen.getByLabelText('Refresh cpa models') as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByText('Refreshing…') as HTMLButtonElement).disabled).toBe(true)
  })

  it('offers no refresh control when the host cannot refresh', () => {
    render(picker())
    expect(screen.queryByText(/Refresh model lists/)).toBeNull()
    expect(screen.queryByLabelText('Refresh cpa models')).toBeNull()
  })
})

describe('refreshSummary', () => {
  it('names one provider and what changed', () => {
    expect(refreshSummary({ providers: [{ provider: 'cpa', models: 12, added: ['a', 'b'], removed: ['c'] }] })).toEqual({
      text: 'cpa: 12 models (+2 −1)',
      failed: false,
    })
  })

  it('says when the new lists were not saved for the next launch', () => {
    expect(refreshSummary({ providers: [{ provider: 'cpa', models: 2 }], cache_error: 'disk full' })).toEqual({
      text: 'cpa: 2 models (no change) · not saved for the next launch: disk full',
      failed: true,
    })
  })

  it('marks the line failed when any provider failed', () => {
    const { text, failed } = refreshSummary({
      providers: [
        { provider: 'a', models: 3, added: ['n'] },
        { provider: 'b', models: 0, error: 'down' },
      ],
    })
    expect(failed).toBe(true)
    expect(text).toBe('Refreshed 1 provider: 3 models (+1 −0) · failed: b')
  })
})
