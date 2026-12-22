import { useComposition } from '../../ui/composition'
import { clamp, toolSubject } from '../../ui/toolSubject'
import { useComposerDraft } from './useComposerDraft'
import { errText } from '../../platform/ctrlproto/errors'
import { useCallback, useEffect, useState } from 'preact/hooks'
import type { ClientLike } from '../../platform/ctrlproto/client'
import type {
  AskRequest,
  CardSummary,
  CardView,
  CreateOpts,
  ModelInfo,
  ModelsResult,
  ReasoningRungInfo,
  SessionInfo,
  SessionsResult,
} from '../../platform/ctrlproto/types'
import type { Item } from '../../platform/conversation/store'
import { t, tn } from '../../i18n'
import { panelHref } from '../../ui/navlinks'
import { handleCodeCopyClick } from '../../ui/codecopy'
import { truncate } from '../../ui/formatting'
import { ImageGallery } from '../../ui/ImageGallery'
import { usePinnedTail } from '../../ui/pinnedtail'
import { ConnectionBanner, Placeholder } from '../../ui/Loading'
import { Markdown } from '../../ui/Markdown'
import { ReasoningDisclosure } from '../../ui/ReasoningDisclosure'
import { ReasoningPick, reasoningLabel } from '../../ui/ReasoningPick'
import { useConversation } from './useConversation'
import { useAutoGrow } from './autogrow'
import { ModelPick } from './ModelPick'
import { Steering } from './Steering'
import { SuggestReply } from './SuggestReply'
import { RealizeSheet } from './RealizeSheet'
import { CREATOR_PERSONA } from './creator'
import { DoctorOverlay, type DoctorAsk } from './SessionDoctor'
import { SceneStateCard, sceneStateOf } from './SceneState'
import { NextSceneSheet } from './NextScene'
import { CardSheet } from './CardSheet'
import { PersonaMenu } from './PersonaMenu'
import { CharacterChats } from './CharacterChats'
import type { StudioTab } from './CharacterStudio'
import type { ScenePersona } from './YouEditor'

type Character = { name: string; avatar?: string }

// The immersive chat screen (3c): a full-bleed scene background, avatar-anchored
// rows with roleplay markdown, swipe arrows + regenerate on the last response
// (the Phase-1 tail primitives), and tap-to-edit any message. It renders over the
// shared conversation store via useConversation.
// BRANCH_HINT: an edit this many messages above the end is "deep" — its downstream
// was written to the original, so the edit box points out that branching keeps them.
const BRANCH_HINT = 2

// deleteWarning is the confirm text for removing a message. Deleting the last
// message is a clean rewind; deleting one with a downstream is not, because those
// replies were written to the message that is about to vanish and they stay. The
// prompt has to say so — "This can't be undone" is true of both and distinguishes
// nothing, and the scene reading crooked afterwards is the surprise worth spending
// a sentence on. Exported for its own test: the arithmetic decides which of two
// materially different things the user is agreeing to.
export function deleteWarning(downstream: number): string {
  if (downstream <= 0) return t('Delete this message? This can’t be undone.')
  return tn(
    downstream,
    'Delete this message? The %d reply was written to it and will stay, so the scene may not read straight afterwards. Branch instead to keep this thread intact.',
    'Delete this message? The %d replies were written to it and will stay, so the scene may not read straight afterwards. Branch instead to keep this thread intact.',
  )
}

// replyTarget picks the scene line the suggest sheet drafts against: the newest
// SPOKEN message, whoever spoke it. Exported for its own test — the rule is the
// whole of whether the quote shows the right thing.
//
// Searched from the end rather than taken as the last item, because the tail is
// routinely something nobody said: a notice, a tool row, a hatch, or the user's
// own message when they have already typed. An attributed line (a posted
// Character or Narrator beat) names its actor; an ordinary reply is the bound
// character, whose name the transcript does not repeat per message.
export function replyTarget(items: Item[], characterName?: string): { actor: string; text: string } | undefined {
  for (let i = items.length - 1; i >= 0; i--) {
    const it = items[i]
    if (it.kind === 'assistant' && it.text.trim() !== '') {
      return { actor: it.actor || characterName || '', text: it.text }
    }
  }
  return undefined
}

