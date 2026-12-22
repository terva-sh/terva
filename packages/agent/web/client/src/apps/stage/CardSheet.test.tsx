// @vitest-environment happy-dom
import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/preact'
import { fakeClient } from '../../platform/ctrlproto/testing'
import type { DefaultForResult, ModelInfo, Verb } from '../../platform/ctrlproto/types'
import { CardSheet } from './CardSheet'

const MODELS: ModelInfo[] = [
  { id: 'gpt-5.5', provider: 'openai', auth: 'apikey' },
  { id: 'glm-5.2', provider: 'zai', auth: 'apikey' },
]

// A client that answers the three fetches CardSheet fires on open, plus the
// picker's models.list. `defaultFor` drives the card's resolved default (or an
// Error to simulate an old daemon without the verb).
// `noCard`, when given, answers a models.default_for that names no card: the
// Stage-wide Suggest pin the card sheet reads separately.
function stub(defaultFor: DefaultForResult | Error, noCard?: DefaultForResult) {
  return fakeClient({
    respond: (method: Verb, params: unknown) => {
      switch (method) {
        case 'cards.get':
          return { id: 'c1', name: 'Kobeni', raw: { data: {} } }
        case 'cards.lint':
          return { findings: [] }
        case 'models.list':
          return { models: MODELS }
        case 'models.default_for':
          if (defaultFor instanceof Error) throw defaultFor
          if (noCard && !(params as { card?: string }).card) return noCard
          return defaultFor
        case 'cardmodel.set':
          return {}
        case 'userpersonas.list':
          return { personas: [{ ref: 'kira', name: 'Kira', default: true }, { ref: 'aki', name: 'Aki' }] }
        default:
          return {}
      }
    },
  })
}

const card = { id: 'c1', name: 'Kobeni', greetings: 1 }

afterEach(cleanup)

const SELECT_TITLE = 'Pick a model for this run'

// The second picker pins the model Suggest drafts with in this card's chats
// (TKT-01MABSBZRGWG3HP3P05KF0FMGJ).
describe('CardSheet Suggest model row', () => {
  it('names the Stage pin it would fall back to while the card pins its own', async () => {
    const stage = { provider: 'openai', model: 'gpt-5.5', source: 'workspace' as const, suggest_provider: 'openai', suggest_model: 'gpt-5.5', suggest_source: 'stage' }
    render(<CardSheet client={stub({ ...stage, suggest_provider: 'zai', suggest_model: 'glm-5.2', suggest_source: 'card' }, stage)} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    fireEvent.click(await waitFor(() => screen.getAllByTitle(SELECT_TITLE)[1]))
    await waitFor(() => expect(screen.getAllByText('Stage-wide Suggest pin').length).toBeGreaterThan(0))
    expect(screen.queryByText('Session model')).toBeNull()
  })

  it('names the Stage pin it inherits, and pins a model for the card', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'workspace', suggest_provider: 'openai', suggest_model: 'gpt-5.5', suggest_source: 'stage' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect(screen.getByText('Stage-wide Suggest pin')).toBeTruthy())
    fireEvent.click(screen.getAllByTitle(SELECT_TITLE)[1])
    await waitFor(() => expect(screen.getByText('glm-5.2')).toBeTruthy())
    fireEvent.click(screen.getByText('glm-5.2').closest('.stage-modelpick__row')!)
    expect(client.last('cardmodel.set_suggest_model')?.params).toEqual({ card: 'c1', provider: 'zai', model: 'glm-5.2' })
    expect(client.sent('cardmodel.set').length).toBe(0)
  })
})

