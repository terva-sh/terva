// @vitest-environment happy-dom
//
// The "playing as" chip is a menu of saved personas. It used to leave the
// scene for the studio even to switch between personas already saved.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/preact'
import { fakeClient } from '../../platform/ctrlproto/testing'
import type { Verb } from '../../platform/ctrlproto/types'
import { PersonaMenu } from './PersonaMenu'

afterEach(cleanup)

const personas = [
  { ref: 'kira', name: 'Kira', description: 'A wary courier.', default: true },
  { ref: 'aki', name: 'Aki', description: 'A tired regular.' },
]

function open(playingAs: string) {
  const onEdit = vi.fn()
  const client = fakeClient({
    respond: (method: Verb) => (method === 'userpersonas.list' ? { personas } : {}),
  })
  render(<PersonaMenu client={client} sessionId="s1" playingAs={playingAs} onEdit={onEdit} />)
  fireEvent.click(document.querySelector('.stage-chat__playingas') as HTMLElement)
  return { client, onEdit }
}

describe('PersonaMenu', () => {
  it('lists the saved personas and marks the one bound', async () => {
    open('Kira')
    await waitFor(() => expect(screen.getByText('Aki')).toBeTruthy())
    const here = document.querySelector('.stage-personamenu__item--here')
    expect(here?.textContent).toContain('Kira')
    expect(here?.getAttribute('aria-checked')).toBe('true')
  })

  it('binds a picked persona by ref, in this session, and closes', async () => {
    const { client } = open('Kira')
    await waitFor(() => expect(screen.getByText('Aki')).toBeTruthy())
    fireEvent.click(screen.getByText('Aki'))
    const sent = client.last('user.bind')
    expect(sent?.params).toEqual({ ref: 'aki' })
    expect(sent?.sess).toBe('s1')
    expect(document.querySelector('.stage-personamenu__list')).toBeNull()
  })

  // The session holds a copy of the persona's fields. After an edit in the
  // studio, tapping the bound row is how the scene picks the new ones up.
  it('rebinds the persona already bound', async () => {
    const { client } = open('Kira')
    await waitFor(() => expect(screen.getByText('Aki')).toBeTruthy())
    fireEvent.click(document.querySelector('.stage-personamenu__item--here') as HTMLElement)
    expect(client.last('user.bind')?.params).toEqual({ ref: 'kira' })
  })

  it('clears the binding', async () => {
    const { client } = open('Kira')
    await waitFor(() => expect(screen.getByText('Aki')).toBeTruthy())
    fireEvent.click(screen.getByText('Nobody (the scene says “User”)'))
    expect(client.last('user.bind')?.params).toEqual({ name: '' })
  })

  it('offers no clear when nobody is bound', async () => {
    open('')
    await waitFor(() => expect(screen.getByText('Aki')).toBeTruthy())
    expect(screen.queryByText('Nobody (the scene says “User”)')).toBeNull()
  })

  it('hands editing to the studio', async () => {
    const { onEdit, client } = open('Kira')
    fireEvent.click(screen.getByText('Edit or create…'))
    expect(onEdit).toHaveBeenCalledTimes(1)
    expect(client.sent('user.bind').length).toBe(0)
  })
})
