/** SlackChat - the #office-general chat panel: header, settings pills, messages, reactions and the input bar. */
import { useSeasonArt } from '../season'
import React, { useEffect, useId, useRef, useState, useCallback } from 'react'
import { ROLE_TO_CHAR } from '../config'
import { getSpritePath } from '../officeArt'
import IncidentBadge from './IncidentBadge'
import { officeHttpBase } from '../serverUrl'
import { useServerSettings, setAnswerPermissions, setAiPaused, setNotifyPermissions } from '../serverSettings'
import { t, useT } from '../i18n'

/** @param base a sprite to use instead of the role's (a session's agent drawn by tool and model, src/mainCast.ts) */
export function getAvatarSrc(role: string, agentId?: string, base?: string | null): string {
  const charBase = base ?? ROLE_TO_CHAR[role] ?? 'employee-3'
  // Why: avatars in chat use agent.id when available so Office casting stays consistent
  return getSpritePath(agentId ?? `role-${role}`, role, charBase, 'front-right')
}

// Proactive message detection: agent announcements about starting/completing work
const PROACTIVE_PATTERN = /\b(starting|started|done|finished|completed|ready|working on|picking up|taking over)\b/i

export interface ChatMessage {
  /** The server's chat row id for rows it broadcast; negative for local-only lines */
  id: number
  sender: string
  senderSprite: string
  senderColor: string
  text: string
  channel: string
  timestamp: string
  isSystem?: boolean
  reactions?: string[]
  /** Name and avatar as they were when the line was posted (the Office cast may change later) */
  displayName?: string
  avatarSrc?: string
  /** A prompt the boss typed in a terminal, or the session's Claude's thought / reply */
  tag?: 'prompt' | 'reply' | 'thought'
}

const EMOJI_PICKER = ['👍', '👎', '😊', '🎉', '😡', '🔥', '💯']

// Why not translated: the channel is an identifier (App.tsx posts to it), like a Slack channel name
const CHANNEL = 'office-general'
// Why not translated: the commands are typed as written, in any language
const SLASH_COMMANDS = ['/status', '/agents', '/recap', '/help', '/incident', '/all-clear']

// The server's prompt-logging level (GET /settings). The chat header only
// shows the level; it is changed in the Settings panel (the gear in the title
// bar, UI token) or from a terminal with the office token. Absent until the
// route exists.
const SETTINGS_URL = `${officeHttpBase()}/settings`
// Why a function, not a table: built when shown, so it follows the language
function logPromptsWhat(level: string): string {
  switch (level) {
    case 'off': return t('ui.chat.logPrompts.off')
    case 'summary': return t('ui.chat.logPrompts.summary')
    case 'full': return t('ui.chat.logPrompts.full')
    default: return t('ui.chat.logPrompts.unknown')
  }
}
function logPromptsHint(level: string): string {
  return [
    // Why the level as a value: it is the setting's own word (off / summary / full), which stays English
    t('ui.chat.logPrompts.hint', { level, what: logPromptsWhat(level) }),
    t('ui.chat.logPrompts.where', { file: '~/.agent-office/settings.json' }),
    `curl -X POST ${SETTINGS_URL} -H "Authorization: Bearer $(cat ~/.agent-office/auth-token)" -H 'Content-Type: application/json' -d '{"logPrompts":"${level === 'off' ? 'summary' : 'off'}"}'`,
  ].join('\n')
}

interface SlackChatProps {
  messages: ChatMessage[]
  muted: boolean
  volume: number
  onToggleMute: () => void
  onVolumeChange: (v: number) => void
  onSendMessage?: (text: string) => void
  onReaction?: (messageId: number, reactions: string[]) => void
  /** For video mode: auto-type text into the input box */
  autoTypeText?: string
  dayPhase: string
  /** Role/name currently typing — shows animated dots below the message list */
  typingUser?: string | null
  /** ID of the last message seen by the assistant — renders a tiny seen avatar */
  lastSeenId?: number | null
  /** The page has no office token: the "Answer here" toggle is hidden (the server would refuse it) */
  readOnly?: boolean
  /**
   * Session names `@<name> <prompt>` queues a prompt for (server/prompt-queue.js),
   * offered as the input starts with `@`; absent where the server would refuse one
   */
  mentions?: string[]
}

// Cap the list so typing more of a name narrows the choices.
const MAX_MENTION_HINTS = 6

/** The session names an input still being typed as `@<prefix>` could complete to. */
export function mentionHints(input: string, mentions: string[] | undefined): string[] {
  const m = /^@(\S*)$/.exec(input)
  if (!m || !mentions?.length) return []
  const prefix = m[1].toLowerCase()
  return mentions.filter(name => name.startsWith(prefix)).slice(0, MAX_MENTION_HINTS)
}

