import React, { useEffect, useRef, useState } from 'react'
import { hireAgent, loadHireOptions, type HireOptions } from '../hire'
import { useT } from '../i18n'
import '../styles/hire-dialog.css'

export default function HireDialog({ options, onClose, onHired, onOptionsUpdate }: {
  options: HireOptions
  onClose: () => void
  onHired: () => void
  onOptionsUpdate: (options: HireOptions) => void
}) {
  const tr = useT()
  const dialogRef = useRef<HTMLDivElement>(null)
  const onCloseRef = useRef(onClose)
  const onOptionsUpdateRef = useRef(onOptionsUpdate)
  const pollStartedAtRef = useRef<{ worklaneId: string; at: number } | null>(null)
  const [agentID, setAgentID] = useState(options.agents[0]?.id ?? '')
  const [modelID, setModelID] = useState(options.agents[0]?.models[0]?.id ?? 'default')
  const initialModel = options.agents[0]?.models[0]
  const [effort, setEffort] = useState(initialModel?.efforts?.includes('default') ? 'default' : initialModel?.defaultEffort ?? initialModel?.efforts?.[0] ?? '')
  const [roleID, setRoleID] = useState(options.roles.find(role => role.id === 'developer')?.id ?? options.roles[0]?.id ?? '')
  const [task, setTask] = useState('')
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(busy)
  const [error, setError] = useState('')

  const selectedAgent = options.agents.find(agent => agent.id === agentID) ?? options.agents[0]
  const selectedAgentID = selectedAgent?.id ?? ''
  const selectedModels = selectedAgent?.models ?? []
  const modelChoices = selectedModels
  const selectedModel = modelChoices.find(model => model.id === modelID) ?? modelChoices[0]
  const selectedModelID = selectedModel?.id ?? 'default'
  const effortChoices = selectedModel?.efforts ?? []

  const defaultEffort = (model: HireOptions['agents'][number]['models'][number] | undefined) =>
    model?.efforts?.includes('default') ? 'default' : model?.defaultEffort || model?.efforts?.[0] || ''
  const selectedEffort = effortChoices.includes(effort) ? effort : defaultEffort(selectedModel)
  const selectedRoleID = options.roles.some(role => role.id === roleID)
    ? roleID
    : options.roles.find(role => role.id === 'developer')?.id ?? options.roles[0]?.id ?? ''

  onCloseRef.current = onClose
  onOptionsUpdateRef.current = onOptionsUpdate
  busyRef.current = busy

  useEffect(() => {
    const nextAgent = options.agents.find(agent => agent.id === agentID) ?? options.agents[0]
    if (nextAgent?.id !== agentID) setAgentID(nextAgent?.id ?? '')
    const nextModel = nextAgent?.models.find(model => model.id === modelID) ?? nextAgent?.models[0]
    if ((nextModel?.id ?? 'default') !== modelID) setModelID(nextModel?.id ?? 'default')
    const nextEffort = nextModel?.efforts?.includes(effort) ? effort : defaultEffort(nextModel)
    if (nextEffort !== effort) setEffort(nextEffort)
    const nextRole = options.roles.find(role => role.id === roleID)
      ?? options.roles.find(role => role.id === 'developer')
      ?? options.roles[0]
    if ((nextRole?.id ?? '') !== roleID) setRoleID(nextRole?.id ?? '')
  }, [options])

  useEffect(() => {
    const worklaneId = options.worklaneId
    if (!options.modelsRefreshing || !worklaneId) {
      pollStartedAtRef.current = null
      return
    }
    if (pollStartedAtRef.current?.worklaneId !== worklaneId) {
      pollStartedAtRef.current = { worklaneId, at: Date.now() }
    }
    const deadline = pollStartedAtRef.current.at + 12_000
    let active = true
    let timer: number | undefined
    let controller: AbortController | undefined
    const poll = async () => {
      const remaining = deadline - Date.now()
      if (!active || remaining <= 0) return
      controller = new AbortController()
      try {
        const fresh = await loadHireOptions(worklaneId, controller.signal)
        if (!active || controller.signal.aborted) return
        if (fresh.worklaneId === worklaneId) {
          onOptionsUpdateRef.current(fresh)
          if (!fresh.modelsRefreshing) {
            pollStartedAtRef.current = null
            return
          }
        }
      } catch {
        // A transient refresh poll failure leaves the open dialog intact.
      }
      const nextDelay = Math.min(1500, deadline - Date.now())
      if (active && nextDelay > 0) timer = window.setTimeout(() => { void poll() }, nextDelay)
    }
    timer = window.setTimeout(() => { void poll() }, Math.min(1500, deadline - Date.now()))
    return () => {
      active = false
      if (timer !== undefined) window.clearTimeout(timer)
      controller?.abort()
    }
  }, [options.modelsRefreshing, options.worklaneId])

  useEffect(() => {
    dialogRef.current?.querySelector<HTMLElement>('select')?.focus()
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !busyRef.current) onCloseRef.current()
    }
    const onDown = (event: MouseEvent) => {
      if (!dialogRef.current?.contains(event.target as Node) && !busyRef.current) onCloseRef.current()
    }
    document.addEventListener('keydown', onKey)
    document.addEventListener('mousedown', onDown)
    return () => {
      document.removeEventListener('keydown', onKey)
      document.removeEventListener('mousedown', onDown)
    }
  }, [])

  const changeAgent = (id: string) => {
    setAgentID(id)
    const next = options.agents.find(agent => agent.id === id)
    const nextModel = next?.models[0]
    setModelID(nextModel?.id ?? 'default')
    setEffort(defaultEffort(nextModel))
  }

  const changeModel = (id: string) => {
    setModelID(id)
    setEffort(defaultEffort(selectedModels.find(model => model.id === id)))
  }

  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    if (!selectedAgent || !selectedRoleID || busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError('')
    try {
      if (!options.worklaneId) throw new Error('worklane-closed')
      await hireAgent({ agent: selectedAgent.id, model: selectedModelID, effort: selectedEffort, role: selectedRoleID, task, worklaneId: options.worklaneId })
      onHired()
    } catch (err) {
      const reason = err instanceof Error ? err.message : 'launch-failed'
      setError(tr(`ui.hire.errors.${reason}`) === `ui.hire.errors.${reason}` ? tr('ui.hire.errors.generic') : tr(`ui.hire.errors.${reason}`))
      busyRef.current = false
      setBusy(false)
    }
  }

  const shortcutHint = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
    ? tr('ui.hire.shortcutMac')
    : tr('ui.hire.shortcutOther')

  return (
    <div className="hire-dialog office-popover" role="dialog" aria-modal="false" aria-labelledby="hire-title" ref={dialogRef} data-testid="hire-dialog">
      <div className="op-head">
        <span id="hire-title" className="op-title">{tr('ui.hire.title')}</span>
        <button type="button" className="hire-close op-close" aria-label={tr('ui.hire.close')} onClick={onClose} disabled={busy}>×</button>
      </div>
      <form onSubmit={submit}>
        <section className="sp-section hire-location" aria-label={tr('ui.hire.section.room')}>
          <div className="sp-section-title">{tr('ui.hire.section.room')}</div>
          <div className="sp-row">
            <span className="sp-label">{tr('ui.hire.room')}</span>
            <span className="sp-note hire-room-note" title={options.room}>{options.room || '—'}</span>
          </div>
          <div className="sp-row">
            <span className="sp-label">{tr('ui.hire.folder')}</span>
            <code className="hire-folder-code" title={options.cwd}>{options.cwd || '—'}</code>
          </div>
        </section>
        <section className="sp-section" aria-label={tr('ui.hire.section.agent')}>
          <div className="sp-section-title">{tr('ui.hire.section.agent')}</div>
          <label className="sp-row">
            <span className="sp-label">{tr('ui.hire.agent')}</span>
            <select className="sp-select" value={selectedAgentID} onChange={event => changeAgent(event.target.value)} required>
              {options.agents.map(agent => <option key={agent.id} value={agent.id}>{agent.name}</option>)}
            </select>
          </label>
          <label className="sp-row">
            <span className="sp-label">{tr('ui.hire.model')}</span>
            <select className="sp-select hire-model-select" value={selectedModelID} onChange={event => changeModel(event.target.value)} required>
              {modelChoices.map(model => <option key={model.id} value={model.id}>{model.name}</option>)}
            </select>
          </label>
          {effortChoices.length > 0 && <label className="sp-row">
            <span className="sp-label">{tr('ui.hire.reasoning')}</span>
            <select className="sp-select" value={selectedEffort} onChange={event => setEffort(event.target.value)} required>
              {effortChoices.map(level => <option key={level} value={level}>
                {level === 'default'
                  ? (selectedModel?.defaultEffort && selectedModel.defaultEffort !== 'default'
                    ? tr('ui.hire.reasoningDefaultWithLevel').replace('{level}', selectedModel.defaultEffort)
                    : tr('ui.hire.reasoningDefault'))
                  : level}
              </option>)}
            </select>
          </label>}
          <label className="sp-row">
            <span className="sp-label">{tr('ui.hire.role')}</span>
            <select className="sp-select" value={selectedRoleID} onChange={event => setRoleID(event.target.value)} required>
              {options.roles.map(role => <option key={role.id} value={role.id}>{role.name}</option>)}
            </select>
          </label>
          <label className="hire-task">
            <span className="sp-label">{tr('ui.hire.task')}</span>
            <textarea
              className="hire-task-input"
              value={task}
              onChange={event => setTask(event.target.value)}
              onKeyDown={event => {
                if (event.key !== 'Enter' || event.nativeEvent.isComposing || !(event.metaKey || event.ctrlKey)) return
                event.preventDefault()
                if (!busyRef.current) event.currentTarget.form?.requestSubmit()
              }}
              maxLength={4000}
              rows={3}
              placeholder={tr('ui.hire.taskHint')}
            />
          </label>
        </section>
        {error && <p className="hire-error" role="alert">{error}</p>}
        <footer className="hire-actions">
          <button type="button" onClick={onClose} disabled={busy}>{tr('ui.hire.cancel')}</button>
          <button type="submit" className="on" disabled={busy || !selectedAgent || !roleID}>
            {busy ? tr('ui.hire.starting') : <>{tr('ui.hire.submit')}<kbd className="hire-shortcut" aria-hidden="true">{shortcutHint}</kbd></>}
          </button>
        </footer>
      </form>
    </div>
  )
}
