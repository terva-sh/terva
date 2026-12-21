import { t } from '../../i18n'
import type { ModelsRefreshResult } from '../../platform/ctrlproto/types'

// refreshSummary renders a models.refresh result as one toast line, and says
// whether any provider failed. The TUI's status line says the same thing in
// the same order (modes/interactive_model_refresh.go).
export function refreshSummary(res: ModelsRefreshResult): { text: string; failed: boolean } {
  const { text, failed } = refreshRows(res)
  if (res.cache_error) return { text: text + ' · ' + t('not saved for the next launch: %s', res.cache_error), failed: true }
  return { text, failed }
}

function refreshRows(res: ModelsRefreshResult): { text: string; failed: boolean } {
  const rows = res.providers ?? []
  if (rows.length === 0) return { text: t('No provider with a model list to ask'), failed: false }
  const delta = (added: number, removed: number) =>
    added === 0 && removed === 0 ? t('(no change)') : `(+${added} −${removed})`
  if (rows.length === 1) {
    const r = rows[0]
    if (r.error) return { text: t('%s: %s', r.provider, r.error), failed: true }
    return {
      text: t('%s: %d models %s', r.provider, r.models, delta(r.added?.length ?? 0, r.removed?.length ?? 0)),
      failed: false,
    }
  }
  let models = 0
  let added = 0
  let removed = 0
  const failed: string[] = []
  for (const r of rows) {
    if (r.error) {
      failed.push(r.provider)
      continue
    }
    models += r.models
    added += r.added?.length ?? 0
    removed += r.removed?.length ?? 0
  }
  const ok = rows.length - failed.length
  let text =
    ok === 1
      ? t('Refreshed 1 provider: %d models %s', models, delta(added, removed))
      : t('Refreshed %d providers: %d models %s', ok, models, delta(added, removed))
  if (failed.length > 0) text += ' · ' + t('failed: %s', failed.join(', '))
  return { text, failed: failed.length > 0 }
}
