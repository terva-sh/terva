// @vitest-environment happy-dom
//
// A draft that stopped at its output cap says so. Before, a cut line arrived in
// the sheet looking finished, and the player sent half a sentence.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/preact'
import { fakeClient } from '../../platform/ctrlproto/testing'
import type { Verb } from '../../platform/ctrlproto/types'
import { SuggestReply } from './SuggestReply'

afterEach(cleanup)

function open(truncated: boolean) {
  const client = fakeClient({
    respond: (method: Verb) => {
      if (method === 'cards.list') return { cards: [] }
      if (method === 'suggest.reply') return { draft: 'I reach for the', truncated }
      return {}
    },
  })
  render(<SuggestReply client={client} sessionId="s1" onClose={vi.fn()} onUse={vi.fn()} />)
  fireEvent.click(screen.getByText('Draft it ✨'))
}

describe('SuggestReply marks a cut draft', () => {
  it('says the draft was cut off when the reply hit its cap', async () => {
    open(true)
    await waitFor(() => expect(document.querySelector('.stage-suggest__draft')).toBeTruthy())
    expect(document.querySelector('.stage-suggest__cut')?.textContent).toContain('cut off')
  })

  it('says nothing for a draft that finished', async () => {
    open(false)
    await waitFor(() => expect(document.querySelector('.stage-suggest__draft')).toBeTruthy())
    expect(document.querySelector('.stage-suggest__cut')).toBeNull()
  })

  it('brings the notice back when the author reverts to a cut draft', async () => {
    const replies = [
      { draft: 'I reach for the', truncated: true },
      { draft: 'I reach for the lamp.', truncated: false },
    ]
    const client = fakeClient({
      respond: (method: Verb) => {
        if (method === 'cards.list') return { cards: [] }
        if (method === 'suggest.reply') return replies.shift() ?? { draft: '' }
        return {}
      },
    })
    render(<SuggestReply client={client} sessionId="s1" onClose={vi.fn()} onUse={vi.fn()} />)
    fireEvent.click(screen.getByText('Draft it ✨'))
    await waitFor(() => expect(document.querySelector('.stage-suggest__cut')).toBeTruthy())

    const note = document.querySelector('.stage-suggest__note') as HTMLTextAreaElement
    fireEvent.input(note, { target: { value: 'finish it' } })
    fireEvent.click(screen.getByText('Refine'))
    await waitFor(() => expect(document.querySelectorAll('.stage-suggest__round').length).toBe(2))
    expect(document.querySelector('.stage-suggest__cut')).toBeNull()

    fireEvent.click(screen.getByText('↩ revert'))
    await waitFor(() => expect(document.querySelectorAll('.stage-suggest__round').length).toBe(1))
    expect(document.querySelector('.stage-suggest__cut')).toBeTruthy()
  })
})
