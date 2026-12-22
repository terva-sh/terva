// @vitest-environment happy-dom
//
// Suggest's model can be pinned past the sheet: for this card, or for every
// chat (TKT-01MABSBZRGWG3HP3P05KF0FMGJ). The sheet shows what drafts use.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/preact'
import { fakeClient } from '../../platform/ctrlproto/testing'
import type { DefaultForResult, Verb } from '../../platform/ctrlproto/types'
import { SuggestReply } from './SuggestReply'

afterEach(cleanup)

function open(pin: Partial<DefaultForResult>, card?: string) {
  let current = pin
  const client = fakeClient({
    respond: (method: Verb, params) => {
      if (method === 'cards.list') return { cards: [] }
      if (method === 'models.list') return { models: [{ id: 'gpt-5.2', provider: 'openai', auth: 'apikey' }] }
      if (method === 'models.default_for') return { provider: 'p', model: 'session-m', source: 'workspace', ...current }
      if (method === 'cardmodel.set_suggest_model' || method === 'models.set_suggest_default') {
        const p = params as { provider: string; model: string }
        current = p.model ? { suggest_provider: p.provider, suggest_model: p.model, suggest_source: method === 'cardmodel.set_suggest_model' ? 'card' : 'stage' } : {}
      }
      return {}
    },
  })
  render(<SuggestReply client={client} sessionId="s1" card={card} defaultProvider="p" defaultModel="session-m" onClose={vi.fn()} onUse={vi.fn()} />)
  return client
}

const pick = async () => {
  fireEvent.click(screen.getByTitle('Pick a model for this run'))
  await waitFor(() => expect(screen.getByText('gpt-5.2')).toBeTruthy())
  fireEvent.click(screen.getByText('gpt-5.2'))
}

describe('SuggestReply model pin', () => {
  it('asks what the card pins, and names the pin as the default', async () => {
    const client = open({ suggest_provider: 'openai', suggest_model: 'gpt-5.2', suggest_source: 'card' }, 'elira')
    await waitFor(() => expect(screen.getByText('Pinned for this card')).toBeTruthy())
    expect(client.last('models.default_for')?.params).toEqual({ card: 'elira' })
  })

  it('pins a picked model for this card, then shows it as the default', async () => {
    const client = open({}, 'elira')
    await pick()
    fireEvent.click(screen.getByText('📌 Pin for this card'))
    await waitFor(() => expect(screen.getByText('Pinned for this card')).toBeTruthy())
    expect(client.last('cardmodel.set_suggest_model')?.params).toEqual({ card: 'elira', provider: 'openai', model: 'gpt-5.2' })
  })

  it('pins for every chat, and offers no card pin without a card', async () => {
    const client = open({})
    await pick()
    expect(screen.queryByText('📌 Pin for this card')).toBeNull()
    fireEvent.click(screen.getByText('📌 Pin for every chat'))
    await waitFor(() => expect(screen.getByText('Pinned for Suggest')).toBeTruthy())
    expect(client.last('models.set_suggest_default')?.params).toEqual({ provider: 'openai', model: 'gpt-5.2' })
  })

  it('unpins at the level the pin came from', async () => {
    const client = open({ suggest_provider: 'openai', suggest_model: 'gpt-5.2', suggest_source: 'stage' }, 'elira')
    await waitFor(() => expect(screen.getByText('Unpin for every chat')).toBeTruthy())
    fireEvent.click(screen.getByText('Unpin for every chat'))
    await waitFor(() => expect(screen.getByText('Session model')).toBeTruthy())
    expect(client.last('models.set_suggest_default')?.params).toEqual({ provider: '', model: '' })
    expect(client.sent('cardmodel.set_suggest_model').length).toBe(0)
  })
})
