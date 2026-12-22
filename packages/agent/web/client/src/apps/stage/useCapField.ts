import { useRef, useState } from 'preact/hooks'
import { t } from '../../i18n'
import { errText } from '../../platform/ctrlproto/errors'

// The props a line-length box spreads onto its <input>.
export type CapFieldProps = {
  type: 'text'
  inputMode: 'numeric'
  value: string
  onInput: (e: Event) => void
  onBlur: () => void
  onKeyDown: (e: KeyboardEvent) => void
}

// A token cap that saves on blur: the card sheet's Line length and the You
// tab's line length. `own` is the stored value as text, empty when the field
// inherits. `save` sends a cap, 0 to clear it, and `reload` fetches what the
// daemon now holds.
export function useCapField(
  own: string,
  save: (n: number) => Promise<unknown>,
  reload: () => Promise<unknown>,
  setError: (msg: string) => void,
): CapFieldProps {
  const [draft, setDraft] = useState<string | null>(null)
  // 🔑 Saves run one at a time, and a new edit is compared with the value last
  // sent rather than the one last loaded. Otherwise a save still in flight can
  // land after a later edit, or make that edit look unchanged and unsent.
  const queue = useRef<Promise<unknown>>(Promise.resolve())
  const sent = useRef<string | null>(null)
  // Counts edits, so a finished save can tell whether the box changed after
  // it was sent. Equal text is not enough: the same value typed again after a
  // different save was queued is a newer edit.
  const edits = useRef(0)
  const sends = useRef(0)

  const onBlur = () => {
    if (draft === null || draft.trim() === (sent.current ?? own)) {
      setDraft(null)
      return
    }
    const mine = edits.current
    const raw = draft.trim()
    // 🚨 A text box, never type="number": a number box reports text it cannot
    // parse, such as "1e", as empty, and empty here clears the stored cap.
    if (raw !== '' && !/^\d+$/.test(raw)) {
      setError(t('Line length must be a whole number of tokens.'))
      return
    }
    setError('')
    sent.current = raw
    const send = ++sends.current
    queue.current = queue.current
      .then(() => save(raw === '' ? 0 : Number(raw)))
      .then(() => reload())
      .then(() => {
        // The reload shows this save once no later one is queued behind it.
        if (sends.current === send) sent.current = null
        // Clear the draft only when nothing was typed after this save was
        // sent. A newer edit stays, and its own blur saves it.
        if (edits.current === mine) setDraft(null)
      })
      .catch((e: unknown) => {
        if (sends.current === send) sent.current = null
        setError(errText(e))
      })
  }

  return {
    type: 'text',
    inputMode: 'numeric',
    value: draft ?? own,
    onInput: (e) => {
      edits.current++
      setDraft((e.target as HTMLInputElement).value)
    },
    onBlur,
    onKeyDown: (e) => {
      if (e.key === 'Enter') (e.target as HTMLInputElement).blur()
    },
  }
}