describe('CardSheet default model row', () => {
  it('shows the card’s own default as the active pick', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'card' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    // source==='card' → the picker names the card's model, not the inherit label.
    await waitFor(() => expect(screen.getByText('gpt-5.5')).toBeTruthy())
    expect(screen.getByText('Default model')).toBeTruthy()
  })

  it('shows the workspace fallback label when the card inherits', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'workspace' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    // source!=='card' → no card-specific pick, so the picker shows what it inherits.
    await waitFor(() => expect(screen.getByText('Workspace default')).toBeTruthy())
  })

  it('files a card default when a model is picked', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'workspace' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect(screen.getByText('Workspace default')).toBeTruthy())
    fireEvent.click(screen.getAllByTitle(SELECT_TITLE)[0]) // the default-model picker
    await waitFor(() => expect(screen.getByText('glm-5.2')).toBeTruthy())
    fireEvent.click(screen.getByText('glm-5.2').closest('.stage-modelpick__row')!)
    const cmd = client.last('cardmodel.set')
    expect(cmd?.params).toEqual({ card: 'c1', provider: 'zai', model: 'glm-5.2' })
  })

  it('clears the card default from the picker’s Default row', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'card' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect(screen.getByText('gpt-5.5')).toBeTruthy())
    fireEvent.click(screen.getAllByTitle(SELECT_TITLE)[0]) // the default-model picker
    // The inherit row (defaultLabel) clears the pref — empty strings on the wire.
    await waitFor(() => expect(screen.getByText('Workspace default')).toBeTruthy())
    fireEvent.click(screen.getByText('Workspace default').closest('.stage-modelpick__row')!)
    expect(client.last('cardmodel.set')?.params).toEqual({ card: 'c1', provider: '', model: '' })
  })

  it('hides the row on a daemon that does not serve the resolver', async () => {
    const client = stub(new Error('unsupported'))
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    // Wait until the (failing) resolve has been attempted, then assert it left no row.
    await waitFor(() => expect(client.sent('models.default_for').some((c) => (c.params as { card?: string }).card === 'c1')).toBe(true))
    await waitFor(() => expect(screen.getByText('Kobeni')).toBeTruthy()) // sheet still rendered
    expect(screen.queryByText('Default model')).toBeNull()
  })
})

