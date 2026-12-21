// @vitest-environment happy-dom
//
// Switching between a character's chats from inside one. Before, the way to
// another conversation with the same card was back to the Library, find the
// character, and pick again.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { fakeClient } from '../../platform/ctrlproto/testing'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/preact'
import type { WireEvent } from '../../platform/ctrlproto/types'
import { Chat } from './Chat'

afterEach(() => {
  cleanup()
  vi.useRealTimers()
})

const card = {
  id: 'kobeni-abc',
  name: 'Kobeni',
  spec_version: '2.0',
  greetings: 1,
  raw: { spec: 'chara_card_v2', spec_version: '2.0', data: { first_mes: 'h-hi' } },
}

const sessions = [
  { id: 's1', title: 'The late shift', card: 'kobeni-abc', experience: 'chat' },
  { id: 's2', title: 'Day off', card: 'kobeni-abc', experience: 'chat' },
  { id: 's3', title: 'Someone else', card: 'makima-def', experience: 'chat' },
]

function mount(session: Record<string, unknown>) {
  vi.useFakeTimers()
  const onOpenSession = vi.fn()
  const client = fakeClient({
    respond: (method) => {
      if (method === 'cards.get') return card
      if (method === 'cards.lint') return { findings: [] }
      if (method === 'sessions.list') return { sessions }
      if (method === 'sessions.create') return { session: { id: 's9' } }
      return {}
    },
  })
  render(<Chat client={client} sessionId="s1" onBack={() => {}} onOpenSession={onOpenSession} onOpenStudio={() => {}} />)
  act(() => {
    client.emit('s1', {
      type: 'snapshot',
      snapshot: { epoch: 1, base: 0, total: 1, busy: false, session, messages: [{ role: 'assistant', content: [{ type: 'text', text: 'h-hi' }] }] },
    } as unknown as WireEvent)
    vi.advanceTimersByTime(64)
  })
  return { client, onOpenSession }
}

const flush = () =>
  act(async () => {
    for (let i = 0; i < 4; i++) await Promise.resolve()
  })

async function openSwitcher() {
  await flush()
  const btn = document.querySelector('.stage-chat__chatsbtn') as HTMLElement | null
  expect(btn).not.toBeNull()
  fireEvent.click(btn!)
  await flush()
}

describe('Chat switches between a character’s chats', () => {
  it('lists only this card’s chats, marks the open one, and offers no delete on it', async () => {
    mount({ id: 's1', experience: 'chat', card: 'kobeni-abc' })
    await openSwitcher()
    const rows = Array.from(document.querySelectorAll('.stage-charchats__row'))
    expect(rows.map((r) => r.querySelector('.stage-charchats__title')?.textContent)).toEqual([
      'The late shiftopen now',
      'Day off',
    ])
    expect(rows[0].classList.contains('stage-charchats__row--current')).toBe(true)
    expect(rows[0].querySelector('.stage-charchats__del')).toBeNull()
    expect(rows[1].querySelector('.stage-charchats__del')).not.toBeNull()
  })

  it('opens another chat with the character', async () => {
    const { onOpenSession } = mount({ id: 's1', experience: 'chat', card: 'kobeni-abc' })
    await openSwitcher()
    fireEvent.click(screen.getByText('Day off'))
    expect(onOpenSession).toHaveBeenCalledWith('s2')
    expect(document.querySelector('.stage-charchats__list')).toBeNull()
  })

  it('starts a new chat with the character', async () => {
    const { client, onOpenSession } = mount({ id: 's1', experience: 'chat', card: 'kobeni-abc' })
    await openSwitcher()
    fireEvent.click(screen.getByText('+ New chat'))
    await flush()
    expect(client.last('sessions.create')?.params).toMatchObject({ experience: 'chat', card: 'kobeni-abc', greeting: 0 })
    expect(onOpenSession).toHaveBeenCalledWith('s9')
  })

  it('shows no switcher on a card-less chat', async () => {
    mount({ id: 's1', experience: 'chat', persona: 'kartoittaja' })
    await flush()
    expect(document.querySelector('.stage-chat__chatsbtn')).toBeNull()
  })
})