export function Chat(props: {
  client: ClientLike
  sessionId: string
  // The socket's state, for the connection banner. A scene has no empty-state
  // lie to fix (an unanswered transcript renders as an empty transcript, which
  // is what a new scene looks like anyway) — but it is where a drop is easiest
  // to mistake for the model simply taking its time.
  //
  // Optional: a caller with nothing to say about the connection renders no
  // banner, rather than having a default stand in and assert one state or the
  // other on its behalf.
  status?: string
  // Connection generation — bumped on every (re)connect so the subscription is
  // re-established. See useConversation.
  generation?: number
  onBack: () => void
  onOpenSession: (session: string) => void
  // ✎ on the character's card, or "playing as …" in the header, leaves the scene
  // for the studio. The scene is not torn down — Stage holds it as the studio's
  // `back` — so the way out returns here. The editor used to open as a sheet over
  // this screen, which is how a save could unmount it mid-consultation.
  //
  // Both doors carry the scene's persona, not just the one that asks for the You
  // tab: a cold sessions.list row has no user fields, so the live chat is the only
  // place that knows who you are here, and the tab has to work whichever way the
  // studio was entered.
  onOpenStudio: (o: { tab: StudioTab; card: CardSummary | null; scene: ScenePersona }) => void
}) {
  const { client, sessionId, onOpenSession } = props
  const { items, loaded, busy, info, tail, msgMarks, permission, ask, send, edit, deleteAt, swipe, swipeAt, pruneAt, dropAt, retry, continueTurn, advance, cancel, decide, answerAsk, fork, discardDraft } = useConversation(client, sessionId, props.generation)
  const composer = useComposerDraft(client, sessionId)
  const { text: draft, setText: setDraft, sending } = composer
  const [reasoningOpen, setReasoningOpen] = useState(false)
  // What each rung of the ladder sends on THIS scene's model. The daemon owns
  // that answer — a rung's name is not its meaning, and the same "medium" is a
  // token budget on one model and an effort enum on another — so it arrives
  // with the model list rather than being guessed here.
  //
  // Held as ONE value because both halves describe the same model: setting them
  // separately is how the rows could end up describing one model while the
  // "native on this model" note described another.
  const [reasoningOf, setReasoningOf] = useState<{
    rungs?: ReasoningRungInfo[]
    maxNative?: boolean
    // What a scene that sets nothing actually runs at, and which layer decided
    // it. Resolved by the daemon per model rather than read off the global
    // setting: an operator's per-model level outranks the global, and this
    // screen never fetched the global for the picker anyway — it passed '',
    // so the inherit row said "follow the global setting" and named nothing.
    inherit?: string
    inheritFrom?: ModelInfo['inherit_reasoning_from']
  }>({})
  const [character, setCharacter] = useState<Character | null>(null)
  // The full bound card, kept so the header can open its detail sheet without a
  // round-trip to the Library. Editing is NOT a sheet over this screen: ✎ hands
  // off to the character studio, which owns the editor's whole lifecycle.
  const [cardView, setCardView] = useState<CardView | null>(null)
  const [cardSheet, setCardSheet] = useState(false)
  // This character's other chats, for switching without a trip back to the
  // Library. Null while the sheet is closed; fetched fresh on every open, so
  // a chat started or renamed elsewhere shows up.
  const [cardChats, setCardChats] = useState<SessionInfo[] | null>(null)
  const [editing, setEditing] = useState<{ idx: number; text: string } | null>(null)
  // The guided-regenerate box on the last response: null is closed, and ↻ stays a
  // one-click plain regenerate whether it is open or not. ignorePrior is per
  // regeneration rather than a remembered setting — "don't look at that one" is a
  // judgement about the take in front of you, not a standing preference.
  const [guiding, setGuiding] = useState<{ text: string; ignorePrior: boolean } | null>(null)
  const [steerOpen, setSteerOpen] = useState(false)
  const [suggestOpen, setSuggestOpen] = useState(false)
  const replyTo = replyTarget(items, character?.name)
  // The realize review sheet (creator C3): open from a creator conversation to
  // turn it into a playable world.
  const [realizeOpen, setRealizeOpen] = useState(false)
  // A narrowed session-doctor ask (SD2/SD3), launched from a message's edit
  // actions: keep one moment as lore, or promote a walk-on the scene voiced.
  const [doctorAsk, setDoctorAsk] = useState<DoctorAsk | null>(null)
  // The scene-break flow (SD5): null = closed, a string = open with that
  // title seeded (empty when the author started it themselves).
  const [nextScene, setNextScene] = useState<string | null>(null)
  const [error, setError] = useState('')
  // The composer grows with its content (up to the CSS cap); keyed on `draft` so
  // it also fits text dropped in by ✨ Suggest and shrinks back after a send.
  const composerRef = useAutoGrow(draft)
  const isComposing = useComposition(composerRef)

  // Load the ladder whenever the picker opens, for the model this scene is
  // actually on. Same shape as ModelPick's lazy catalog load: a chat that never
  // opens the picker never pays for it, and reopening refetches so a model
  // switched since the last open describes the NEW model rather than the old.
  // Failure leaves rungs undefined, which the picker renders honestly as "no
  // thinking setting" rather than inventing budgets.
  useEffect(() => {
    if (!reasoningOpen) return
    let live = true
    // One read. The ladder says what each rung SENDS on this model, and the row
    // now also carries what "inherit" resolves to and which layer decided it —
    // so the second fetch this used to make against the settings surface, for
    // the global alone, is gone. The global was never the whole answer: an
    // operator's per-model level outranks it, and the daemon knows both.
    client
      .send<ModelsResult>('models.list', {}, sessionId)
      .then((r) => {
        if (!live) return
        const cur = (r.models ?? []).find(
          (m) => m.id === info?.model && m.provider === info?.provider,
        )
        setReasoningOf({
          rungs: cur?.ladder ? r.reasoning_ladders?.[cur.ladder] : undefined,
          maxNative: cur?.max_native,
          inherit: cur?.inherit_reasoning,
          inheritFrom: cur?.inherit_reasoning_from,
        })
      })
      .catch(() => {
        if (live) setReasoningOf({})
      })
    return () => {
      live = false
    }
  }, [client, sessionId, reasoningOpen, info?.model, info?.provider])

  // Resolve the character from the session's card, for the avatar-anchored rows,
  // the header, and the card sheets it opens. Kept as a callback so an edit that
  // saves the card can refresh it in place (the card ref never changes, so the
  // effect below won't refire on its own).
  const loadCard = useCallback(() => {
    if (!info?.card) return
    client
      .send<CardView>('cards.get', { id: info.card })
      .then((c) => {
        setCharacter({ name: c.name, avatar: c.avatar_url })
        setCardView(c)
      })
      .catch(() => {})
  }, [client, info?.card])
  useEffect(() => {
    loadCard()
  }, [loadCard])

  // Stick to the newest message: a chat lands at the bottom (where the composer
  // is) on load, and follows new turns as they stream — unless the reader has
  // scrolled up into history, in which case we leave them where they are. The
  // session id re-pins: opening another chat starts at ITS end regardless of
  // where you were in the last one (ui/pinnedtail).
  const {
    ref: transcriptRef,
    onScroll: onTranscriptScroll,
    showJump,
    jumpToLatest,
  } = usePinnedTail<HTMLElement>([items, sessionId], sessionId)

  const bg = info?.background ? `/media/backgrounds/${info.background}` : ''
  // A creator session (C1) is a card-less chat with the cartographer: no card to
  // name it, and an empty transcript that must prompt rather than sit blank.
  const isCreator = info?.persona === CREATOR_PERSONA && !info?.card
  // A set session title wins over the card name (matching the Library's
  // `title || name`), so a rename or ✨-regenerate from Steering shows here; an
  // untitled chat falls back to the character it stars, or — with no card — to a
  // workshop label for the creator.
  const title = info?.title || character?.name || (isCreator ? t('Workshop') : t('Chat'))
  const lastAssistantId = [...items].reverse().find((it) => it.kind === 'assistant')?.id
  // Only an immersive session has a user persona at all — user.bind refuses a
  // coding session, and the creator's workshop is a conversation ABOUT a story
  // rather than one you are inside. Gated on the experience the daemon reports,
  // so a session whose info has not landed yet shows nothing rather than a
  // control that would fail on the first click.
  const isImmersive = (info?.experience === 'chat' || info?.experience === 'play') && !isCreator
  const playingAs = (info?.user_name ?? '').trim()

  const submit = () => {
    setError('')
    return composer.submit(send)
  }
  const guard = (p: Promise<unknown>) => p.catch((e: unknown) => setError(errText(e)))
  // User-directs: pick who speaks. The narrator is directed to bring the actor
  // into the scene (a normal turn), so it reuses the transcript + attribution.
  const castSpeak = (actor: string) => guard(client.send('cast.speak', { actor }, sessionId))
  const cast = info?.experience === 'play' ? info?.cast ?? {} : {}
  const sceneState = sceneStateOf(info?.world_lore)
  const saveEdit = () => {
    if (!editing) return
    guard(edit(editing.idx, editing.text))
    setEditing(null)
  }
  // Submitting an empty box is not an error — it is the plain regenerate, which is
  // what someone who opened the box and then had nothing to add actually wants.
  // retry() drops the field when the text is blank, so the daemon sees the
  // untouched original verb.
  const submitGuided = () => {
    if (!guiding) return
    guard(retry(guiding.text, guiding.ignorePrior))
    setGuiding(null)
  }
  // Delete a message outright. Confirms first (the Library's idiom for a
  // destructive act), and closes the edit box before the snapshot lands — the
  // indices below shift up by one, so an edit box still pointing at `idx` would
  // be aimed at a different message than the one the user opened.
  const deleteMessage = (index: number) => {
    if (!window.confirm(deleteWarning(msgCount - 1 - index))) return
    setEditing(null)
    guard(deleteAt(index))
  }
  // Branch (fork) at a message: a new session that shares the transcript through it
  // and diverges, leaving this one intact — the coherence-preserving alternative to
  // editing with a long downstream. Switch to the new branch on success.
  const branchAt = (index: number) => {
    setEditing(null)
    guard(fork(index).then((r) => onOpenSession(r.session.id)))
  }
  // The transcript's message count, for sizing the downstream of a deep edit.
  const msgCount = items.reduce((n, it) => Math.max(n, (it.idx ?? -1) + 1), 0)

  // Who the author is in THIS scene, handed to the studio so its You tab steers
  // this session rather than the saved library.
  const scenePersona: ScenePersona = {
    session: sessionId,
    name: info?.user_name ?? '',
    description: info?.user_description ?? '',
    gender: info?.user_gender ?? '',
    pronouns: info?.user_pronouns ?? '',
  }

  // Open the character's chats sheet: the Library's resume-or-start sheet,
  // filtered to this card, newest first as sessions.list returns them.
  const openCardChats = () => {
    const card = info?.card
    if (!card) return
    client
      .send<SessionsResult>('sessions.list', {})
      .then((r) => setCardChats((r.sessions ?? []).filter((s) => s.card === card)))
      .catch((e: unknown) => setError(errText(e)))
  }
  const deleteCardChat = (s: SessionInfo) => {
    if (!window.confirm(t("Delete “%s”? This can't be undone.", s.title || t('this chat')))) return
    client
      .send('sessions.delete', null, s.id)
      .then(() => setCardChats((cs) => (cs ? cs.filter((c) => c.id !== s.id) : cs)))
      .catch((e: unknown) => setError(errText(e)))
  }

  // Start a fresh chat with this same character — the card sheet's Start button,
  // reachable from inside a scene without a trip back to the Library.
  const startChatFrom = (greeting: number) => {
    if (!info?.card) return
    guard(
      client
        .send<{ session: SessionInfo }>('sessions.create', { experience: 'chat', card: info.card, greeting } as CreateOpts)
        .then((r) => onOpenSession(r.session.id)),
    )
  }

  return (
    <div class="stage stage-chat" style={bg ? { backgroundImage: `url("${bg}")` } : undefined}>
      <div class="stage-chat__scrim" />
      <header class="stage-topbar">
        <button
          class="stage-back"
          onClick={() => {
            // Leaving a preview the user never sent into: reclaim the draft (a
            // guarded no-op on a real chat) so it doesn't linger live.
            discardDraft()
            props.onBack()
          }}
        >
          {t('‹ Library')}
        </button>
        {/* Who is in this scene: the character, then you. One flex child, so the
            topbar's space-between keeps the pair together instead of flinging
            them to opposite ends of the strip. */}
        <div class="stage-chat__who">
          {/* The character's portrait + name open its card — view every field,
              or ✎ Edit — right from the scene, instead of backing out to the
              Library to find it. Only a card-backed session has one to open; a
              creator or plain-persona chat keeps the bare title. */}
          {info?.card && cardView ? (
            <button
              class="stage-chat__cardbtn"
              title={t('%s — view or edit their card', character?.name ?? title)}
              onClick={() => setCardSheet(true)}
            >
              {cardView.avatar_url ? (
                <img class="stage-chat__cardavatar" src={cardView.avatar_url} alt="" />
              ) : (
                <span class="stage-chat__cardavatar stage-chat__cardavatar--blank" aria-hidden="true">{initial(title)}</span>
              )}
              <span class="stage-chat__title">{title}</span>
            </button>
          ) : (
            <span class="stage-chat__title">{title}</span>
          )}
          {/* The character's other chats: switch between them, or start one,
              without backing out to the Library to pick the character again. */}
          {info?.card && cardView && (
            <button
              class="stage-chat__chatsbtn"
              title={t('Your chats with %s', character?.name ?? title)}
              aria-label={t('Your chats with %s', character?.name ?? title)}
              onClick={openCardChats}
            >
              ⇄
            </button>
          )}
          {/* Who you are in this scene, next to who you are playing with. The
              persona was steerable only from a tab inside the drawer, which is a
              strange place for the answer to "who am I here" — it belongs where
              the other half of the scene's identity already is. Unset it reads as
              an invitation rather than a value, because a scene with no persona
              addresses you as the literal "User" and nothing said so.
              Immersive sessions only: user.bind is a bad request elsewhere, and
              the cartographer's workshop has no "you" to play. */}
          {isImmersive && (
            <PersonaMenu
              client={client}
              sessionId={sessionId}
              playingAs={playingAs}
              onEdit={() => props.onOpenStudio({ tab: 'you', card: cardView, scene: scenePersona })}
            />
          )}
        </div>
        <div class="stage-chat__right">
          <span class="stage-status">{busy ? t('thinking…') : ''}</span>
          {/* The model, up front: the config reached for most often in a quick
              testing loop, now zero clicks to read and one to switch — the same
              live models.switch the Steering drawer fires, surfaced here. */}
          <ModelPick client={client} sessionId={sessionId} currentProvider={info?.provider} currentModel={info?.model} compact />
          {/* Thinking depth for THIS scene, beside the model: the other half of
              "how does this one run", and the knob a long play session is most
              likely to want different from the global default. */}
          <button
            class="stage-reasoning-btn"
            title={t("Reasoning for this session")}
            onClick={() => setReasoningOpen((v) => !v)}
          >
            {reasoningLabel(info?.reasoning ?? '', reasoningOf.inherit ?? '') || '◐'}
          </button>
          {reasoningOpen && (
            <ReasoningPick
              override={info?.reasoning ?? ''}
              inherit={reasoningOf.inherit}
              inheritFrom={reasoningOf.inheritFrom}
              rungs={reasoningOf.rungs}
              maxIsNative={reasoningOf.maxNative}
              onPick={(level) => client.fire('models.reasoning', { level }, sessionId)}
              onClose={() => setReasoningOpen(false)}
            />
          )}
          {/* Carries the session, so the panel lands on THIS chat rather than
              whichever one it considers current. */}
          <a
            class="stage-nav-link stage-nav-link--icon"
            href={panelHref(sessionId)}
            title={t('Open this session in the control panel')}
            aria-label={t('Open this session in the control panel')}
          >
            ⌂
          </a>
          <button class="stage-steer-btn" title={t('Steering')} onClick={() => setSteerOpen(true)}>☰</button>
        </div>
      </header>

      {/* A scene that stops answering mid-turn is exactly where a dropped socket
          looks like the model thinking. Say which it is. */}
      {props.status && <ConnectionBanner status={props.status} />}

      <main class="stage-transcript" ref={transcriptRef} onScroll={onTranscriptScroll}>
        {/* The transcript's own empty-vs-unloaded split, and the sharpest case of
            it anywhere: the subscribe is fire-and-forget and the snapshot arrives
            later as an event, so opening a scene with three hundred messages in
            it said "Say something to begin." until it landed. Both empty states
            below are claims about a conversation, so neither may be made before
            the snapshot has answered. */}
        {items.length === 0 && !loaded && <Placeholder label={t('Loading this scene…')} rows={2} />}
        {items.length === 0 &&
          loaded &&
          (isCreator ? (
            // The creator must not speak first (an ungrounded greeting is its most
            // ungrounded output), so the blank page prompts and grounds instead —
            // static copy, not a model turn (creator C1, Finding 1).
            <div class="stage-creator-empty">
              <div class="stage-creator-empty__icon" aria-hidden="true">🧭</div>
              <p class="stage-creator-empty__lead">{t('Tell the cartographer what you have.')}</p>
              <p class="stage-creator-empty__hint">
                {t('A spark, a paragraph, a character you can already picture — or paste something you wrote. It draws your seed a few genuinely different ways, each one you could start playing tonight, and you keep the one that was already yours.')}
              </p>
            </div>
          ) : (
            <p class="stage-empty">{t('Say something to begin.')}</p>
          ))}
        {items.map((it) => (
          <ChatRow
            key={it.id}
            item={it}
            character={character}
            editing={editing != null && editing.idx === it.idx}
            canEdit={it.idx != null && 'text' in it && !('streaming' in it && it.streaming)}
            editText={editing?.text ?? ''}
            onEditText={(t) => setEditing((e) => (e ? { ...e, text: t } : e))}
            onStartEdit={() => it.idx != null && 'text' in it && setEditing({ idx: it.idx, text: it.text })}
            onSaveEdit={saveEdit}
            onCancelEdit={() => setEditing(null)}
            onBranch={() => it.idx != null && branchAt(it.idx)}
            onDelete={() => it.idx != null && deleteMessage(it.idx)}
            onKeepAsLore={() => {
              if (it.idx == null) return
              setEditing(null)
              setDoctorAsk({ focus: it.idx })
            }}
            onPromote={
              'actor' in it && it.actor && (it.directed || it.routed) && !(it.actor in (info?.cast ?? {}))
                ? () => {
                    setEditing(null)
                    setDoctorAsk({ promote: it.actor! })
                  }
                : null
            }
            branchNote={
              editing != null && editing.idx === it.idx && it.idx != null && msgCount - 1 - it.idx >= BRANCH_HINT
                ? tn(
                    msgCount - 1 - it.idx,
                    '%d message below was written to this — Save keeps it, Branch starts a new thread.',
                    '%d messages below were written to this — Save keeps them, Branch starts a new thread.',
                  )
                : undefined
            }
            isLast={it.id === lastAssistantId}
            tail={it.id === lastAssistantId ? tail : undefined}
            mark={it.idx != null ? msgMarks.get(it.idx) : undefined}
            busy={busy}
            canContinue={info?.supports_continue ?? false}
            onSwipe={(v) => guard(swipe(v))}
            onSwipeAt={(v) => it.idx != null && guard(swipeAt(it.idx, v))}
            onPrune={() => it.idx != null && guard(pruneAt(it.idx))}
            onDropTake={(v) => it.idx != null && guard(dropAt(it.idx, v))}
            onRetry={() => guard(retry())}
            guiding={it.id === lastAssistantId ? guiding : null}
            onOpenGuide={() => {
              setEditing(null) // the edit box and the guidance box share the row
              setGuiding({ text: '', ignorePrior: false })
            }}
            onGuideChange={setGuiding}
            onSubmitGuide={submitGuided}
            onCancelGuide={() => setGuiding(null)}
            onContinue={() => guard(continueTurn())}
          />
        ))}
        {/* Sticks to the bottom of the transcript's own viewport, so it hovers
            just above the composer no matter how tall the composer grows. Only
            mounted while scrolled up, so it costs no layout at rest. */}
        {showJump && (
          <button class="stage-jump" onClick={jumpToLatest}>
            ↓ {t('Jump to latest')}
          </button>
        )}
      </main>

      {Object.keys(cast).length > 0 && (
        <div class="stage-cast-strip">
          <span class="stage-cast-strip__label">{t('Who speaks?')}</span>
          {Object.keys(cast).map((name) => (
            <button key={name} class="stage-cast-strip__actor" disabled={busy} onClick={() => castSpeak(name)}>
              🎭 {name}
            </button>
          ))}
        </div>
      )}

      {/* A turn that reaches for a gated tool, or asks a question, blocks on the
          user. Stage used to ignore both events, so the turn parked on the daemon
          with nothing on screen — it just looked like nothing happened. Rendered
          above the composer, where the answer is expected. */}
      {permission && (
        <div class="stage-interact">
          <div class="stage-interact__head">
            {t('Approve tool:')} <code>{permission.tool}</code>
          </div>
          {permission.preview && <pre class="stage-interact__preview">{truncate(permission.preview, 1500)}</pre>}
          <div class="stage-interact__actions">
            <button class="stage-interact__go" onClick={() => decide(permission.call_id, { allow: true })}>{t('Allow')}</button>
            <button title={t('For the rest of this session')} onClick={() => decide(permission.call_id, { allow: true, remember_tool: true })}>{t('Allow & remember')}</button>
            {permission.scopes && permission.scopes.length > 0 && (
              <button
                title={t('Saves a permanent allow rule scoped to this command')}
                onClick={() =>
                  decide(permission.call_id, {
                    allow: true,
                    persist_tool: true,
                    persist_scopes: permission.scopes!.map((s) => s.pattern),
                  })
                }
              >
                {t('Always allow “%s”', permission.scopes.map((s) => s.display).join(', '))}
              </button>
            )}
            <button class="stage-interact__deny" onClick={() => decide(permission.call_id, { allow: false, reason: 'denied by user' })}>{t('Deny')}</button>
          </div>
        </div>
      )}

      {ask && <AskPrompt request={ask} onAnswer={answerAsk} />}

      {/* The pinned scene-state card (SD4): above the composer, not buried in
          lore — the one piece of World state worth a permanent slot on the
          play surface. Rendered only when a card is pinned; pinning happens
          via the doctor, the model (world_note), or Steering's World tab. */}
      {sceneState && <SceneStateCard client={client} sessionId={sessionId} entry={sceneState} stale={info?.scene_pin_stale} />}

      {/* A refused action reports NEXT TO THE CONTROL THAT WAS REFUSED, which
          means outside the transcript. This used to render as the first child of
          .stage-transcript — the very top of the scrollback — while the
          transcript pins itself to the bottom, so the daemon's answer to a ↻ at
          the end of a long scene ("nothing to retry", a stale-epoch conflict,
          "regenerating would discard the lines you wrote") scrolled hundreds of
          messages out of view the moment it appeared. The button looked dead:
          the refusal WAS rendered, just never where anyone was looking. Same
          reasoning as the working signal below — it lives out here so it cannot
          scroll away. */}
      {(error || composer.error) && (
        <p class="stage-error stage-error--live" role="alert" onClick={() => { setError(''); composer.clearError() }} title={t('Dismiss')}>
          {error || composer.error}
        </p>
      )}

      {/* The working signal, at the bottom where the waiting happens. The header's
          "thinking…" is easy to miss, and the per-message caret only appears once
          the FIRST token lands — so the whole provider round-trip, which is exactly
          when you wonder whether your submit registered, had nothing at all. Driven
          off busy, not off streaming, so it covers that gap; and it lives outside
          the transcript, so it does not scroll away when you read back. */}
      {busy && (
        <div class="stage-working" role="status" aria-live="polite">
          <span class="stage-working__dots" aria-hidden="true">
            <i />
            <i />
            <i />
          </span>
          <span class="stage-working__label">{t('working…')}</span>
        </div>
      )}

      {/* The exit from a creator conversation (C3): once there is something to
          work from, offer to realize it into a playable world. */}
      {isCreator && items.length > 0 && !busy && (
        <div class="stage-realize-bar">
          <span class="stage-realize-bar__label">{t('Happy with the shape of it?')}</span>
          <button class="stage-realize-bar__go" onClick={() => setRealizeOpen(true)}>
            {t('🧭 Realize this world →')}
          </button>
        </div>
      )}

      <footer class="stage-composer">
        <button
          class="stage-suggest-btn"
          title={t('Suggest a reply — draft your next message with the model')}
          aria-label={t('Suggest a reply')}
          onClick={() => setSuggestOpen(true)}
        >
          ✨
        </button>
        {/* Advance: let the scene move on without you saying anything. The other
            half of ✨ — that one drafts YOUR line, this one asks for theirs. */}
        <button
          class="stage-advance-btn"
          title={t('Advance — let the scene continue without saying anything')}
          aria-label={t('Advance the scene')}
          disabled={busy}
          onClick={() => guard(advance())}
        >
          ▶
        </button>
        <textarea
          ref={composerRef}
          value={draft}
          placeholder={t('Say something…')}
          rows={1}
          onInput={(e) => setDraft((e.target as HTMLTextAreaElement).value)}
          onKeyDown={(e) => {
            if (isComposing(e)) return
            if (e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault()
              submit()
            }
          }}
        />
        {/* Send becomes Stop while a turn runs (the panel's convention), so the
            interrupt is where your hands already are and costs no extra room.
            Stopping is what lets you get a word in: post.line / cast.speak / ▶ all
            reject while a turn is in flight, and a cancelled turn keeps whatever
            streamed as a normal truncated line, so the scene stays usable. */}
        {busy ? (
          <button class="stage-stop-btn" title={t('Stop — interrupt this turn so you can steer the scene')} onClick={cancel}>
            {t('■ Stop')}
          </button>
        ) : (
          <button onClick={submit} disabled={sending || !draft.trim()}>{t('Send')}</button>
        )}
      </footer>

      {steerOpen && (
        <Steering
          client={client}
          sessionId={sessionId}
          info={info}
          onClose={() => setSteerOpen(false)}
          onNextScene={(title) => setNextScene(title)}
        />
      )}

      {doctorAsk && <DoctorOverlay client={client} sessionId={sessionId} ask={doctorAsk} defaultProvider={info?.provider} defaultModel={info?.model} onClose={() => setDoctorAsk(null)} />}

      {nextScene !== null && (
        <NextSceneSheet
          client={client}
          sessionId={sessionId}
          suggestedTitle={nextScene}
          defaultProvider={info?.provider}
          defaultModel={info?.model}
          onOpenSession={onOpenSession}
          onClose={() => setNextScene(null)}
        />
      )}

      {suggestOpen && (
        <SuggestReply
          client={client}
          sessionId={sessionId}
          initialNote={draft}
          replyTo={replyTo}
          roster={info?.cast ?? {}}
          defaultProvider={info?.provider}
          defaultModel={info?.model}
          card={info?.card}
          onClose={() => setSuggestOpen(false)}
          onUse={(text) => setDraft(text)}
        />
      )}

      {realizeOpen && (
        <RealizeSheet
          client={client}
          sessionId={sessionId}
          defaultProvider={info?.provider}
          defaultModel={info?.model}
          onOpenSession={onOpenSession}
          onClose={() => setRealizeOpen(false)}
        />
      )}

      {/* The bound character's card, opened from the header portrait. The view
          sheet fetches the full card itself; a CardView already satisfies its
          CardSummary prop, so the one Chat holds seeds it with no extra fetch.
          ✎ Edit hands off to the editor, and a save refreshes the header. */}
      {cardChats && cardView && (
        <CharacterChats
          card={cardView}
          chats={cardChats}
          busy={busy}
          current={sessionId}
          onClose={() => setCardChats(null)}
          onOpen={(id) => {
            setCardChats(null)
            discardDraft()
            onOpenSession(id)
          }}
          onNew={() => {
            setCardChats(null)
            startChatFrom(0)
          }}
          onDetails={() => {
            setCardChats(null)
            setCardSheet(true)
          }}
          onDelete={deleteCardChat}
        />
      )}

      {cardSheet && cardView && (
        <CardSheet
          client={client}
          card={cardView}
          busy={busy}
          onClose={() => setCardSheet(false)}
          onStart={(g) => {
            setCardSheet(false)
            startChatFrom(g)
          }}
          onEdit={() => {
            setCardSheet(false)
            props.onOpenStudio({ tab: 'character', card: cardView, scene: scenePersona })
          }}
        />
      )}

    </div>
  )
}

