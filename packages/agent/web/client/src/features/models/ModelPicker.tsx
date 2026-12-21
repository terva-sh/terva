import { useEffect, useRef, useState } from 'preact/hooks'
import { t } from '../../i18n'
import type { ModelInfo, ModelTierRung } from '../../platform/ctrlproto/types'
import { humanCount } from '../../ui/formatting'
import { renamedTo } from './label'
import { tierState } from './ModelTiersPanel'

// The hover legend for a provider's dots. A tooltip is the web's version of the
// line the TUI has to spend on a legend, and it can name every rung's state
// rather than only the vocabulary.
function tierTitle(rungs: ModelTierRung[]): string {
  const word = (r: ModelTierRung) => {
    const st = tierState(r)
    return st === 'override' ? t('set') : st === 'built-in' ? t('built-in') : t('empty')
  }
  return rungs.map((r) => `${r.rung}: ${word(r)}`).join(' · ')
}

// ModelPicker is the searchable model switcher: a filter box over favorites +
// per-provider groups, each row a click-to-switch with its own ★ toggle and a
// ◉ set-as-default toggle (the TUI picker's ctrl+d, which arms the same
// project/global choice).
//
// Hidden models are the counterweight to favorites: favorites raise a handful,
// hiding lowers the many, which is what makes a 300-model provider like
// OpenRouter usable at all. They are filtered out here rather than dropped on
// arrival — the daemon sends them flagged precisely so "show hidden" has
// something to offer and the un-hide has a row to act on.
export function ModelPicker({
  groups,
  favorites,
  current,
  onSwitch,
  onToggleFavorite,
  onToggleHidden,
  onSetDefault,
  onEdit,
  onAdd,
  onTiers,
  tierSummaries,
  onRefresh,
  refreshing,
  onClose,
}: {
  groups: [string, ModelInfo[]][]
  favorites: ModelInfo[]
  current?: string
  onSwitch: (id: string, provider?: string) => void
  onToggleFavorite: (provider: string, id: string, on: boolean) => void
  onToggleHidden: (provider: string, id: string, on: boolean) => void
  onSetDefault: (provider: string, id: string, scope: 'global' | 'project') => void
  // Opens the per-model overrides (context window, max tokens, …). They are
  // settings ABOUT this model, so they hang off its row rather than off a pane
  // that would have to list every model a second time.
  onEdit: (provider: string, id: string) => void
  // Opens the create form, cloned from this row. Optional: a daemon that does
  // not serve models.add simply does not offer the affordance, rather than
  // offering one whose save can only fail.
  onAdd?: (provider: string, id: string) => void
  // Open a provider's sub-agent tier ladder. Optional: a daemon that cannot
  // serve models.tiers simply does not offer the affordance.
  onTiers?: (provider: string) => void
  // Each provider's ladder, for the dots on its group header — so the state of
  // every ladder is visible without opening any of them. Absent for a provider
  // whose ladder could not be read, which draws NO dots rather than empty ones:
  // "not known" and "nothing resolves" are different answers, and only the
  // second is a problem worth flagging.
  tierSummaries?: Record<string, ModelTierRung[]>
  // Re-list a provider's models from the provider itself, or every provider's
  // for ''. For a proxy whose model set changed while the daemon runs.
  // Optional, like onTiers.
  onRefresh?: (provider: string) => void
  // The provider a refresh is running for ('' for all), or null. One at a
  // time: the buttons disable while it runs.
  refreshing?: string | null
  onClose: () => void
}) {
  const [q, setQ] = useState('')
  // The model whose scope prompt is armed, mirroring the TUI's two-key confirm:
  // choosing a default is a persistent, cross-session write, so it does not
  // happen on a single tap. Held as a key, and the prompt renders once in the
  // footer — a model appears in both the ★ group and its provider group, so an
  // inline prompt would render twice for the same choice.
  const [promoting, setPromoting] = useState<ModelInfo | null>(null)
  // Off by default — the point of hiding is that you stop seeing them. Kept as
  // view state rather than persisted: "show me what I tidied away" is a
  // momentary errand, and a switch that survived a reload would quietly undo
  // the setting it exists to manage.
  const [showHidden, setShowHidden] = useState(false)
  const searchRef = useRef<HTMLInputElement>(null)
  useEffect(() => searchRef.current?.focus(), [])
  const needle = q.trim().toLowerCase()
  // A renamed model has to stay findable by BOTH spellings: the operator
  // searches for the name they gave it, someone reading a log searches the id.
  const match = (model: ModelInfo) =>
    !needle ||
    model.id.toLowerCase().includes(needle) ||
    model.provider.toLowerCase().includes(needle) ||
    (!!model.renamed && (model.display_name ?? '').toLowerCase().includes(needle))
  // Hidden is a gate ahead of the text filter, not one more predicate beside
  // it: with the switch off a hidden model can never surface, however specific
  // the search.
  const visible = (model: ModelInfo) => showHidden || !model.hidden
  const hiddenCount =
    favorites.filter((m) => m.hidden).length +
    groups.reduce((n, [, models]) => n + models.filter((m) => m.hidden).length, 0)
  const favMatched = favorites.filter(visible).filter(match)
  const groupsMatched = groups
    .map(
      ([provider, models]) =>
        [provider, models.filter(visible).filter(match)] as [string, ModelInfo[]],
    )
    .filter(([, models]) => models.length > 0)

  const row = (model: ModelInfo, keyPrefix: string) => (
    <div
      key={keyPrefix + model.provider + '/' + model.id}
      class={`pick-row${model.id === current ? ' current' : ''}${model.hidden ? ' is-hidden' : ''}`}
      onClick={() => onSwitch(model.id, model.provider)}
    >
      <button
        class="pick-star"
        title={model.favorite ? t('Unfavorite') : t('Favorite')}
        onClick={(event) => {
          event.stopPropagation()
          onToggleFavorite(model.provider, model.id, !model.favorite)
        }}
      >
        {model.favorite ? '★' : '☆'}
      </button>
      <button
        class={`pick-default${model.default ? ' on' : ''}`}
        title={
          model.default
            ? model.default_scope === 'project'
              ? t('Default for new sessions (this project)')
              : t('Default for new sessions (everywhere)')
            : t('Set as default for new sessions')
        }
        onClick={(event) => {
          event.stopPropagation()
          setPromoting(model)
        }}
      >
        {model.default ? '◉' : '○'}
      </button>
      <button
        class={`pick-default${model.hidden ? ' on' : ''}`}
        title={
          model.hidden
            ? model.hidden_by && model.hidden_by !== `${model.provider}/${model.id}`
              ? // A pattern put it here, so restoring writes an exception
                // rather than deleting anything. Say so: the rule is the
                // operator's and it still governs every other model it covers.
                t('Hidden by the rule “%s” — show this one anyway', model.hidden_by)
              : t('Hidden from the pickers — show it again')
            : t('Hide this model from the pickers')
        }
        onClick={(event) => {
          event.stopPropagation()
          onToggleHidden(model.provider, model.id, !model.hidden)
        }}
      >
        {model.hidden ? '⊘' : '◌'}
      </button>
      <button
        class="pick-default"
        title={t('Model settings (thinking, context window, max tokens, …)')}
        onClick={(event) => {
          event.stopPropagation()
          onEdit(model.provider, model.id)
        }}
      >
        ⚙
      </button>
      {/* Clone-from, so the action hangs off a row rather than off the footer:
          the row IS the source, and the new model starts from settings that
          already work. A blank form would have to invent a context window, and
          a model without one never auto-condenses. Same shape as ctrl+n in the
          terminal picker, which acts on the selected row. */}
      {onAdd && (
        <button
          class="pick-default"
          title={t('Add a model like this one, for an id terva does not ship yet')}
          onClick={(event) => {
            event.stopPropagation()
            onAdd(model.provider, model.id)
          }}
        >
          ＋
        </button>
      )}
      <span class="pick-id">{renamedTo(model) ?? model.id}</span>
      {/* The two models.json cases read differently because the ⚙ form's reset
          button does two different things to them. "custom" means the entry IS
          the model, so removing it takes the row away; "edited" means a tweak
          over a row that survives the reset.

          Its own span rather than text appended to .pick-meta: that one
          ellipsizes, and this is the signal that decides whether the operator
          is about to delete something. It must not be the first thing a narrow
          row eats. */}
      {model.custom ? (
        <span class="pick-tag" title={t('Defined only in your models.json, so deleting its entry removes it')}>
          {t('custom')}
        </span>
      ) : model.source === 'user' ? (
        <span class="pick-tag" title={t('Your models.json overrides this model, so it can be reset to defaults')}>
          {t('edited')}
        </span>
      ) : null}
      {/* The id follows the name rather than being replaced by it: it is what
          the operator renamed away from, and the only spelling that appears in
          logs, sessions, and --model. It ellipsizes when the row is tight, so
          the title carries it in full — the tail of a local id (:Q4_K_XL) is
          the quantization, not decoration. */}
      <span class="pick-meta" title={renamedTo(model) ? model.id : undefined}>
        {model.provider}
        {model.context_window ? ' · ' + humanCount(model.context_window) : ''}
        {/* Last, so that when the row is tight the ellipsis eats the id rather
            than the context window: the id is recoverable from the title, the
            window is not shown anywhere else on the row. */}
        {renamedTo(model) ? ' · ' + model.id : ''}
      </span>
    </div>
  )

  return (
    <div class="modal-scrim" onClick={onClose}>
      <div class="modal picker" onClick={(event) => event.stopPropagation()}>
        <input
          class="pick-search"
          ref={searchRef}
          placeholder={t('Search models…')}
          value={q}
          onInput={(event) => setQ((event.target as HTMLInputElement).value)}
          onKeyDown={(event) => event.key === 'Escape' && onClose()}
        />
        <div class="pick-list">
          {favMatched.length > 0 && <div class="pick-group">★ {t('favorites')}</div>}
          {favMatched.map((model) => row(model, 'fav:'))}
          {groupsMatched.map(([provider, models]) => (
            <div key={'grp' + provider}>
              <div class="pick-group">
                {provider}
                {/* Tiers belong to a PROVIDER, so the affordance sits on the
                    group header rather than on a row — and never on the ★
                    favorites group, which spans every provider. */}
                {onTiers && (
                  <>
                    {(tierSummaries?.[provider]?.length ?? 0) > 0 && (
                      <span class="pick-tiers" title={tierTitle(tierSummaries![provider])}>
                        {tierSummaries![provider].map((r) => (
                          <span key={r.rung} class="pick-tier-dot" data-source={tierState(r)} />
                        ))}
                      </span>
                    )}
                    <button
                      class="pick-default"
                      title={t('Sub-agent tiers')}
                      onClick={(event) => {
                        event.stopPropagation()
                        onTiers(provider)
                      }}
                    >
                      ⇅
                    </button>
                  </>
                )}
                {/* On the provider header, like tiers, and for the same reason:
                    a model list belongs to a provider. */}
                {onRefresh && (
                  <button
                    class={`pick-default${refreshing === provider ? ' on' : ''}`}
                    title={t('Refresh this provider’s model list')}
                    aria-label={t('Refresh %s models', provider)}
                    disabled={refreshing != null}
                    onClick={(event) => {
                      event.stopPropagation()
                      onRefresh(provider)
                    }}
                  >
                    ⟳
                  </button>
                )}
              </div>
              {models.map((model) => row(model, 'g:'))}
            </div>
          ))}
          {favMatched.length === 0 && groupsMatched.length === 0 && (
            <div class="pick-empty">
              {hiddenCount > 0 && !showHidden
                ? // Never report "nothing here" when the answer is sitting
                  // behind the switch: an empty list plus hidden models is the
                  // one moment the user most needs to be told they exist.
                  t('no visible models match “%s” — %d hidden', q, hiddenCount)
                : t('no models match “%s”', q)}
            </div>
          )}
        </div>
        {(hiddenCount > 0 || onRefresh) && (
          <div class="pick-showhidden">
            {hiddenCount > 0 && (
              <button
                class={showHidden ? 'on' : ''}
                aria-pressed={showHidden}
                onClick={() => setShowHidden((on) => !on)}
              >
                {showHidden ? t('Hide hidden models') : t('Show hidden (%d)', hiddenCount)}
              </button>
            )}
            {hiddenCount > 0 && showHidden && <span>{t('dimmed rows are hidden — ⊘ restores one')}</span>}
            {/* Every provider at once. Also the only way to reach a provider
                whose list came back empty, because it has no group header. */}
            {onRefresh && (
              <button
                class={`pick-refresh-all${refreshing === '' ? ' on' : ''}`}
                disabled={refreshing != null}
                onClick={() => onRefresh('')}
              >
                {refreshing != null ? t('Refreshing…') : t('⟳ Refresh model lists')}
              </button>
            )}
          </div>
        )}
        {promoting && (
          <div class="pick-promote">
            <span class="pick-promote-q">{t('set “%s” as the default for new sessions:', promoting.id)}</span>
            <div class="pick-promote-btns">
              <button
                class="btn sm primary"
                onClick={() => {
                  onSetDefault(promoting.provider, promoting.id, 'global')
                  setPromoting(null)
                }}
              >
                {t('Everywhere')}
              </button>
              <button
                class="btn sm"
                title={t('Only in this workspace, and only while it is trusted')}
                onClick={() => {
                  onSetDefault(promoting.provider, promoting.id, 'project')
                  setPromoting(null)
                }}
              >
                {t('This project')}
              </button>
              <button class="btn sm" onClick={() => setPromoting(null)}>
                {t('Cancel')}
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