/** Slash commands an input still being typed as `/prefix` could complete to. */
export function slashCommandHints(input: string): string[] {
  const match = /^\/(\S*)$/.exec(input)
  if (!match) return []
  const prefix = input.toLowerCase()
  const matches = SLASH_COMMANDS.filter(command => command.startsWith(prefix))
  return matches.length === 1 && matches[0] === prefix ? [] : matches
}

export function chatHintIndex(index: number, count: number, key: 'ArrowUp' | 'ArrowDown' | 'reset'): number {
  if (count === 0 || key === 'reset') return 0
  return (index + (key === 'ArrowUp' ? -1 : 1) + count) % count
}

const SlackChat: React.FC<SlackChatProps> = ({ messages, muted, volume, onToggleMute, onVolumeChange, onSendMessage, onReaction, autoTypeText, dayPhase, typingUser, lastSeenId, readOnly = false, mentions }) => {
  const tr = useT()
  useSeasonArt() // Why: re-render when a seasonal room or avatar file turns out to exist
  const bodyRef = useRef<HTMLDivElement>(null)
  const [inputText, setInputText] = useState('')
  const [hintsDismissed, setHintsDismissed] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)
  const hintListId = useId()
  const isMention = inputText.startsWith('@')
  const names = isMention ? mentionHints(inputText, mentions) : slashCommandHints(inputText)
  const hints = hintsDismissed ? [] : names
  const hintKey = JSON.stringify([inputText, hints])
  const [selection, setSelection] = useState({ key: hintKey, index: 0 })
  let activeIndex = selection.index
  if (selection.key !== hintKey) {
    activeIndex = chatHintIndex(selection.index, hints.length, 'reset')
    setSelection({ key: hintKey, index: activeIndex })
  }
  const hintsOpen = hints.length > 0
  const hintId = (index: number) => `${hintListId}-${index}`
  const completeHint = (hint: string) => {
    setInputText(isMention ? `@${hint} ` : hint)
    setHintsDismissed(true)
    inputRef.current?.focus()
  }
  const [emojiPickerMsgId, setEmojiPickerMsgId] = useState<number | null>(null)
  const pickerRef = useRef<HTMLDivElement>(null)
  const onSendRef = useRef(onSendMessage)
  onSendRef.current = onSendMessage

  // Close emoji picker on click outside
  useEffect(() => {
    if (emojiPickerMsgId === null) return
    const handler = (e: MouseEvent) => {
      if (pickerRef.current && !pickerRef.current.contains(e.target as Node)) {
        setEmojiPickerMsgId(null)
      }
    }
    document.addEventListener('mousedown', handler)
    return () => document.removeEventListener('mousedown', handler)
  }, [emojiPickerMsgId])

  const handleReaction = useCallback((msg: ChatMessage, emoji: string) => {
    const existing = msg.reactions || []
    const updated = existing.includes(emoji)
      ? existing.filter(r => r !== emoji)
      : [...existing, emoji]
    onReaction?.(msg.id, updated)
    setEmojiPickerMsgId(null)
  }, [onReaction])

  // The server settings the header shows (src/serverSettings.ts), shared
  // with the Settings panel so a change in either shows in both: the
  // prompt-logging level (shown only), whether permission dialogs may be
  // answered here (UI token), the OS notification on a permission wait and
  // the AI chat monitor's pause.
  const { logPrompts, answerPermissions: answerHere, notifyPermissions: notifyHere, aiPaused } = useServerSettings()
  const cronPaused = aiPaused === true

  const toggleAnswerHere = useCallback(() => {
    if (answerHere === null) return
    void setAnswerPermissions(!answerHere)
  }, [answerHere])

  // An OS notification when a permission wait starts (notifyPermissions)
  const toggleNotify = useCallback(() => {
    if (notifyHere === null) return
    void setNotifyPermissions(!notifyHere)
  }, [notifyHere])

  const toggleCron = useCallback(() => {
    void setAiPaused(!cronPaused)
  }, [cronPaused])

  // Auto-type effect for video mode
  useEffect(() => {
    if (!autoTypeText) {
      setInputText('')
      return
    }
    setInputText('')
    let i = 0
    const interval = setInterval(() => {
      i++
      if (i <= autoTypeText.length) {
        setInputText(autoTypeText.slice(0, i))
      } else {
        clearInterval(interval)
        // Auto-send after typing finishes
        setTimeout(() => {
          onSendRef.current?.(autoTypeText)
          setInputText('')
        }, 400)
      }
    }, 50 + Math.random() * 30) // slightly random typing speed
    return () => clearInterval(interval)
  }, [autoTypeText])

  useEffect(() => {
    if (bodyRef.current) {
      bodyRef.current.scrollTo({ top: bodyRef.current.scrollHeight, behavior: 'smooth' })
    }
  }, [messages, typingUser])

  const displayed = messages.slice(-12)
  const onlineCount = new Set(messages.slice(-20).filter(m => !m.isSystem).map(m => m.sender)).size

  return (
    <div className="slack-panel">
      <div className="slack-header">
        <div className="slack-channel-icon">#</div>
        <span className="slack-channel-name" title={CHANNEL}>{CHANNEL}</span>
        <div className="slack-header-right">
          <div className="slack-online-dot" />
          <span className="slack-online-count">{onlineCount}</span>
          <div
            className={`slack-cron-toggle ${cronPaused ? 'paused' : 'active'}`}
            onClick={toggleCron}
            title={cronPaused ? tr('ui.chat.aiPausedTitle') : tr('ui.chat.aiActiveTitle')}
          >
            <div className="slack-cron-track">
              <div className="slack-cron-thumb" />
            </div>
            <span className="slack-cron-label">{cronPaused ? tr('ui.chat.aiOff') : tr('ui.chat.aiOn')}</span>
          </div>
          <button className="slack-mute-btn" onClick={onToggleMute}>
            {muted ? '🔇' : volume < 0.4 ? '🔈' : '🔊'}
          </button>
          <input
            type="range"
            min="0"
            max="100"
            value={Math.round(volume * 100)}
            onChange={e => onVolumeChange(Number(e.target.value) / 100)}
            className="slack-volume-slider"
            title={tr('ui.chat.volume', { percent: Math.round(volume * 100) })}
          />
        </div>
      </div>

      {/* The settings pills sit on their own row: with the AI toggle,
          mute and volume they no longer fit the 300 px panel, and the
          overflow made the whole window scroll sideways */}
      {(logPrompts || (!readOnly && (answerHere !== null || notifyHere !== null))) && (
        <div className="slack-settings-row">
          {logPrompts && (
            <span className={`slack-logprompts ${logPrompts}`} title={logPromptsHint(logPrompts)} data-testid="log-prompts">
              {tr('ui.chat.logPrompts.pill', { level: logPrompts })}
            </span>
          )}
          {!readOnly && answerHere !== null && (
            <span
              className={`slack-answer-toggle ${answerHere ? 'on' : 'off'}`}
              onClick={toggleAnswerHere}
              title={answerHere ? tr('ui.chat.answerOnTitle') : tr('ui.chat.answerOffTitle')}
              data-testid="answer-permissions"
            >
              {tr('ui.chat.answerHere', { state: answerHere ? tr('ui.chat.on') : tr('ui.chat.off') })}
            </span>
          )}
          {!readOnly && notifyHere !== null && (
            <span
              className={`slack-answer-toggle slack-notify-toggle ${notifyHere ? 'on' : 'off'}`}
              onClick={toggleNotify}
              title={notifyHere ? tr('ui.chat.notifyOnTitle') : tr('ui.chat.notifyOffTitle')}
              data-testid="notify-permissions"
            >
              {tr('ui.chat.notify', { state: notifyHere ? tr('ui.chat.on') : tr('ui.chat.off') })}
            </span>
          )}
        </div>
      )}

      <IncidentBadge />

      <div className="slack-body" ref={bodyRef}>
        {displayed.map((msg) => {
          const isProactive = !msg.isSystem && PROACTIVE_PATTERN.test(msg.text)
          return (
            <React.Fragment key={msg.id}>
              <div
                className={`slack-msg${msg.isSystem ? ' slack-msg-system' : ''}${isProactive ? ' slack-msg-proactive' : ''}${msg.tag ? ` slack-msg-${msg.tag}` : ''}`}
                onDoubleClick={() => !msg.isSystem && setEmojiPickerMsgId(prev => prev === msg.id ? null : msg.id)}
              >
                {!msg.isSystem && (
                  <div className="slack-avatar" style={{ border: `2px solid ${msg.senderColor}`, boxShadow: `0 0 6px ${msg.senderColor}40` }}>
                    <img
                      src={msg.avatarSrc ?? getAvatarSrc(msg.senderSprite)}
                      alt={msg.sender}
                      className="slack-avatar-img"
                      onError={(e) => {
                        (e.target as HTMLImageElement).style.display = 'none'
                      }}
                    />
                    <div
                      className="slack-avatar-fallback"
                      style={{ background: msg.senderColor }}
                    />
                  </div>
                )}
                <div className="slack-msg-content">
                  {!msg.isSystem && (
                    <div className="slack-msg-header">
                      <span className="slack-sender" style={{ color: msg.senderColor }}>
                        {msg.displayName ?? msg.sender}
                      </span>
                      {msg.tag && <span className={`slack-tag ${msg.tag}`}>{msg.tag === 'prompt' ? tr('ui.chat.tag.prompt') : msg.tag === 'thought' ? tr('ui.chat.tag.thought') : tr('ui.chat.tag.reply')}</span>}
                      <span className="slack-time">{msg.timestamp}</span>
                    </div>
                  )}
                  <div className={`slack-msg-text${msg.isSystem ? ' slack-system-text' : ''}${msg.tag === 'thought' ? ' slack-thought-text' : ''}`}>
                    {msg.text}
                  </div>
                  {msg.reactions && msg.reactions.length > 0 && (
                    <div className="slack-reactions">
                      {msg.reactions.map((r, i) => (
                        <span
                          key={i}
                          className="slack-reaction"
                          onClick={() => handleReaction(msg, r)}
                          title={tr('ui.chat.removeReaction')}
                        >{r}</span>
                      ))}
                    </div>
                  )}
                  {emojiPickerMsgId === msg.id && (
                    <div className="slack-emoji-picker" ref={pickerRef}>
                      {EMOJI_PICKER.map(emoji => (
                        <button
                          key={emoji}
                          className={`slack-emoji-btn${msg.reactions?.includes(emoji) ? ' active' : ''}`}
                          onClick={() => handleReaction(msg, emoji)}
                        >{emoji}</button>
                      ))}
                    </div>
                  )}
                </div>
              </div>
              {lastSeenId != null && msg.id === lastSeenId && (
                <div className="slack-seen-row">
                  <span className="slack-seen-label">{tr('ui.chat.seen')}</span>
                  <img src={getAvatarSrc('assistant')} className="slack-seen-avatar" alt={tr('ui.chat.seenAlt')} />
                </div>
              )}
            </React.Fragment>
          )
        })}
        {typingUser && (
          <div className="slack-msg slack-typing-row">
            <div className="slack-avatar" style={{ border: '2px solid #cc785c', boxShadow: '0 0 6px #cc785c40' }}>
              <img src={getAvatarSrc('assistant')} alt={tr('ui.chat.typingAlt')} className="slack-avatar-img" />
            </div>
            <div className="slack-msg-content">
              <div className="slack-typing-label">{tr('ui.chat.typing', { name: typingUser })}</div>
              <div className="slack-typing-dots"><span/><span/><span/></div>
            </div>
          </div>
        )}
      </div>

      <div className="slack-input-wrap">
        {hintsOpen && (
          <div id={hintListId} className="slack-slash-hint" role="listbox"
            aria-label={tr(isMention ? 'ui.chat.mentionsAria' : 'ui.chat.slashCommandsAria')}>
            {hints.map((hint, index) => (
              <span
                key={hint}
                id={hintId(index)}
                role="option"
                aria-selected={index === activeIndex}
                className="slack-slash-cmd"
                title={isMention ? tr('ui.chat.mentionTitle', { name: hint }) : undefined}
                onMouseEnter={() => setSelection({ key: hintKey, index })}
                // Why mousedown: a click would blur the input first
                onMouseDown={e => { e.preventDefault(); completeHint(hint) }}
              >{isMention ? `@${hint}` : hint}</span>
            ))}
          </div>
        )}
        <div className="slack-input-bar">
          <input
            ref={inputRef}
            type="text"
            role="combobox"
            aria-autocomplete="list"
            aria-expanded={hintsOpen}
            aria-controls={hintsOpen ? hintListId : undefined}
            aria-activedescendant={hintsOpen ? hintId(activeIndex) : undefined}
            className="slack-input-field"
            placeholder={mentions?.length
              ? tr('ui.chat.placeholderMentions', { channel: `#${CHANNEL}` })
              : tr('ui.chat.placeholder', { channel: `#${CHANNEL}` })}
            value={inputText}
            onChange={e => {
              setInputText(e.target.value)
              setHintsDismissed(false)
            }}
            onKeyDown={e => {
              if (e.nativeEvent.isComposing) return
              if (hintsOpen) {
                switch (e.key) {
                  case 'ArrowUp':
                  case 'ArrowDown': {
                    e.preventDefault()
                    const key = e.key
                    setSelection(current => ({
                      key: hintKey,
                      index: chatHintIndex(current.index, hints.length, key),
                    }))
                    return
                  }
                  case 'Enter':
                  case 'Tab':
                    e.preventDefault()
                    completeHint(hints[activeIndex])
                    return
                  case 'Escape':
                    e.preventDefault()
                    setHintsDismissed(true)
                    return
                }
              }
              if (e.key === 'Enter' && inputText.trim()) {
                const trimmed = inputText.trim()
                // Client-side slash commands — not sent to backend
                onSendMessage?.(trimmed)
                setInputText('')
              }
            }}
            onBlur={() => setHintsDismissed(true)}
          />
        </div>
      </div>
    </div>
  )
}

// Why: App re-renders every animation frame while anyone walks; the panel only
// needs to when a message, the typing indicator or a control changes
export default React.memo(SlackChat)