function initial(name?: string): string {
  return (name?.trim()?.[0] ?? '·').toUpperCase()
}

// AskPrompt renders a question the turn is blocked on: the offered options, plus
// a free-text box when the asker allows one. Its own component because the custom
// answer needs local state, which the Chat body has no business holding.
function AskPrompt(props: { request: AskRequest; onAnswer: (id: string, text: string) => void }) {
  const { request, onAnswer } = props
  const [custom, setCustom] = useState('')
  return (
    <div class="stage-interact">
      <div class="stage-interact__head">{request.question}</div>
      {(request.options ?? []).length > 0 && (
        <div class="stage-interact__actions">
          {(request.options ?? []).map((option) => {
            const recommended = request.recommended_options?.includes(option) ?? false
            return (
              <button
                key={option}
                class={recommended ? 'recommended' : undefined}
                aria-label={recommended ? t('Recommended: %s', option) : undefined}
                title={recommended ? t('Recommended: %s', option) : undefined}
                onClick={() => onAnswer(request.ask_id, option)}
              >
                {recommended && <span aria-hidden="true">★ </span>}
                {option}
              </button>
            )
          })}
        </div>
      )}
      {request.allow_custom && (
        <form
          class="stage-interact__custom"
          onSubmit={(e) => {
            e.preventDefault()
            if (custom.trim()) onAnswer(request.ask_id, custom.trim())
          }}
        >
          <input value={custom} placeholder={t('Your answer…')} onInput={(e) => setCustom((e.target as HTMLInputElement).value)} />
          <button class="stage-interact__go" type="submit" disabled={!custom.trim()}>
            {t('Answer')}
          </button>
        </form>
      )}
    </div>
  )
}

