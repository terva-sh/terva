import { useEffect, useState } from 'preact/hooks'
import { errText } from '../../platform/ctrlproto/errors'
import { t } from '../../i18n'
import type { ClientLike } from '../../platform/ctrlproto/client'
import type { UserPersonaView, UserPersonasListResult } from '../../platform/ctrlproto/types'

// PersonaMenu is the "playing as" chip in a chat's topbar and the menu it
// opens: the saved user personas, one tap to bind. It used to be a link to the
// studio's You tab, which left the scene to switch between personas already
// saved. Editing and creating still go there, through the last row.
//
// The session stores the bound persona's fields, not its ref (a bind copies
// them), so the bound row is the saved persona with the same name. Its row
// still binds: the saved fields can have changed since the session copied them.
export function PersonaMenu(props: {
  client: ClientLike
  sessionId: string
  playingAs: string
  onEdit: () => void
}) {
  const { client, sessionId, playingAs, onEdit } = props
  const [open, setOpen] = useState(false)
  const [personas, setPersonas] = useState<UserPersonaView[] | null>(null)
  const [error, setError] = useState('')

  // Fetched on each open, so a persona saved in the studio shows up on return.
  useEffect(() => {
    if (!open) return
    setError('')
    client
      .send<UserPersonasListResult>('userpersonas.list', {})
      .then((r) => setPersonas(r.personas ?? []))
      .catch((e: unknown) => setError(errText(e)))
  }, [open])

  const bind = (params: { ref: string } | { name: string }) => {
    setOpen(false)
    client.send('user.bind', params, sessionId).catch((e: unknown) => setError(errText(e)))
  }

  return (
    <div class="stage-personamenu">
      {open && <div class="stage-modelpick__backdrop" onClick={() => setOpen(false)} aria-hidden="true" />}
      <button
        class={`stage-chat__playingas ${playingAs ? '' : 'stage-chat__playingas--unset'}`}
        title={playingAs ? t('You are playing as %s — switch or edit', playingAs) : t('Set who you are in this scene')}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
      >
        <span class="stage-chat__playingas__icon" aria-hidden="true">🎭</span>
        <span class="stage-chat__playingas__name">{playingAs || t('Who are you?')}</span>
        <span class="stage-modelpick__caret" aria-hidden="true">{open ? '▴' : '▾'}</span>
      </button>
      {open && (
        <ul class="stage-personamenu__list" role="menu">
          {personas === null && !error && <li class="stage-personamenu__note">{t('Loading…')}</li>}
          {personas?.length === 0 && <li class="stage-personamenu__note">{t('No saved personas yet.')}</li>}
          {personas?.map((p) => {
            const here = p.name === playingAs
            return (
              <li key={p.ref ?? p.name} role="none">
                <button
                  role="menuitemradio"
                  aria-checked={here}
                  class={`stage-personamenu__item ${here ? 'stage-personamenu__item--here' : ''}`}
                  onClick={() => bind(p.ref ? { ref: p.ref } : { name: p.name })}
                >
                  <span class="stage-personamenu__name">{p.name}</span>
                  {p.default && <span class="stage-personamenu__tag">{t('default')}</span>}
                  {p.description && <span class="stage-personamenu__desc">{p.description}</span>}
                </button>
              </li>
            )
          })}
          {playingAs && (
            <li role="none">
              <button role="menuitem" class="stage-personamenu__item stage-personamenu__item--quiet" onClick={() => bind({ name: '' })}>
                {t('Nobody (the scene says “User”)')}
              </button>
            </li>
          )}
          <li role="none">
            <button
              role="menuitem"
              class="stage-personamenu__item stage-personamenu__item--quiet"
              onClick={() => {
                setOpen(false)
                onEdit()
              }}
            >
              {t('Edit or create…')}
            </button>
          </li>
        </ul>
      )}
      {error && (
        <p class="stage-error stage-personamenu__error" onClick={() => setError('')}>
          {error}
        </p>
      )}
    </div>
  )
}