describe('CardSheet line length', () => {
  it('shows what the card inherits, and files a cap of its own', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'workspace', max_tokens: 1200, max_tokens_source: 'builtin' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect(screen.getByText('Line length')).toBeTruthy())
    const input = document.getElementById('stage-cardsheet-cap') as HTMLInputElement
    expect(input.value).toBe('')
    expect(input.placeholder).toContain('1200')

    fireEvent.input(input, { target: { value: '600' } })
    fireEvent.blur(input)
    await waitFor(() => expect(client.last('cardmodel.set_max_tokens')?.params).toEqual({ card: 'c1', max_tokens: 600 }))
  })

  it('clears the card’s own cap when the field is emptied', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'card', max_tokens: 600, max_tokens_source: 'card' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect((document.getElementById('stage-cardsheet-cap') as HTMLInputElement)?.value).toBe('600'))
    const input = document.getElementById('stage-cardsheet-cap') as HTMLInputElement
    fireEvent.input(input, { target: { value: '' } })
    fireEvent.blur(input)
    await waitFor(() => expect(client.last('cardmodel.set_max_tokens')?.params).toEqual({ card: 'c1', max_tokens: 0 }))
  })

  // A card whose set_max_tokens replies wait in `hold` until the test releases
  // them, and whose default_for then reports the stored cap.
  function mountHeld(hold: (() => void)[], own = 0) {
    let cap = own
    const view = () => ({ provider: 'openai', model: 'gpt-5.5', source: 'workspace' as const, max_tokens: cap || 1200, max_tokens_source: cap ? 'card' : 'builtin' })
    const client = fakeClient({
      respond: (method: Verb, params: unknown) => {
        switch (method) {
          case 'cards.get':
            return { id: 'c1', name: 'Kobeni', raw: { data: {} } }
          case 'models.default_for':
            return view()
          case 'cardmodel.set_max_tokens':
            cap = (params as { max_tokens: number }).max_tokens
            return new Promise<object>((done) => hold.push(() => done({})))
          default:
            return {}
        }
      },
    })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    return client
  }
  const capBox = () => document.getElementById('stage-cardsheet-cap') as HTMLInputElement

  it('keeps a value typed while an earlier save is in flight', async () => {
    const hold: (() => void)[] = []
    mountHeld(hold)
    await waitFor(() => expect(capBox()).toBeTruthy())
    fireEvent.input(capBox(), { target: { value: '3000' } })
    fireEvent.blur(capBox())
    await waitFor(() => expect(hold.length).toBe(1))
    fireEvent.input(capBox(), { target: { value: '4000' } })
    hold.shift()!()
    await new Promise((r) => setTimeout(r, 0))
    expect(capBox().value).toBe('4000')
  })

  it('sends a second save only after the first, so the last edit wins', async () => {
    const hold: (() => void)[] = []
    const client = mountHeld(hold, 3000)
    await waitFor(() => expect(capBox()?.value).toBe('3000'))
    fireEvent.input(capBox(), { target: { value: '4000' } })
    fireEvent.blur(capBox())
    fireEvent.input(capBox(), { target: { value: '3000' } })
    fireEvent.blur(capBox())
    await waitFor(() => expect(hold.length).toBe(1))
    hold.shift()!()
    await waitFor(() => expect(client.sent('cardmodel.set_max_tokens').length).toBe(2))
    hold.shift()!()
    expect(client.sent('cardmodel.set_max_tokens').map((c) => c.params)).toEqual([
      { card: 'c1', max_tokens: 4000 },
      { card: 'c1', max_tokens: 3000 },
    ])
    await waitFor(() => expect(capBox().value).toBe('3000'))
  })

  it('keeps a value typed again after a different save was queued', async () => {
    const hold: (() => void)[] = []
    const client = mountHeld(hold)
    await waitFor(() => expect(capBox()).toBeTruthy())
    fireEvent.input(capBox(), { target: { value: '3000' } })
    fireEvent.blur(capBox())
    fireEvent.input(capBox(), { target: { value: '4000' } })
    fireEvent.blur(capBox())
    // The same text as the first save, but a newer edit, not yet saved.
    fireEvent.input(capBox(), { target: { value: '3000' } })
    await waitFor(() => expect(hold.length).toBe(1))
    hold.shift()!()
    await waitFor(() => expect(client.sent('cardmodel.set_max_tokens').length).toBe(2))
    hold.shift()!()
    await new Promise((r) => setTimeout(r, 0))
    expect(capBox().value).toBe('3000')
  })

  it('refuses text that is not a number, and keeps the stored cap', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'card', max_tokens: 600, max_tokens_source: 'card' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect(capBox()?.value).toBe('600'))
    // A browser number box reports "1e" as "", which would clear the cap.
    // happy-dom keeps the text, so the box type is what this test can see.
    expect(capBox().type).toBe('text')
    fireEvent.input(capBox(), { target: { value: '1e' } })
    fireEvent.blur(capBox())
    await waitFor(() => expect(screen.getByText('Line length must be a whole number of tokens.')).toBeTruthy())
    expect(client.sent('cardmodel.set_max_tokens').length).toBe(0)
  })

  it('sends nothing when the field was not changed', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'card', max_tokens: 600, max_tokens_source: 'card' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect(screen.getByText('Line length')).toBeTruthy())
    fireEvent.blur(document.getElementById('stage-cardsheet-cap') as HTMLInputElement)
    expect(client.sent('cardmodel.set_max_tokens').length).toBe(0)
  })
})

describe('CardSheet persona for new chats', () => {
  it('shows the inherited default, and files a persona for the card', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'workspace', max_tokens: 1200, max_tokens_source: 'builtin' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect(document.getElementById('stage-cardsheet-persona')).toBeTruthy())
    const select = document.getElementById('stage-cardsheet-persona') as HTMLSelectElement
    expect(select.value).toBe('')
    expect(select.options[0].textContent).toBe('Workspace default (Kira)')

    fireEvent.change(select, { target: { value: 'aki' } })
    await waitFor(() => expect(client.last('cardmodel.set_user_persona')?.params).toEqual({ card: 'c1', ref: 'aki' }))
  })

  it('selects the card’s own persona, and clears it back to the default', async () => {
    const client = stub({ provider: 'openai', model: 'gpt-5.5', source: 'workspace', max_tokens: 1200, max_tokens_source: 'builtin', user_persona: 'aki' })
    render(<CardSheet client={client} card={card} busy={false} onClose={() => {}} onStart={() => {}} />)
    await waitFor(() => expect((document.getElementById('stage-cardsheet-persona') as HTMLSelectElement)?.value).toBe('aki'))
    const select = document.getElementById('stage-cardsheet-persona') as HTMLSelectElement
    fireEvent.change(select, { target: { value: '' } })
    await waitFor(() => expect(client.last('cardmodel.set_user_persona')?.params).toEqual({ card: 'c1', ref: '' }))
  })
})