function ChatRow(props: {
  item: Item
  character: Character | null
  editing: boolean
  // Whether this row has an editable message behind it. A streaming reply does
  // not, and neither does a row the transcript has no index for — offering ✎
  // there would be a button that answers with nothing.
  canEdit: boolean
  editText: string
  onEditText: (t: string) => void
  onStartEdit: () => void
  onSaveEdit: () => void
  onCancelEdit: () => void
  onBranch: () => void
  onDelete: () => void
  onKeepAsLore: () => void
  // null hides the button: only an attributed line whose actor is not already
  // on stage can promote (the server re-checks either way).
  onPromote: (() => void) | null
  branchNote: string | undefined
  onPrune: () => void
  onDropTake: (variant: number) => void
  isLast: boolean
  tail: { span_start: number; variants: number; active: number } | undefined
  mark: { index: number; variants: number; active: number } | undefined
  busy: boolean
  canContinue: boolean
  onSwipe: (variant: number) => void
  onSwipeAt: (variant: number) => void
  onRetry: () => void
  guiding: { text: string; ignorePrior: boolean } | null
  onOpenGuide: () => void
  onGuideChange: (g: { text: string; ignorePrior: boolean }) => void
  onSubmitGuide: () => void
  onCancelGuide: () => void
  onContinue: () => void
}) {
  const { item, character, editing, canEdit, isLast, tail, mark, busy } = props

  // The edit box grows with its content up to a CSS cap (like the composer),
  // keyed on editText so it fits the whole message the instant editing opens —
  // not a 4-line slit you scroll a long entry through. The ref sits idle (null)
  // on every non-editing row, so the per-row hook is a no-op until this one edits.
  const editRef = useAutoGrow(props.editText)

  // A bubble is for READING: select a line, drag out a quotation, copy a code
  // block. It used to open the editor on any click, so wanting a few words meant
  // the message turned into a textarea under your hands and you backed out of it
  // — every single time. Editing is a button now (✎, in the row's control bar).
  //
  // What remains is the code-block copy, whose button sits INSIDE the bubble and
  // therefore needs this delegated listener rather than one on an ancestor.
  const onBubbleClick = (event: MouseEvent) => {
    handleCodeCopyClick(event)
  }

  const editBox = (
    <div class="stage-edit">
      <textarea ref={editRef} value={props.editText} onInput={(e) => props.onEditText((e.target as HTMLTextAreaElement).value)} />
      <div class="stage-edit__actions">
        <button class="stage-edit__save" onClick={props.onSaveEdit}>{t('Save')}</button>
        <button class="stage-edit__cancel" onClick={props.onCancelEdit}>{t('Cancel')}</button>
        <button class="stage-edit__branch" title={t('Start a new thread from here')} onClick={props.onBranch}>{t('⑂ Branch here')}</button>
        {mark && mark.variants > 1 && (
          <button class="stage-edit__prune" title={t("Discard this message's other versions")} onClick={props.onPrune}>{t('Keep only this')}</button>
        )}
        <button class="stage-edit__lore" title={t('Draft a World lore entry from this moment')} onClick={props.onKeepAsLore}>
          {t('📖 Keep as lore')}
        </button>
        {props.onPromote && (
          <button class="stage-edit__promote" title={t('Seed a card from their played lines and put them on stage')} onClick={props.onPromote}>
            {t('🎭 Promote to cast')}
          </button>
        )}
        {/* Rightmost and last, behind a confirm: the one action here that removes
            rather than revises. Disabled mid-turn because the daemon refuses a
            revision while one is running — better to look unavailable than to
            answer a click with an error. */}
        <button class="stage-edit__delete" title={t('Delete this message')} disabled={busy} onClick={props.onDelete}>
          {t('🗑 Delete')}
        </button>
      </div>
      {props.branchNote && <p class="stage-edit__note">{props.branchNote}</p>}
    </div>
  )

  // ✎ lives at the LEFT of every control bar, the one position it can occupy on
  // every row — most rows have nothing else in the bar, and on the last reply it
  // stays clear of ↻✎, which is a different verb wearing a similar glyph.
  const editBtn = canEdit ? (
    <button class="stage-msgedit" title={t('Edit this message')} onClick={props.onStartEdit}>
      ✎
    </button>
  ) : null

  // Message-scoped swipe (Option C): an edited message keeps its alternatives, so
  // its own row carries a `‹n/m›` control — independent of the tail's, which never
  // lands on the same message.
  const msgSwipe =
    mark && mark.variants > 1 && !editing ? (
      <div class="stage-swipe stage-swipe--msg">
        <button disabled={busy || mark.active <= 0} onClick={() => props.onSwipeAt(mark.active - 1)}>◀</button>
        <span>{mark.active + 1}/{mark.variants}</span>
        <button disabled={busy || mark.active >= mark.variants - 1} onClick={() => props.onSwipeAt(mark.active + 1)}>▶</button>
        <button class="stage-swipe__drop" title={t('Remove this version')} disabled={busy} onClick={() => props.onDropTake(mark.active)}>✕</button>
      </div>
    ) : null

  switch (item.kind) {
    case 'assistant': {
      // A directed line (Phase 6) the user authored into the scene, or a routed
      // line the meta-narrator handed to a character (Worlds W3): attribute it
      // to the speaking character (or the narrator) with 🎭, not to the card's
      // main character, and drop the (possibly misleading) card avatar.
      const attributed = item.directed || item.routed
      const speaker = attributed ? (item.actor?.trim() || t('Narrator')) : character?.name
      // Directed and routed are BOTH attributed, but they are not the same thing
      // and used to render identically: a line you wrote into the scene yourself
      // and a line the meta-narrator invented came out as the same unadorned
      // "🎭 Narrator" beat, side by side, with nothing to tell them apart. The wire
      // has always distinguished them; only the UI collapsed them.
      const mark = item.directed ? '✍' : '🎭'
      const kindClass = item.directed ? ' stage-row--directed' : item.routed ? ' stage-row--routed' : ''
      const kindTitle = item.directed ? t('You wrote this line into the scene') : t('The meta-narrator handed this beat to a character')
      return (
        <div class={`stage-row stage-row--assistant${kindClass}${editing ? ' stage-row--editing' : ''}`}>
          {!attributed && character?.avatar ? (
            <img class="stage-avatar" src={character.avatar} alt="" />
          ) : (
            <div class="stage-avatar stage-avatar--blank" aria-hidden="true">{attributed ? mark : initial(character?.name)}</div>
          )}
          <div class="stage-row__body">
            {speaker && (
              <span class="stage-row__name" title={attributed ? kindTitle : undefined}>
                {attributed ? `${mark} ${speaker}` : speaker}
              </span>
            )}
            {editing ? editBox : (
              <>
                {/* Thinking leads the line it produced, collapsed. The panel has
                    shown this for a while and the stage showed nothing at all,
                    because the component and its CSS lived in the panel's own
                    tree. Both now render ui/ReasoningDisclosure. */}
                {item.reasoning && <ReasoningDisclosure summary={item.reasoning} />}
                {/* No bubble without words. A turn that thinks and then calls a
                    tool has thinking and no text, and an empty bubble in a scene
                    reads as a character saying nothing. The caret below is the
                    streaming placeholder, so nothing needs an empty box. */}
                {item.text && <Markdown class="stage-bubble" text={item.text} onClick={onBubbleClick} />}
                {item.images && <ImageGallery images={item.images} />}
              </>
            )}
            {item.streaming && <span class="stage-caret" aria-hidden="true">▋</span>}
            {msgSwipe}
            {/* The bar is no longer the last reply's alone: ✎ has to reach every
                message, so the row that carries one carries a bar. On the last
                reply it also holds the generation controls, which is where they
                have always been. */}
            {!editing && (canEdit || isLast) && (
              <div class="stage-controls">
                {editBtn}
                {isLast && (
                  <>
                    {tail && tail.variants > 1 && (
                      <div class="stage-swipe">
                        <button disabled={busy || tail.active <= 0} onClick={() => props.onSwipe(tail.active - 1)}>◀</button>
                        <span>{tail.active + 1}/{tail.variants}</span>
                        <button disabled={busy || tail.active >= tail.variants - 1} onClick={() => props.onSwipe(tail.active + 1)}>▶</button>
                      </div>
                    )}
                    <button class="stage-regen" disabled={busy} title={t('Regenerate')} onClick={props.onRetry}>↻</button>
                    {/* The guided twin sits beside the plain one rather than replacing
                        it: "just roll again" is the common case and stays one click,
                        while "roll again, but shorter" gets a box to say so in. */}
                    <button
                      class="stage-regen stage-regen--guided"
                      disabled={busy}
                      title={t('Regenerate with guidance')}
                      onClick={props.onOpenGuide}
                    >↻✎</button>
                    <button
                      class="stage-continue"
                      disabled={busy || !props.canContinue}
                      title={props.canContinue ? t('Continue') : t("Continue isn't available for this model — assistant-prefill continue is Anthropic-only")}
                      onClick={() => props.canContinue && props.onContinue()}
                    >⤸</button>
                  </>
                )}
              </div>
            )}
            {isLast && !editing && props.guiding && (
              <div class="stage-guide">
                <input
                  class="stage-guide__text"
                  autofocus
                  value={props.guiding.text}
                  placeholder={t('What should be different this time?')}
                  onInput={(e) =>
                    props.onGuideChange({ ...props.guiding!, text: (e.target as HTMLInputElement).value })
                  }
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') props.onSubmitGuide()
                    if (e.key === 'Escape') props.onCancelGuide()
                  }}
                />
                <div class="stage-guide__actions">
                  {/* Phrased as an opt-out because showing the withdrawn take is
                      the default, and it is the default because guidance is
                      usually relative — "shorter" than WHAT. Ticking this is for
                      when the last attempt went somewhere you want no trace of. */}
                  <label class="stage-guide__blind" title={t('Useful when the last attempt went somewhere you want no trace of')}>
                    <input
                      type="checkbox"
                      checked={props.guiding.ignorePrior}
                      onChange={(e) =>
                        props.onGuideChange({ ...props.guiding!, ignorePrior: (e.target as HTMLInputElement).checked })
                      }
                    />
                    {t('Start fresh — hide the previous attempt')}
                  </label>
                  <button class="stage-guide__go" disabled={busy} onClick={props.onSubmitGuide}>{t('Regenerate')}</button>
                  <button class="stage-guide__cancel" onClick={props.onCancelGuide}>{t('Cancel')}</button>
                </div>
              </div>
            )}
          </div>
        </div>
      )
    }
    case 'user':
      // A [Direction] steer (Phase 6b / cast.speak) reads as a de-emphasized OOC
      // note — the user directed the story, they didn't say this as their
      // character — so it never renders as a player bubble.
      if (item.directive) {
        return <div class="stage-row stage-row--direction">🎬 {item.text}</div>
      }
      return (
        <div class={`stage-row stage-row--user${editing ? ' stage-row--editing' : ''}`}>
          <div class="stage-row__body">
            {editing ? editBox : (
              <>
                <Markdown class="stage-bubble" text={item.text} onClick={onBubbleClick} />
                {item.images && <ImageGallery images={item.images} />}
              </>
            )}
            {msgSwipe}
            {/* Your own messages had no bar at all — the bubble WAS the button. */}
            {!editing && canEdit && <div class="stage-controls">{editBtn}</div>}
          </div>
        </div>
      )
    case 'tool': {
      // actor_spawn brings a cast member on stage — attribute the row to the
      // actor (from the call's args) rather than showing the raw tool name, so a
      // play scene reads as "who just spoke."
      const actor = item.name === 'actor_spawn' ? (item.args as { actor?: string } | undefined)?.actor : undefined
      if (actor) return <div class="stage-row stage-row--actor">🎭 {actor}</div>
      // Stage keeps tool rows to a single quiet line — but a tool that RETURNED
      // an image (generate_image, a scene backdrop) has produced something the
      // scene is about, so the picture shows even though the call stays folded.
      //
      // The line adopts one thing from the panel's card, the subject, so a row
      // reads `· edit styles.css` rather than `· edit`. It imports that
      // derivation rather than copying the heuristic, or the two drift the
      // first time stage 2 changes the panel's. Clamped harder than the panel
      // clamps it: this row has no card to sit in and no second line to fall
      // onto.
      const subject = toolSubject(item.args)
      return (
        <div class="stage-row stage-row--tool">
          <span>
            · {item.name}
            {subject ? ' ' + clamp(subject.text, 80) : ''}
          </span>
          {item.images && <ImageGallery images={item.images} />}
        </div>
      )
    }
    case 'error':
      return <div class="stage-row stage-row--error">{item.text}</div>
    case 'system':
    case 'notice':
    case 'hatch':
      return <div class="stage-row stage-row--note">{item.text}</div>
    case 'compaction':
      return <div class="stage-divider">{t('— summary —')}</div>
    case 'clear':
      return <div class="stage-divider">{t('— cleared —')}</div>
    default:
      return null
  }
}
