package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alexpalyan/agent-office/internal/agy"
	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/perms"
	"github.com/alexpalyan/agent-office/internal/transcript"
)

const (
	DefaultStaleMinutes = 120
	MaxActivityItems    = 40
	MaxTextLen          = 2000
	DefaultLogSummary   = 200
	PermissionRaceMs    = 1000
)

var KnownEventTypes = map[string]bool{
	"agent_spawned":            true,
	"agent_working":            true,
	"agent_completed":          true,
	"agent_linked":             true,
	"agent_started":            true,
	"mcp_call":                 true,
	"mcp_done":                 true,
	"session_started":          true,
	"session_ended":            true,
	"session_prompt":           true,
	"session_thought":          true,
	"session_turn_end":         true,
	"session_needs_you":        true,
	"session_tool_done":        true,
	"session_error":            true,
	"session_compact":          true,
	"session_cwd":              true,
	"session_model":            true,
	"task_created":             true,
	"task_completed":           true,
	"session_elicitation_done": true,
	"teammate_idle":            true,
	"signal":                   true,
}

// Settings holds runtime office settings.
type Settings struct {
	LogPrompts        string  `json:"logPrompts"`
	AnswerPermissions bool    `json:"answerPermissions"`
	NotifyPermissions bool    `json:"notifyPermissions"`
	Language          *string `json:"language"`
}

// NeedsYou describes why a session's main agent is waiting for the user.
type NeedsYou struct {
	Kind             string      `json:"kind"`
	ToolName         string      `json:"toolName,omitempty"`
	Summary          string      `json:"summary,omitempty"`
	Message          string      `json:"message,omitempty"`
	NotificationType string      `json:"notificationType,omitempty"`
	AgentID          string      `json:"agentId,omitempty"`
	CallKey          string      `json:"callKey,omitempty"`
	Since            int64       `json:"since"`
	ScreenMenu       *ScreenMenu `json:"screenMenu,omitempty"`
}

type ScreenMenu struct {
	Kind     string             `json:"kind"`
	Question string             `json:"question"`
	Options  []ScreenMenuOption `json:"options"`
}
type ScreenMenuOption struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Shortcut string `json:"shortcut,omitempty"`
	Safe     bool   `json:"safe"`
	Selected bool   `json:"selected,omitempty"`
}

// SessionError describes an API/turn error on a session.
type SessionError struct {
	Error  string `json:"error"`
	Detail string `json:"detail,omitempty"`
	At     int64  `json:"at"`
}

// SessionMain holds the state of a session's primary agent.
type SessionMain struct {
	State             string                     `json:"state"`
	LastPrompt        string                     `json:"lastPrompt,omitempty"`
	LastReply         string                     `json:"lastReply,omitempty"`
	LastStatus        string                     `json:"lastStatus,omitempty"`
	LastTool          string                     `json:"lastTool,omitempty"`
	NeedsYou          *NeedsYou                  `json:"needsYou,omitempty"`
	AsyncQuestions    []transcript.AsyncQuestion `json:"asyncQuestions,omitempty"`
	Error             *SessionError              `json:"error,omitempty"`
	UpdatedAt         int64                      `json:"updatedAt"`
	LastPromptAt      int64                      `json:"lastPromptAt,omitempty"`
	LastTurnEndAt     int64                      `json:"lastTurnEndAt,omitempty"`
	LastInterruptedAt int64                      `json:"-"`
}

// Session represents one AI CLI session in the office.
type Session struct {
	ID                       string         `json:"id"`
	WorklaneID               string         `json:"worklaneId,omitempty"`
	Hooked                   bool           `json:"hooked"`
	Project                  string         `json:"project,omitempty"`
	CWD                      string         `json:"cwd,omitempty"`
	Source                   string         `json:"source,omitempty"`
	State                    string         `json:"state"` // "active" | "ended"
	Model                    string         `json:"model,omitempty"`
	Title                    string         `json:"title,omitempty"`
	Client                   string         `json:"client,omitempty"`
	Origin                   string         `json:"origin,omitempty"`
	Controllable             bool           `json:"controllable,omitempty"`
	OfficeHired              bool           `json:"officeHired,omitempty"`
	Stoppable                bool           `json:"stoppable"`
	ModControlUntil          int64          `json:"-"`
	TranscriptPath           string         `json:"transcriptPath,omitempty"`
	StartedAt                int64          `json:"startedAt"`
	LastActivityAt           int64          `json:"lastActivityAt"`
	EndedAt                  int64          `json:"endedAt,omitempty"`
	Reason                   string         `json:"reason,omitempty"`
	Registry                 *RegistryEntry `json:"registry,omitempty"`
	Main                     SessionMain    `json:"main"`
	Mention                  string         `json:"mention,omitempty"`
	AgentCount               int            `json:"agentCount"`
	WorkingCount             int            `json:"workingCount"`
	HookPID                  int            `json:"-"`
	HookPIDStartMs           int64          `json:"-"`
	transcriptModelCheckedAt int64          `json:"-"`
	transcriptStats          *transcript.ClaudeStatsCache
}

// Agent represents a spawned subagent or MCP transient in the office.
type Agent struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Role             string `json:"role"`
	Task             string `json:"task,omitempty"`
	Status           string `json:"status,omitempty"`
	LastStatus       string `json:"lastStatus,omitempty"`
	Result           string `json:"result,omitempty"`
	State            string `json:"state"` // "working" | "completed"
	SessionID        string `json:"sessionId,omitempty"`
	Origin           string `json:"origin,omitempty"`
	ParentID         string `json:"parentId,omitempty"`
	ParentSubagentID string `json:"parentSubagentId,omitempty"`
	SubagentID       string `json:"subagentId,omitempty"`
	AgentType        string `json:"agentType,omitempty"`
	Project          string `json:"project,omitempty"`
	Server           string `json:"server,omitempty"`
	Tool             string `json:"tool,omitempty"`
	Failed           bool   `json:"failed,omitempty"`
	Denied           bool   `json:"denied,omitempty"`
	Tokens           *int64 `json:"tokens,omitempty"`
	DurationMs       *int64 `json:"durationMs,omitempty"`
	ToolUses         *int64 `json:"toolUses,omitempty"`
	Model            string `json:"model,omitempty"`
	TranscriptPath   string `json:"-"`
	SpawnedAt        int64  `json:"spawnedAt"`
	LastActivityAt   int64  `json:"lastActivityAt"`
	CompletedAt      int64  `json:"completedAt,omitempty"`
	Unread           int    `json:"unread,omitempty"`
	transcriptStats  *transcript.ClaudeStatsCache
}

// ActivityEntry is a timestamped status line for the agent inspector card.
type ActivityEntry struct {
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	At     int64  `json:"at"`
	Tool   string `json:"tool,omitempty"`
	Failed bool   `json:"failed,omitempty"`
}

type agyOpenStep struct {
	step    int
	tool    string
	summary string
	at      int64
}

// Office coordinates sessions, agents, signals, status, recap, and broadcasts.
type Office struct {
	mu                   sync.Mutex
	homeDir              string
	transcriptRoots      []string
	sessions             map[string]*Session
	agents               map[string]*Agent
	subagentMap          map[string]string // subagentId -> officeAgentId
	agyOpenSteps         map[string]agyOpenStep
	activity             map[string][]ActivityEntry
	toolCounts           map[string]map[string]int
	agentSeq             int64
	staleAfter           time.Duration
	settings             Settings
	broadcast            func(any)
	i18n                 *i18n.Store
	Signals              *SignalStore
	Status               *StatusStore
	Recap                *Recap
	Health               *Health
	Registry             RegistrySource
	Tasks                TasksSource
	Transcript           transcript.Source
	RemoteTranscript     func(origin, sessionID, client string) []transcript.Entry
	RemoteAsyncQuestions func(origin, sessionID, client, transcriptPath string, sinceAtMs int64) []transcript.AsyncQuestion
	WorklaneFor          func(sessionID string) string
	companionBoards      map[string]TaskBoard
	localControllable    map[string]bool
	remoteControllable   map[string]map[string]bool
	Perms                *perms.Store
	Notifier             *perms.Notifier
	ChatDB               *chat.DB
	PromptQueue          *chat.PromptQueue
}

// NewOffice creates the central Office state coordinator.
func NewOffice(
	staleMinutes int,
	i18nStore *i18n.Store,
	recap *Recap,
	broadcast func(any),
) *Office {
	if staleMinutes <= 0 {
		staleMinutes = DefaultStaleMinutes
	}
	o := &Office{
		sessions:     make(map[string]*Session),
		agents:       make(map[string]*Agent),
		subagentMap:  make(map[string]string),
		agyOpenSteps: make(map[string]agyOpenStep),
		activity:     make(map[string][]ActivityEntry),
		toolCounts:   make(map[string]map[string]int),
		staleAfter:   time.Duration(staleMinutes) * time.Minute,
		settings: Settings{
			LogPrompts:        "summary",
			AnswerPermissions: true,
			NotifyPermissions: true,
		},
		broadcast:          broadcast,
		i18n:               i18nStore,
		Signals:            NewSignalStore(),
		Recap:              recap,
		Transcript:         transcript.LocalSource{},
		companionBoards:    make(map[string]TaskBoard),
		localControllable:  make(map[string]bool),
		remoteControllable: make(map[string]map[string]bool),
		Perms:              perms.NewStore(broadcast),
	}
	o.Status = NewStatusStore(func(sessionID string, cost float64) {
		if o.Recap != nil {
			o.Recap.Cost(sessionID, cost)
		}
	})
	o.Notifier = perms.NewNotifier(
		i18nStore,
		nil,
		func() bool {
			o.mu.Lock()
			defer o.mu.Unlock()
			return o.settings.NotifyPermissions
		},
		func(id string) bool {
			rec, ok := o.Perms.Get(id)
			return ok && rec.Status == "pending"
		},
	)
	return o
}

// ValidateEvent checks an incoming POST /event payload.
func ValidateEvent(body map[string]any) string {
	if body == nil {
		return "Missing body"
	}
	typ, _ := body["type"].(string)
	if typ == "" {
		return "Missing event type"
	}
	if !KnownEventTypes[typ] {
		return "Unknown event type: " + typ
	}
	if rawSigs, exists := body["signals"]; exists && rawSigs != nil {
		arr, ok := rawSigs.([]any)
		if !ok {
			return "signals must be an array"
		}
		if len(arr) > MaxSignalsPerEvent {
			return fmt.Sprintf("At most %d signals per event", MaxSignalsPerEvent)
		}
	}
	if typ == "signal" {
		if len(SanitiseSignals(toMapSlice(body["signals"]))) == 0 {
			return "A signal event needs at least one known signal"
		}
	}
	return ""
}

// IngestEvent processes a validated event (from POST /event or POST /hook/:tool),
// updates office state, broadcasts WS events, and returns the primary response fields.
func (o *Office) IngestEvent(body map[string]any) (map[string]any, string) {
	if errMsg := ValidateEvent(body); errMsg != "" {
		return nil, errMsg
	}

	nowMs := time.Now().UnixMilli()
	typ, _ := body["type"].(string)
	sid := clampStr(body["sessionId"], 120)
	reqOrigin := clampStr(body["origin"], 40)
	sigs := SanitiseSignals(toMapSlice(body["signals"]))

	o.mu.Lock()
	var sess *Session
	if sid != "" && typ != "session_ended" {
		sess = o.touchSessionLocked(body, nowMs)
	} else if sid != "" {
		sess = o.sessions[sid]
	}
	if sess != nil && reqOrigin != "" && sess.Origin != reqOrigin {
		o.mu.Unlock()
		return map[string]any{"ok": true}, ""
	}

	var outEvent map[string]any
	var extraResp = map[string]any{"ok": true}
	var releaseReason string
	var releaseFilter func(perms.PermissionRecord) bool
	var markInteractive bool
	var droppedCount int
	var droppedName string
	var queueErr error

	switch typ {
	case "session_started":
		if sid != "" {
			s := o.sessions[sid]
			if s == nil {
				s = o.createSessionLocked(sid, body, nowMs)
			} else {
				s.State = "active"
				s.EndedAt = 0
				s.Reason = ""
				s.Hooked = true
				s.WorklaneID = o.worklaneForSessionLocked(sid, body)
				if src := clampStr(body["source"], 40); src != "" {
					s.Source = src
				}
				if m := clampStr(body["model"], 80); m != "" {
					s.Model = m
				}
				if t := clampStr(body["title"], 200); t != "" {
					s.Title = t
				}
				s.LastActivityAt = nowMs
			}
			outEvent = o.sessionEventLocked(s, "session_started", nowMs)
			if o.Recap != nil {
				o.Recap.Note("session", sid)
			}
		}

	case "session_ended":
		if sid != "" {
			delete(o.agyOpenSteps, sid)
		}
		if sess != nil {
			reason := clampStr(body["reason"], 40)
			if reason == "" {
				reason = "other"
			}
			o.endSessionLocked(sess, reason, nowMs)
			releaseReason = "session ended"
			if o.PromptQueue != nil {
				droppedCount, queueErr = o.PromptQueue.Drop(sess.ID)
				if droppedCount > 0 {
					droppedName = o.mentionNameForSession(sess)
				}
			}
			outEvent = o.sessionEventLocked(sess, "session_ended", nowMs)
		} else if sid != "" {
			outEvent = map[string]any{
				"type":      "session_ended",
				"sessionId": sid,
				"reason":    clampStr(body["reason"], 40),
				"timestamp": nowMs,
			}
		}

	case "session_prompt":
		if sess != nil {
			text := o.trimPromptText(clampStr(body["text"], MaxTextLen))
			sess.Main.State = "working"
			if text != "" {
				sess.Main.LastPrompt = text
			}
			promptAt := nowMs
			if promptAt <= sess.Main.LastInterruptedAt {
				promptAt = sess.Main.LastInterruptedAt + 1
			}
			sess.Main.LastPromptAt = promptAt
			sess.Main.NeedsYou = nil
			sess.Main.Error = nil
			sess.Main.UpdatedAt = nowMs
			if body["isWakeup"] == true {
				releaseReason = "woken by a background task"
			} else {
				releaseReason = "new prompt"
			}
			o.recordActivityLocked("main:"+sess.ID, "prompt", text, nowMs)
			outEvent = map[string]any{
				"type":      "session_prompt",
				"sessionId": sess.ID,
				"text":      text,
				"main":      sess.Main,
				"timestamp": nowMs,
			}
			if o.Recap != nil {
				o.Recap.Note("session", sess.ID)
			}
		}

	case "session_thought":
		if sess != nil {
			text := clampStr(body["text"], MaxTextLen)
			sess.Main.UpdatedAt = nowMs
			outEvent = map[string]any{
				"type":      "session_thought",
				"sessionId": sess.ID,
				"text":      text,
				"timestamp": nowMs,
			}
		}

	case "session_turn_end":
		if sess != nil {
			delete(o.agyOpenSteps, sess.ID)
			text := o.trimPromptText(clampStr(body["text"], MaxTextLen))
			sess.Main.State = "idle"
			if text != "" {
				sess.Main.LastReply = text
			}
			sess.Main.LastTurnEndAt = nowMs
			sess.Main.NeedsYou = nil
			sess.Main.UpdatedAt = nowMs
			releaseReason = "turn ended"
			o.recordActivityLocked("main:"+sess.ID, "reply", text, nowMs)
			outEvent = map[string]any{
				"type":           "session_turn_end",
				"sessionId":      sess.ID,
				"text":           text,
				"stopHookActive": body["stopHookActive"] == true,
				"main":           sess.Main,
				"timestamp":      nowMs,
			}
		}

	case "session_needs_you":
		if sess != nil {
			ny := &NeedsYou{
				Kind:             clampStr(body["kind"], 40),
				ToolName:         clampStr(body["toolName"], 80),
				Summary:          clampStr(body["summary"], 300),
				Message:          clampStr(body["message"], 300),
				NotificationType: clampStr(body["notificationType"], 60),
				AgentID:          clampStr(body["agentId"], 120),
				CallKey:          clampStr(body["callKey"], 120),
				Since:            nowMs,
			}
			if ny.NotificationType != "" {
				markInteractive = true
			} else if ny.Kind == "permission" {
				releaseReason = "a new permission request"
			}
			sess.Main.State = "needs-you"
			sess.Main.NeedsYou = ny
			sess.Main.UpdatedAt = nowMs
			outEvent = map[string]any{
				"type":      "session_needs_you",
				"sessionId": sess.ID,
				"kind":      ny.Kind,
				"toolName":  ny.ToolName,
				"needsYou":  ny,
				"main":      sess.Main,
				"timestamp": nowMs,
			}
		}

	case "session_error":
		if sess != nil {
			delete(o.agyOpenSteps, sess.ID)
			errKind := clampStr(body["error"], 120)
			detail := clampStr(body["detail"], 400)
			sess.Main.Error = &SessionError{Error: errKind, Detail: detail, At: nowMs}
			sess.Main.State = "idle"
			sess.Main.UpdatedAt = nowMs
			releaseReason = "turn failed"
			outEvent = map[string]any{
				"type":      "session_error",
				"sessionId": sess.ID,
				"error":     errKind,
				"detail":    detail,
				"main":      sess.Main,
				"timestamp": nowMs,
			}
		}

	case "session_compact":
		if sess != nil {
			phase := clampStr(body["phase"], 16)
			trigger := clampStr(body["trigger"], 40)
			if phase == "pre" {
				sess.Main.LastStatus = "compacting"
			} else {
				sess.Main.LastStatus = ""
			}
			sess.Main.UpdatedAt = nowMs
			outEvent = map[string]any{
				"type":      "session_compact",
				"sessionId": sess.ID,
				"phase":     phase,
				"trigger":   trigger,
				"main":      sess.Main,
				"timestamp": nowMs,
			}
		}

	case "session_tool_done":
		if sess != nil {
			if sess.Client == "antigravity" {
				if stepVal, ok := toInt(body["step"]); !ok || o.agyOpenSteps[sess.ID].step == stepVal {
					delete(o.agyOpenSteps, sess.ID)
				}
			}
			sess.Main.State = "working"
			sess.Main.NeedsYou = nil
			doneTool := clampStr(body["toolName"], 80)
			doneAgent := clampStr(body["agentId"], 120)
			doneCallKey := clampStr(body["callKey"], 120)
			doneBatch := body["batch"] == true
			if doneTool != "" {
				sess.Main.LastTool = doneTool
			}
			sess.Main.UpdatedAt = nowMs
			if doneBatch {
				releaseReason = "tool batch done"
			} else if doneTool != "" {
				releaseReason = doneTool + " ran"
			} else {
				releaseReason = "tool ran"
			}
			subMapSnapshot := o.copySubagentMapLocked()
			agentsSnapshot := o.copyAgentIDsLocked()
			releaseFilter = func(p perms.PermissionRecord) bool {
				if !sameThread(p.AgentID, doneAgent, subMapSnapshot, agentsSnapshot) {
					return false
				}
				if doneBatch {
					return true
				}
				return doneTool != "" && p.ToolName == doneTool && sameCallKey(p.CallKey, doneCallKey)
			}
			outEvent = o.mainEventLocked(sess, "tool_done", nowMs)
		}

	case "session_cwd":
		if sess != nil {
			if cwd := clampStr(body["cwd"], 400); cwd != "" {
				sess.CWD = cwd
				sess.Project = projectName(clampStr(body["project"], 120), cwd)
			}
			outEvent = o.sessionEventLocked(sess, "session_cwd", nowMs)
		}

	case "session_model":
		if sess != nil {
			if m := clampStr(body["model"], 80); m != "" {
				sess.Model = m
			}
			outEvent = o.sessionEventLocked(sess, "session_model", nowMs)
		}

	case "session_elicitation_done":
		if sess != nil {
			sess.Main.State = "working"
			sess.Main.NeedsYou = nil
			sess.Main.UpdatedAt = nowMs
			outEvent = o.mainEventLocked(sess, "elicitation_done", nowMs)
		}

	case "agent_spawned":
		rawAgent, _ := body["agent"].(map[string]any)
		if rawAgent != nil {
			if rawID := clampStr(rawAgent["id"], 120); rawID != "" {
				if existing := o.agents[rawID]; existing != nil && !o.agentBelongsToOriginLocked(existing, reqOrigin) {
					break
				}
			}
			ag := o.spawnAgentLocked(rawAgent, sess, nowMs)
			extraResp["agentId"] = ag.ID
			outEvent = map[string]any{
				"type":      "agent_spawned",
				"sessionId": ag.SessionID,
				"agent":     ag,
				"timestamp": nowMs,
			}
			if o.Recap != nil {
				o.Recap.Note("spawn", ag.ID)
			}
		}

	case "agent_started":
		subID := clampStr(body["subagentId"], 120)
		agType := clampStr(body["agentType"], 80)
		parentID := clampStr(body["parentId"], 120)
		if subID != "" {
			if existing := o.agents[subID]; existing != nil && !o.agentBelongsToOriginLocked(existing, reqOrigin) {
				break
			}
			if mappedID, exists := o.subagentMap[subID]; exists {
				if existing := o.agents[mappedID]; existing != nil && !o.agentBelongsToOriginLocked(existing, reqOrigin) {
					break
				}
			} else if spawned := o.findUnlinkedSpawnedAgentLocked(sess, agType, reqOrigin); spawned != nil {
				spawned.SubagentID = subID
				o.subagentMap[subID] = spawned.ID
			} else {
				ag := o.spawnAgentLocked(map[string]any{
					"id":        subID,
					"name":      agType,
					"role":      agType,
					"agentType": agType,
					"parentId":  parentID,
				}, sess, nowMs)
				ag.SubagentID = subID
				o.subagentMap[subID] = ag.ID
				outEvent = map[string]any{
					"type":      "agent_spawned",
					"sessionId": ag.SessionID,
					"agent":     ag,
					"timestamp": nowMs,
				}
				if o.Recap != nil {
					o.Recap.Note("spawn", ag.ID)
				}
			}
		}

	case "agent_linked":
		aid := clampStr(body["agentId"], 120)
		subID := clampStr(body["subagentId"], 120)
		if aid != "" && subID != "" {
			if targetID := o.lookupAgentIDLocked(aid); targetID != "" {
				if ag := o.agents[targetID]; ag != nil && o.agentBelongsToOriginLocked(ag, reqOrigin) {
					if prevMapped, exists := o.subagentMap[subID]; !exists || o.agentBelongsToOriginLocked(o.agents[prevMapped], reqOrigin) {
						o.subagentMap[subID] = targetID
						ag.SubagentID = subID
					}
				}
			}
		}

	case "agent_working":
		statusText := clampStr(body["status"], 200)
		toolName := clampStr(body["tool"], 80)
		failed := body["failed"] == true
		denied := body["denied"] == true
		rawAgentID := clampStr(body["agentId"], 120)
		aid := o.lookupAgentIDLocked(rawAgentID)
		if aid != "" {
			if ag := o.agents[aid]; ag != nil && o.agentBelongsToOriginLocked(ag, reqOrigin) {
				ag.State = "working"
				ag.Status = statusText
				if statusText != "" {
					ag.LastStatus = statusText
				}
				ag.Tool = toolName
				ag.Failed = failed
				ag.Denied = denied
				ag.LastActivityAt = nowMs
				o.recordToolActivityLocked(ag.ID, "status", statusText, toolName, failed, nowMs)
				if sess != nil && rawAgentID != "" {
					subMapSnapshot := o.copySubagentMapLocked()
					agentsSnapshot := o.copyAgentIDsLocked()
					releaseReason = "worker tool call"
					releaseFilter = func(p perms.PermissionRecord) bool {
						return p.AgentID != "" && sameThread(p.AgentID, rawAgentID, subMapSnapshot, agentsSnapshot) && nowMs-p.CreatedAt >= PermissionRaceMs
					}
				}
				outEvent = map[string]any{
					"type":      "agent_working",
					"agentId":   ag.ID,
					"sessionId": ag.SessionID,
					"status":    statusText,
					"tool":      toolName,
					"failed":    failed,
					"denied":    denied,
					"timestamp": nowMs,
				}
			}
		} else if sess != nil && rawAgentID == "" {
			sess.Main.State = "working"
			if statusText != "" {
				sess.Main.LastStatus = statusText
			}
			if toolName != "" {
				sess.Main.LastTool = toolName
			}
			sess.Main.NeedsYou = nil
			sess.Main.UpdatedAt = nowMs
			if sess.Client == "antigravity" {
				if stepVal, ok := toInt(body["step"]); ok {
					if failed {
						if o.agyOpenSteps[sess.ID].step == stepVal {
							delete(o.agyOpenSteps, sess.ID)
						}
					} else {
						tName := toolName
						if tName == "" {
							tName = "tool"
						}
						sum := clampStr(body["summary"], 300)
						if sum == "" {
							sum = statusText
						}
						o.agyOpenSteps[sess.ID] = agyOpenStep{step: stepVal, tool: tName, summary: sum, at: nowMs}
					}
				}
			}
			o.recordToolActivityLocked("main:"+sess.ID, "status", statusText, toolName, failed, nowMs)
			releaseReason = "tool call"
			releaseFilter = func(p perms.PermissionRecord) bool {
				return p.AgentID == "" && nowMs-p.CreatedAt >= PermissionRaceMs
			}
			outEvent = o.mainEventLocked(sess, "working", nowMs)
		}

	case "agent_completed":
		rawAgentID := clampStr(body["agentId"], 120)
		aid := o.lookupAgentIDLocked(rawAgentID)
		result := clampStr(body["result"], 400)
		if aid != "" {
			if ag := o.agents[aid]; ag != nil && o.agentBelongsToOriginLocked(ag, reqOrigin) {
				ag.State = "completed"
				ag.Result = result
				ag.CompletedAt = nowMs
				ag.LastActivityAt = nowMs
				if path := clampStr(body["agentTranscriptPath"], 400); strings.HasSuffix(path, ".jsonl") {
					ag.TranscriptPath = path
				}
				for key, dest := range map[string]**int64{
					"tokens": &ag.Tokens, "durationMs": &ag.DurationMs, "toolUses": &ag.ToolUses,
				} {
					if value, ok := toFloat(body[key]); ok && value >= 0 && value < 1<<63 && value == float64(int64(value)) {
						n := int64(value)
						*dest = &n
					}
				}
				if model := clampStr(body["model"], 80); model != "" {
					ag.Model = model
				}
				o.recordActivityLocked(ag.ID, "completed", result, nowMs)
				if sess != nil && rawAgentID != "" {
					subMapSnapshot := o.copySubagentMapLocked()
					agentsSnapshot := o.copyAgentIDsLocked()
					releaseReason = "worker finished"
					releaseFilter = func(p perms.PermissionRecord) bool {
						return p.AgentID != "" && sameThread(p.AgentID, rawAgentID, subMapSnapshot, agentsSnapshot)
					}
				}
				outEvent = map[string]any{
					"type":      "agent_completed",
					"agentId":   ag.ID,
					"sessionId": ag.SessionID,
					"result":    result,
					"timestamp": nowMs,
				}
				if o.Recap != nil {
					o.Recap.Note("complete", ag.ID)
				}
			}
		}

	case "mcp_call":
		serverName := clampStr(body["server"], 80)
		toolName := clampStr(body["tool"], 80)
		aid := o.lookupAgentIDLocked(clampStr(body["agentId"], 120))
		if aid != "" && !o.agentBelongsToOriginLocked(o.agents[aid], reqOrigin) {
			aid = ""
		}
		if sess != nil {
			sess.Main.State = "working"
			sess.Main.UpdatedAt = nowMs
		}
		outEvent = map[string]any{
			"type":      "mcp_call",
			"server":    serverName,
			"tool":      toolName,
			"agentId":   aid,
			"sessionId": sid,
			"timestamp": nowMs,
		}

	case "mcp_done":
		serverName := clampStr(body["server"], 80)
		aid := o.lookupAgentIDLocked(clampStr(body["agentId"], 120))
		if aid != "" && !o.agentBelongsToOriginLocked(o.agents[aid], reqOrigin) {
			aid = ""
		}
		outEvent = map[string]any{
			"type":      "mcp_done",
			"server":    serverName,
			"agentId":   aid,
			"sessionId": sid,
			"timestamp": nowMs,
		}

	case "task_completed":
		taskID := clampStr(body["taskId"], 80)
		if o.Recap != nil && sid != "" && taskID != "" {
			o.Recap.Note("task", sid+":"+taskID)
		}
	}

	if outEvent != nil {
		o.recomputeCountsLocked()
	}
	proj := ""
	if sess != nil {
		proj = sess.Project
	} else {
		proj = clampStr(body["project"], 120)
	}
	sigAgentID := o.lookupAgentIDLocked(clampStr(body["agentId"], 120))
	if sigAgentID != "" && !o.agentBelongsToOriginLocked(o.agents[sigAgentID], reqOrigin) {
		sigAgentID = ""
	}
	sigAgentName := ""
	if sigAgentID != "" && o.agents[sigAgentID] != nil {
		sigAgentName = o.agents[sigAgentID].Name
	}
	bcast := o.broadcast
	o.mu.Unlock()

	if outEvent != nil && bcast != nil {
		bcast(outEvent)
	}

	if o.Perms != nil && sid != "" {
		if markInteractive {
			o.Perms.MarkInteractive(sid)
		}
		if releaseReason != "" {
			o.Perms.ResolveSession(sid, releaseReason, releaseFilter)
		}
	}
	if droppedCount > 0 && o.i18n != nil {
		o.SystemLine(o.i18n.T("server.system.dropped", map[string]any{
			"count": droppedCount,
			"name":  droppedName,
			"why":   o.i18n.T("server.system.sessionEnded", nil),
		}))
	}

	// Relay signals after the main event.
	for _, s := range sigs {
		rec := o.Signals.Record(s, sid, proj, sigAgentID, sigAgentName)
		if o.Recap != nil {
			o.Recap.Signal(rec)
		}
		if bcast != nil {
			pub := PublicSignal(rec)
			bcast(map[string]any{
				"type":      "signal",
				"kind":      pub.Kind,
				"target":    pub.Target,
				"error":     pub.Error,
				"detail":    pub.Detail,
				"branch":    pub.Branch,
				"exitCode":  pub.ExitCode,
				"toDefault": pub.ToDefault,
				"sessionId": pub.SessionID,
				"project":   pub.Project,
				"agentId":   pub.AgentID,
				"agentName": pub.AgentName,
				"at":        pub.At,
				"seq":       pub.Seq,
				"timestamp": pub.At,
			})
		}
	}

	if o.Health != nil {
		o.Health.MarkHook()
	}

	if queueErr != nil {
		return extraResp, "prompt queue unavailable"
	}
	return extraResp, ""
}

// findUnlinkedSpawnedAgentLocked pairs SubagentStart with the earlier
// PreToolUse(Agent) event. Claude's SubagentStart payload has no tool_use_id,
// so FIFO among same-session, same-type unlinked agents is the best available
// correlation when calls overlap.
func (o *Office) findUnlinkedSpawnedAgentLocked(sess *Session, agentType, origin string) *Agent {
	if sess == nil {
		return nil
	}
	var candidate *Agent
	for _, ag := range o.agents {
		if ag.SessionID != sess.ID || ag.SubagentID != "" || ag.AgentType != agentType || ag.State != "working" || !o.agentBelongsToOriginLocked(ag, origin) {
			continue
		}
		if candidate == nil || ag.SpawnedAt < candidate.SpawnedAt || (ag.SpawnedAt == candidate.SpawnedAt && ag.ID < candidate.ID) {
			candidate = ag
		}
	}
	return candidate
}

// Counts returns (agents, sessions) counts for Health.
func (o *Office) Counts() (agentsCount, sessionsCount int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, a := range o.agents {
		if a.State != "completed" && a.Server == "" {
			agentsCount++
		}
	}
	for _, s := range o.sessions {
		if s.State == "active" {
			sessionsCount++
		}
	}
	return agentsCount, sessionsCount
}

// LiveAgents returns active (non-completed, non-MCP) agents.
func (o *Office) LiveAgents() []Agent {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]Agent, 0)
	for _, a := range o.agents {
		if a.State != "completed" && a.Server == "" {
			out = append(out, *a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SpawnedAt < out[j].SpawnedAt })
	return out
}

// SessionsList returns all tracked sessions, optionally stripping prompt/reply text.
func (o *Office) SessionsList(withText bool) []Session {
	return o.SessionsListFor(withText, withText)
}

// SessionsListFor controls prompt text and office-hire metadata independently.
func (o *Office) SessionsListFor(withText, includeHireMetadata bool) []Session {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.recomputeCountsLocked()
	out := make([]Session, 0, len(o.sessions))
	nowMs := time.Now().UnixMilli()
	for _, s := range o.sessions {
		copySess := *s
		copySess.Stoppable = copySess.Controllable || copySess.ModControlUntil > nowMs
		copySess.Mention = o.mentionNameForSession(s)
		if !withText {
			copySess.Main.LastPrompt = ""
			copySess.Main.LastReply = ""
		}
		if !includeHireMetadata {
			copySess.OfficeHired = false
		}
		out = append(out, copySess)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt < out[j].StartedAt })
	return out
}

// SetOfficeHiredSessions marks sessions whose live pane was opened by hire-run.
func (o *Office) SetOfficeHiredSessions(sessionIDs map[string]bool) {
	o.mu.Lock()
	var events []map[string]any
	nowMs := time.Now().UnixMilli()
	for _, session := range o.sessions {
		value := session.State == "active" && sessionIDs[session.ID]
		if session.OfficeHired == value {
			continue
		}
		session.OfficeHired = value
		events = append(events, o.sessionEventLocked(session, "session_registry", nowMs))
	}
	broadcast := o.broadcast
	o.mu.Unlock()
	for _, event := range events {
		if broadcast != nil {
			broadcast(event)
		}
	}
}

// SetLocalControllableSessions replaces the live local Zentty session set.
func (o *Office) SetLocalControllableSessions(sessions map[string]string) {
	set := make(map[string]bool, len(sessions))
	for id := range sessions {
		if id != "" {
			set[id] = true
		}
	}
	o.mu.Lock()
	o.localControllable = set
	events := o.refreshControllableLocked()
	broadcast := o.broadcast
	o.mu.Unlock()
	for _, event := range events {
		if broadcast != nil {
			broadcast(event)
		}
	}
}

// SetSessionWorklaneIDs refreshes session-to-worklane associations derived from
// live Zentty panes. Missing associations are cleared (for example, after a
// pane or its Worklane closes); remote companion sessions are never assigned.
func (o *Office) SetSessionWorklaneIDs(worklanes map[string]string) {
	if worklanes == nil {
		worklanes = map[string]string{}
	}
	var events []map[string]any
	nowMs := time.Now().UnixMilli()
	o.mu.Lock()
	for _, session := range o.sessions {
		if session.Origin != "" {
			continue
		}
		worklaneID := worklanes[session.ID]
		if session.WorklaneID == worklaneID {
			continue
		}
		session.WorklaneID = worklaneID
		events = append(events, o.sessionEventLocked(session, "session_worklane", nowMs))
	}
	broadcast := o.broadcast
	o.mu.Unlock()
	if broadcast != nil {
		for _, event := range events {
			broadcast(event)
		}
	}
}

// SetScreenMenu updates the fallback terminal question without retaining screen contents.
func (o *Office) SetScreenMenu(sessionID string, menu *ScreenMenu) {
	o.mu.Lock()
	sess := o.sessions[sessionID]
	if sess == nil || sess.State != "active" {
		o.mu.Unlock()
		return
	}
	if menu == nil {
		if sess.Main.NeedsYou == nil || sess.Main.NeedsYou.Kind != "screen-menu" {
			o.mu.Unlock()
			return
		}
		sess.Main.NeedsYou = nil
		if sess.Main.State == "needs-you" {
			sess.Main.State = "idle"
		}
	} else {
		if sess.Main.NeedsYou != nil && sess.Main.NeedsYou.Kind == "screen-menu" && sess.Main.NeedsYou.ScreenMenu != nil &&
			sess.Main.NeedsYou.ScreenMenu.Kind == menu.Kind && sess.Main.NeedsYou.ScreenMenu.Question == menu.Question && equalScreenOptions(sess.Main.NeedsYou.ScreenMenu.Options, menu.Options) {
			o.mu.Unlock()
			return
		}
		copyMenu := *menu
		copyMenu.Options = append([]ScreenMenuOption(nil), menu.Options...)
		sess.Main.NeedsYou = &NeedsYou{Kind: "screen-menu", Since: time.Now().UnixMilli(), ScreenMenu: &copyMenu}
		sess.Main.State = "needs-you"
	}
	sess.Main.UpdatedAt = time.Now().UnixMilli()
	event := o.mainEventLocked(sess, "screen-menu", sess.Main.UpdatedAt)
	broadcast := o.broadcast
	o.mu.Unlock()
	if broadcast != nil {
		broadcast(event)
	}
}

func equalScreenOptions(a, b []ScreenMenuOption) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key || a[i].Label != b[i].Label || a[i].Shortcut != b[i].Shortcut || a[i].Safe != b[i].Safe || a[i].Selected != b[i].Selected {
			return false
		}
	}
	return true
}

// SetRemoteControllableSessions replaces one companion's scoped live session set.
// IDs without this origin's prefix, or carrying another path component, are ignored.
func (o *Office) SetRemoteControllableSessions(origin string, sessionIDs []string) {
	if origin == "" {
		return
	}
	prefix := origin + "/"
	set := make(map[string]bool, len(sessionIDs))
	for _, id := range sessionIDs {
		if strings.HasPrefix(id, prefix) && len(id) > len(prefix) && !strings.Contains(strings.TrimPrefix(id, prefix), "/") {
			set[id] = true
		}
	}
	o.mu.Lock()
	o.remoteControllable[origin] = set
	events := o.refreshControllableLocked()
	broadcast := o.broadcast
	o.mu.Unlock()
	for _, event := range events {
		if broadcast != nil {
			broadcast(event)
		}
	}
}

// ClearRemoteControllableSessions removes a disconnected companion's live set.
func (o *Office) ClearRemoteControllableSessions(origin string) {
	if origin == "" {
		return
	}
	o.mu.Lock()
	delete(o.remoteControllable, origin)
	events := o.refreshControllableLocked()
	broadcast := o.broadcast
	o.mu.Unlock()
	for _, event := range events {
		if broadcast != nil {
			broadcast(event)
		}
	}
}

func (o *Office) refreshControllableLocked() []map[string]any {
	nowMs := time.Now().UnixMilli()
	var events []map[string]any
	for id, session := range o.sessions {
		controllable := o.localControllable[id]
		if !controllable {
			for _, remote := range o.remoteControllable {
				if remote[id] {
					controllable = true
					break
				}
			}
		}
		stoppable := controllable || session.ModControlUntil > nowMs
		if session.Controllable == controllable && session.Stoppable == stoppable {
			continue
		}
		session.Controllable = controllable
		session.Stoppable = stoppable
		event := o.sessionEventLocked(session, "session_registry", nowMs)
		event["controllable"] = controllable
		event["stoppable"] = stoppable
		events = append(events, event)
	}
	return events
}

const ModControlTTL = 150 * time.Second

// NoteModControlPing marks an actively-mod-controlled Claude session as stoppable.
// The empty origin identifies the primary account; clients may only renew their own.
func (o *Office) NoteModControlPing(sessionID, origin string) bool {
	now := time.Now()
	nowMs := now.UnixMilli()
	o.mu.Lock()
	s := o.sessions[sessionID]
	if s == nil || s.State != "active" || s.Origin != origin || s.Client != "" && s.Client != "claude" {
		o.mu.Unlock()
		return false
	}
	wasStoppable := s.Stoppable
	s.ModControlUntil = now.Add(ModControlTTL).UnixMilli()
	s.Stoppable = true
	var event map[string]any
	if !wasStoppable {
		event = o.sessionEventLocked(s, "session_registry", nowMs)
	}
	bcast := o.broadcast
	o.mu.Unlock()
	if event != nil && bcast != nil {
		bcast(event)
	}
	return true
}

// ExpireModControl clears stale mod presence and broadcasts button visibility changes.
func (o *Office) ExpireModControl(now time.Time) {
	nowMs := now.UnixMilli()
	var events []map[string]any
	o.mu.Lock()
	for _, s := range o.sessions {
		if s.ModControlUntil == 0 || s.ModControlUntil > nowMs {
			continue
		}
		s.ModControlUntil = 0
		stoppable := s.Controllable
		if s.Stoppable != stoppable {
			s.Stoppable = stoppable
			events = append(events, o.sessionEventLocked(s, "session_registry", nowMs))
		}
	}
	bcast := o.broadcast
	o.mu.Unlock()
	if bcast != nil {
		for _, event := range events {
			bcast(event)
		}
	}
}

func (o *Office) isControllableLocked(id string) bool {
	if o.localControllable[id] {
		return true
	}
	for _, remote := range o.remoteControllable {
		if remote[id] {
			return true
		}
	}
	return false
}

// ActiveSessionProjects returns active sessionId -> project map for TasksWatcher.
func (o *Office) ActiveSessionProjects() map[string]string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make(map[string]string)
	for id, s := range o.sessions {
		if s.State == "active" {
			out[id] = s.Project
		}
	}
	return out
}

// IsHookedSession reports whether sessionID is a hooked session.
func (o *Office) IsHookedSession(sessionID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.sessions[sessionID]
	return s != nil && s.Hooked
}

// InspectAgent returns details + activity for GET /agents/:id (supports "main:<sessionId>").
func (o *Office) InspectAgent(ref string, withText bool) (map[string]any, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if strings.HasPrefix(ref, "main:") {
		sid := strings.TrimPrefix(ref, "main:")
		s := o.sessions[sid]
		if s == nil {
			return nil, false
		}
		mainCopy := s.Main
		tp := s.TranscriptPath
		roots := o.transcriptRoots
		sOrigin := s.Origin
		sID := s.ID
		sClient := s.Client
		sinceAtMs := s.Main.LastPromptAt
		remoteFn := o.RemoteTranscript
		trSrc := o.Transcript
		if !withText {
			mainCopy.LastPrompt = ""
			mainCopy.LastReply = ""
			mainCopy.LastStatus = ""
			mainCopy.AsyncQuestions = nil
		}
		activity := append([]ActivityEntry(nil), o.activity[ref]...)
		toolCounts := make(map[string]int, len(o.toolCounts[ref]))
		for tool, count := range o.toolCounts[ref] {
			toolCounts[tool] = count
		}
		if !withText {
			for i := range activity {
				if activity[i].Kind == "prompt" || activity[i].Kind == "reply" || activity[i].Kind == "status" {
					activity[i].Text = ""
				}
			}
		}
		resp := map[string]any{
			"id":         ref,
			"sessionId":  s.ID,
			"origin":     s.Origin,
			"project":    s.Project,
			"model":      s.Model,
			"main":       mainCopy,
			"activity":   activity,
			"toolCounts": toolCounts,
		}
		logPrompts := o.settings.LogPrompts
		_, localSource := trSrc.(transcript.LocalSource)
		cachedClaude := sOrigin == "" && (sClient == "" || sClient == "claude") && tp != ""
		var entries []transcript.Entry
		var found bool
		if cachedClaude {
			if s.transcriptStats == nil {
				s.transcriptStats = &transcript.ClaudeStatsCache{}
			}
			cache := s.transcriptStats
			var stats transcript.ClaudeStats
			o.mu.Unlock()
			stats, entries, found = cache.Read(tp, roots, false, withText && logPrompts != "off" && (localSource || trSrc == nil))
			o.mu.Lock()
			if o.settings.LogPrompts == "off" {
				logPrompts = "off"
			}
			if stats.ContextTokens != nil {
				resp["contextTokens"] = *stats.ContextTokens
				if limit := o.Status.contextLimit(sID, stats.Model); limit > 0 {
					resp["contextLimit"] = limit
				}
			}
		}

		if logPrompts == "off" {
			resp["transcriptReason"] = "prompts off"
		} else if !withText {
			resp["transcriptReason"] = "needs the office token"
		} else if tp == "" && sOrigin == "" {
			resp["transcriptReason"] = "no transcript path yet"
		} else if sOrigin == "" && (cachedClaude && !found || !cachedClaude && !transcript.Exists(tp, roots)) {
			resp["transcriptReason"] = "transcript file not found"
		} else if entries != nil {
			resp["transcript"] = entries
		} else {
			if sOrigin != "" {
				// Client session: NEVER read local server disk; ask only this client's companion.
				if remoteFn != nil {
					o.mu.Unlock()
					tr := remoteFn(sOrigin, sID, sClient)
					o.mu.Lock()
					if tr != nil {
						resp["transcript"] = tr
					} else {
						resp["transcriptReason"] = "transcript file not found"
					}
				} else {
					resp["transcriptReason"] = "transcript file not found"
				}
				if sClient == "codex" && tp != "" && o.settings.LogPrompts != "off" && o.RemoteAsyncQuestions != nil {
					questionFn := o.RemoteAsyncQuestions
					o.mu.Unlock()
					mainCopy.AsyncQuestions = questionFn(sOrigin, sID, sClient, tp, sinceAtMs)
					o.mu.Lock()
					resp["main"] = mainCopy
				}
			} else {
				if sClient == "codex" && tp != "" && o.settings.LogPrompts != "off" {
					mainCopy.AsyncQuestions = transcript.ReadCodexAsyncQuestions(tp, roots, sinceAtMs)
					resp["main"] = mainCopy
				}
				if trSrc == nil {
					trSrc = transcript.LocalSource{}
				}
				var tr []transcript.Entry
				if clientSrc, ok := trSrc.(transcript.ClientSource); ok {
					tr = clientSrc.ReadTailFor(tp, roots, sClient, transcript.DefaultMaxEntries)
				} else {
					tr = trSrc.ReadTail(tp, roots, transcript.DefaultMaxEntries)
				}
				if tr == nil {
					tr = []transcript.Entry{}
				}
				resp["transcript"] = tr
			}
		}
		return resp, true
	}
	aid := o.lookupAgentIDLocked(ref)
	if aid == "" {
		return nil, false
	}
	ag := o.agents[aid]
	if ag == nil || ag.Server != "" {
		return nil, false
	}
	agCopy := *ag
	if !withText {
		agCopy.Result = ""
		agCopy.Status = ""
		agCopy.LastStatus = ""
	}
	activity := append([]ActivityEntry(nil), o.activity[ag.ID]...)
	if !withText {
		for i := range activity {
			if activity[i].Kind == "status" || activity[i].Kind == "completed" {
				activity[i].Text = ""
			}
		}
	}
	toolCounts := make(map[string]int, len(o.toolCounts[ag.ID]))
	for tool, count := range o.toolCounts[ag.ID] {
		toolCounts[tool] = count
	}
	var parent any
	parentID := ag.ParentID
	if ag.ParentSubagentID != "" {
		parentID = o.lookupAgentIDLocked(ag.ParentSubagentID)
	} else if parentID != "" {
		parentID = o.lookupAgentIDLocked(parentID)
	}
	if parentAgent := o.agents[parentID]; parentID != "" && parentAgent != nil && parentAgent.Server == "" {
		parent = map[string]string{"id": parentAgent.ID, "name": parentAgent.Name}
	}
	logPrompts := o.settings.LogPrompts
	sess := o.sessions[ag.SessionID]
	remote := ag.Origin != "" || sess != nil && sess.Origin != ""
	localClaude := !remote && sess != nil && (sess.Client == "" || sess.Client == "claude")
	path := ag.TranscriptPath
	if path == "" && localClaude {
		path = inferredAgentTranscriptPath(sess.TranscriptPath, sess.ID, ag.SubagentID)
	}
	var entries []transcript.Entry
	var found bool
	var derived []string
	if localClaude && path != "" {
		if ag.transcriptStats == nil {
			ag.transcriptStats = &transcript.ClaudeStatsCache{}
		}
		cache, roots := ag.transcriptStats, o.transcriptRoots
		var stats transcript.ClaudeStats
		o.mu.Unlock()
		stats, entries, found = cache.Read(path, roots, true, withText && logPrompts != "off")
		o.mu.Lock()
		if o.settings.LogPrompts == "off" {
			logPrompts = "off"
		}
		derived = fillWorkerStats(&agCopy, stats)
	}
	resp := map[string]any{"agent": agCopy, "activity": activity, "toolCounts": toolCounts, "parent": parent}
	if len(derived) > 0 {
		resp["derived"] = derived
	}
	switch {
	case logPrompts == "off":
		resp["transcriptReason"] = "prompts off"
	case !withText:
		resp["transcriptReason"] = "needs the office token"
	case remote:
		resp["transcriptReason"] = "transcript file not found"
	case !localClaude || path == "":
		resp["transcriptReason"] = "no transcript path yet"
	case !found:
		resp["transcriptReason"] = "transcript file not found"
	default:
		resp["transcript"] = entries
	}
	return resp, true
}

func fillWorkerStats(agent *Agent, stats transcript.ClaudeStats) []string {
	var derived []string
	if agent.Tokens == nil && stats.Tokens != nil {
		agent.Tokens = stats.Tokens
		derived = append(derived, "tokens")
	}
	if agent.DurationMs == nil && stats.FirstAt != nil {
		end := stats.LastAt
		if agent.CompletedAt != 0 && agent.CompletedAt >= *stats.FirstAt {
			end = &agent.CompletedAt
		}
		if end != nil && *end >= *stats.FirstAt {
			duration := *end - *stats.FirstAt
			agent.DurationMs = &duration
			derived = append(derived, "durationMs")
		}
	}
	if agent.ToolUses == nil && stats.ToolUses != nil {
		agent.ToolUses = stats.ToolUses
		derived = append(derived, "toolUses")
	}
	if agent.Model == "" && stats.Model != "" {
		agent.Model = stats.Model
		derived = append(derived, "model")
	}
	return derived
}

func inferredAgentTranscriptPath(sessionTranscriptPath, sessionID, subagentID string) string {
	if !strings.HasSuffix(sessionTranscriptPath, ".jsonl") || !plainTranscriptID(sessionID) || !plainTranscriptID(subagentID) {
		return ""
	}
	return filepath.Join(filepath.Dir(sessionTranscriptPath), sessionID, "subagents", "agent-"+subagentID+".jsonl")
}

func plainTranscriptID(id string) bool {
	if len(id) < 1 || len(id) > 80 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// SettingsSnapshot returns current settings and language metadata for GET /settings.
func (o *Office) SettingsSnapshot() map[string]any {
	o.mu.Lock()
	s := o.settings
	o.mu.Unlock()

	var langs []i18n.LanguageInfo
	if o.i18n != nil {
		langs = o.i18n.Languages()
	}
	return map[string]any{
		"logPrompts":        s.LogPrompts,
		"answerPermissions": s.AnswerPermissions,
		"notifyPermissions": s.NotifyPermissions,
		"language":          s.Language,
		"logPromptsLevels":  []string{"off", "summary", "full"},
		"languages":         langs,
	}
}

// BuildSnapshot constructs the initial WebSocket snapshot payload.
func (o *Office) BuildSnapshot(trusted bool, uiToken string) map[string]any {
	sessions := o.SessionsList(trusted)
	if !trusted {
		for i := range sessions {
			sessions[i].WorklaneID = ""
		}
	}
	var healthSnap HealthSnapshot
	if o.Health != nil {
		healthSnap = o.Health.Snapshot()
	}
	var taskBoards []TaskBoard
	if o.Tasks != nil {
		taskBoards = o.Tasks.Boards(false)
	}
	o.mu.Lock()
	for _, b := range o.companionBoards {
		taskBoards = append(taskBoards, redactBoard(b))
	}
	o.mu.Unlock()
	if taskBoards == nil {
		taskBoards = []TaskBoard{}
	}

	o.mu.Lock()
	lang := o.settings.Language
	o.mu.Unlock()

	var pendingPerms []perms.PermissionRecord
	if o.Perms != nil {
		raw := o.Perms.Pending()
		if trusted {
			pendingPerms = raw
		} else {
			pendingPerms = make([]perms.PermissionRecord, len(raw))
			for i, p := range raw {
				pendingPerms[i] = perms.RedactPermission(p)
			}
		}
	}
	if pendingPerms == nil {
		pendingPerms = []perms.PermissionRecord{}
	}

	snap := map[string]any{
		"type":               "snapshot",
		"activeAgents":       o.LiveAgents(),
		"sessions":           sessions,
		"statuses":           o.Status.Summary(),
		"health":             healthSnap,
		"mcpServers":         []any{},
		"pendingPermissions": pendingPerms,
		"signals":            o.Signals.Snapshot(trusted),
		"taskBoards":         taskBoards,
		"language":           lang,
		"timestamp":          time.Now().UnixMilli(),
	}
	if trusted && uiToken != "" {
		snap["uiToken"] = uiToken
	}
	return snap
}

// ConfigureStorage attaches homeDir, transcriptRoots, ChatDB, and PromptQueue and loads saved settings.
func (o *Office) ConfigureStorage(homeDir string, transcriptRoots []string, chatDB *chat.DB, pq *chat.PromptQueue) {
	o.mu.Lock()
	o.homeDir = homeDir
	o.transcriptRoots = transcriptRoots
	o.ChatDB = chatDB
	o.PromptQueue = pq
	o.mu.Unlock()
	o.LoadSettings()
	o.SyncAnswerMarker()
}

// LoadSettings reads settings.json from homeDir if present.
func (o *Office) LoadSettings() {
	o.mu.Lock()
	home := o.homeDir
	o.mu.Unlock()
	if home == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil {
		return
	}
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if lp, ok := saved["logPrompts"].(string); ok && (lp == "off" || lp == "summary" || lp == "full") {
		o.settings.LogPrompts = lp
	}
	if ap, ok := saved["answerPermissions"].(bool); ok {
		o.settings.AnswerPermissions = ap
	}
	if np, ok := saved["notifyPermissions"].(bool); ok {
		o.settings.NotifyPermissions = np
	}
	if lang, ok := saved["language"].(string); ok && o.i18n != nil && o.i18n.HasLanguage(lang) {
		o.settings.Language = &lang
		o.i18n.SetLanguage(lang)
	}
}

// SaveSettings writes settings.json to homeDir with 0600 permissions.
func (o *Office) SaveSettings() {
	o.mu.Lock()
	home := o.homeDir
	s := o.settings
	o.mu.Unlock()
	if home == "" {
		return
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	_ = auth.WriteSecretFile(filepath.Join(home, "settings.json"), string(data)+"\n")
}

// SyncAnswerMarker creates or removes $AGENT_OFFICE_HOME/answer-permissions (0600).
func (o *Office) SyncAnswerMarker() {
	o.mu.Lock()
	home := o.homeDir
	on := o.settings.AnswerPermissions
	o.mu.Unlock()
	if home == "" {
		return
	}
	marker := filepath.Join(home, "answer-permissions")
	if on {
		_ = auth.WriteSecretFile(marker, "The office may answer permission dialogs (settings.answerPermissions).\n")
	} else {
		_ = os.Remove(marker)
	}
}

// UpdateSettings validates and applies settings updates from POST /settings.
func (o *Office) UpdateSettings(body map[string]any) (Settings, int, string) {
	o.mu.Lock()
	next := o.settings
	langChanged := false

	if v, exists := body["logPrompts"]; exists {
		lp, ok := v.(string)
		if !ok || (lp != "off" && lp != "summary" && lp != "full") {
			o.mu.Unlock()
			return Settings{}, 400, "logPrompts must be one of off, summary, full"
		}
		next.LogPrompts = lp
	}
	if v, exists := body["answerPermissions"]; exists {
		ap, ok := v.(bool)
		if !ok {
			o.mu.Unlock()
			return Settings{}, 400, "answerPermissions must be true or false"
		}
		next.AnswerPermissions = ap
	}
	if v, exists := body["notifyPermissions"]; exists {
		np, ok := v.(bool)
		if !ok {
			o.mu.Unlock()
			return Settings{}, 400, "notifyPermissions must be true or false"
		}
		next.NotifyPermissions = np
	}
	if v, exists := body["language"]; exists {
		if v == nil {
			if next.Language != nil {
				langChanged = true
			}
			next.Language = nil
			if o.i18n != nil {
				o.i18n.SetLanguage("")
			}
		} else if code, ok := v.(string); ok && o.i18n != nil && o.i18n.HasLanguage(code) {
			if next.Language == nil || *next.Language != code {
				langChanged = true
			}
			next.Language = &code
			o.i18n.SetLanguage(code)
		} else {
			o.mu.Unlock()
			return Settings{}, 400, "unknown language"
		}
	}

	o.settings = next
	bcast := o.broadcast
	o.mu.Unlock()

	o.SaveSettings()
	o.SyncAnswerMarker()
	if langChanged && bcast != nil {
		bcast(map[string]any{"type": "settings", "language": next.Language})
	}
	return next, 200, ""
}

// AnswerPermissionsEnabled reports whether settings.AnswerPermissions is true.
func (o *Office) AnswerPermissionsEnabled() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.settings.AnswerPermissions
}

// OpenPermissionWait creates a pending permission if body is an answerable permission request.
func (o *Office) OpenPermissionWait(body map[string]any, waitMs int64) (string, perms.WaitInfo, bool) {
	if o.Perms == nil || !o.AnswerPermissionsEnabled() {
		return "", perms.WaitInfo{}, false
	}
	if typ, _ := body["type"].(string); typ != "session_needs_you" {
		return "", perms.WaitInfo{}, false
	}
	if kind, _ := body["kind"].(string); kind != "permission" {
		return "", perms.WaitInfo{}, false
	}
	if body["answerable"] != true {
		return "", perms.WaitInfo{}, false
	}
	nonce := clampStr(body["nonce"], 120)
	sid := clampStr(body["sessionId"], 120)
	if nonce == "" || sid == "" {
		return "", perms.WaitInfo{}, false
	}

	o.mu.Lock()
	s := o.sessions[sid]
	proj, cwd, title := "", "", ""
	if s != nil {
		proj, cwd, title = s.Project, s.CWD, s.Title
	}
	notify := o.settings.NotifyPermissions
	o.mu.Unlock()

	var suggestions []any
	if rawSug, ok := body["suggestions"].([]any); ok {
		suggestions = rawSug
	}

	rec, waitInfo := o.Perms.Create(perms.CreateInput{
		SessionID:    sid,
		Origin:       clampStr(body["origin"], 40),
		ToolName:     clampStr(body["toolName"], 80),
		Summary:      clampStr(body["summary"], 300),
		Detail:       clampStr(body["detail"], 2000),
		Suggestions:  suggestions,
		CallKey:      clampStr(body["callKey"], 120),
		AgentID:      clampStr(body["agentId"], 120),
		Project:      proj,
		CWD:          cwd,
		SessionTitle: title,
		Nonce:        nonce,
		WaitMs:       waitMs,
	})
	if notify && o.Notifier != nil {
		o.Notifier.Schedule(rec)
	}
	return rec.ID, waitInfo, true
}

// NotifyTerminalAsk forwards non-answerable tool asks to Notifier.
func (o *Office) NotifyTerminalAsk(tool string, ev map[string]any) {
	if o.Notifier == nil || ev == nil {
		return
	}
	sid := clampStr(ev["sessionId"], 120)
	if sid == "" {
		return
	}
	proj := clampStr(ev["project"], 120)
	o.mu.Lock()
	if s := o.sessions[sid]; s != nil && s.Project != "" {
		proj = s.Project
	}
	o.mu.Unlock()
	o.Notifier.NotifyTerminalAsk(tool, sid, clampStr(ev["kind"], 40), proj, clampStr(ev["toolName"], 80))
}

// MentionTargets returns active sessions mapped to chat.MentionTarget for ResolveMention.
func (o *Office) MentionTargets() []chat.MentionTarget {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]chat.MentionTarget, 0, len(o.sessions))
	for _, s := range o.sessions {
		regName := ""
		if s.Registry != nil {
			regName = s.Registry.Name
		}
		out = append(out, chat.MentionTarget{
			ID:           s.ID,
			State:        s.State,
			Client:       s.Client,
			Origin:       s.Origin,
			Hooked:       s.Hooked,
			MainState:    s.Main.State,
			LastStatus:   s.Main.LastStatus,
			Controllable: s.Controllable,
			RegistryName: regName,
			Title:        s.Title,
			Project:      s.Project,
		})
	}
	return out
}

// DeliverQueuedPrompt claims the oldest queued prompt for sessionID and updates main state.
func (o *Office) DeliverQueuedPrompt(sessionID string) (*chat.QueuedPrompt, error) {
	if o.PromptQueue == nil {
		return nil, errors.New("prompt queue unavailable")
	}
	item, err := o.PromptQueue.Claim(sessionID)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, nil
	}
	o.NotePromptDelivered(sessionID, *item)
	return item, nil
}

// NotePromptDelivered updates session state and emits the receipt after an external delivery succeeds.
func (o *Office) NotePromptDelivered(sessionID string, item chat.QueuedPrompt) {
	nowMs := time.Now().UnixMilli()
	name := sessionID
	o.mu.Lock()
	if s := o.sessions[sessionID]; s != nil {
		name = o.mentionNameForSession(s)
		s.Main.LastPrompt = o.trimPromptText(item.Text)
		s.Main.LastPromptAt = nowMs
		s.Main.State = "working"
		s.Main.LastStatus = "prompt from the office chat"
		s.Main.UpdatedAt = nowMs
		ev := o.mainEventLocked(s, "prompt from the office chat", nowMs)
		bcast := o.broadcast
		o.mu.Unlock()
		if bcast != nil {
			bcast(ev)
		}
	} else {
		o.mu.Unlock()
	}
	if o.i18n != nil {
		left := 0
		if o.PromptQueue != nil {
			items, err := o.PromptQueue.List(sessionID)
			if err != nil {
				return
			}
			left = len(items)
		}
		if left > 0 {
			o.SystemLine(o.i18n.T("server.system.pickedUpMore", map[string]any{"name": name, "count": left}))
		} else {
			o.SystemLine(o.i18n.T("server.system.pickedUp", map[string]any{"name": name}))
		}
	}
}

// NoteSessionInterrupted marks only the session's main agent idle after an
// office-originated Escape. Later real agent events may replace this state.
func (o *Office) NoteSessionInterrupted(sessionID string) string {
	nowMs := time.Now().UnixMilli()
	o.mu.Lock()
	s := o.sessions[sessionID]
	if s == nil {
		o.mu.Unlock()
		return sessionID
	}
	if nowMs <= s.Main.LastPromptAt {
		nowMs = s.Main.LastPromptAt + 1
	}
	s.Main.State = "idle"
	s.Main.LastStatus = "interrupted from the office"
	s.Main.LastInterruptedAt = nowMs
	s.Main.UpdatedAt = nowMs
	ev := o.mainEventLocked(s, s.Main.LastStatus, nowMs)
	bcast := o.broadcast
	name := o.mentionNameForSession(s)
	o.mu.Unlock()
	if bcast != nil {
		bcast(ev)
	}
	return name
}

// SessionTranscriptPath returns the transcript path already associated with a session.
func (o *Office) SessionTranscriptPath(sessionID string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if s := o.sessions[sessionID]; s != nil {
		return s.TranscriptPath
	}
	return ""
}

// SessionTurnEndAt returns the current turn's end marker for delayed transcript updates.
func (o *Office) SessionTurnEndAt(sessionID string) int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	if s := o.sessions[sessionID]; s != nil {
		return s.Main.LastTurnEndAt
	}
	return 0
}

// UpdateAgyLastReply applies a transcript reply only if it still belongs to the
// same active AGY turn that ended without a reply in its Stop hook.
func (o *Office) UpdateAgyLastReply(sessionID, transcriptPath, text string, turnEndAt int64) bool {
	if turnEndAt == 0 {
		return false
	}
	nowMs := time.Now().UnixMilli()
	o.mu.Lock()
	text = o.trimPromptText(clampStr(text, MaxTextLen))
	s := o.sessions[sessionID]
	if text == "" || s == nil || s.State != "active" || s.Client != "antigravity" || s.Origin != "" ||
		s.TranscriptPath != transcriptPath || s.Main.State != "idle" || s.Main.LastTurnEndAt != turnEndAt || s.Main.LastReply == text {
		o.mu.Unlock()
		return false
	}
	s.Main.LastReply = text
	s.Main.UpdatedAt = nowMs
	o.recordActivityLocked("main:"+s.ID, "reply", text, nowMs)
	event := o.mainEventLocked(s, "reply received", nowMs)
	broadcast := o.broadcast
	o.mu.Unlock()
	if broadcast != nil {
		broadcast(event)
	}
	return true
}

// SystemLine persists and broadcasts a system chat message.
func (o *Office) SystemLine(text string) {
	if text == "" || o.ChatDB == nil {
		return
	}
	row, err := o.ChatDB.AddMessage(chat.AddMessageOptions{
		Sender:   "system",
		Text:     text,
		IsSystem: true,
	})
	if err == nil && o.broadcast != nil {
		o.broadcast(map[string]any{
			"type":      "chat_message",
			"id":        row.ID,
			"sender":    row.Sender,
			"role":      row.Role,
			"text":      row.Text,
			"timestamp": row.Timestamp,
			"isSystem":  true,
		})
	}
}

// T translates an i18n key using the office's active language.
func (o *Office) T(key string, vars map[string]any) string {
	if o.i18n == nil {
		return key
	}
	return o.i18n.T(key, vars)
}

func (o *Office) mentionNameForSession(s *Session) string {
	if s == nil {
		return ""
	}
	regName := ""
	if s.Registry != nil {
		regName = s.Registry.Name
	}
	return chat.MentionName(chat.MentionTarget{
		ID:           s.ID,
		State:        s.State,
		Client:       s.Client,
		Origin:       s.Origin,
		Hooked:       s.Hooked,
		RegistryName: regName,
		Title:        s.Title,
		Project:      s.Project,
	})
}

func (o *Office) copySubagentMapLocked() map[string]string {
	out := make(map[string]string, len(o.subagentMap))
	for k, v := range o.subagentMap {
		out[k] = v
	}
	return out
}

func (o *Office) copyAgentIDsLocked() map[string]bool {
	out := make(map[string]bool, len(o.agents))
	for k := range o.agents {
		out[k] = true
	}
	return out
}

func sameThread(a, b string, subMap map[string]string, agents map[string]bool) bool {
	if a == "" && b == "" {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	resolve := func(ref string) string {
		if agents[ref] {
			return ref
		}
		return subMap[ref]
	}
	ra := resolve(a)
	return ra != "" && ra == resolve(b)
}

func sameCallKey(a, b string) bool {
	return a == "" || b == "" || a == b
}

// TrimPromptText applies settings.LogPrompts to text.
func (o *Office) TrimPromptText(text string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.trimPromptText(text)
}

// ActiveAgyIDs returns Antigravity conversation IDs that are active and past the grace window.
func (o *Office) ActiveAgyIDs(now time.Time) []string {
	cutoff := now.Add(-agy.PresenceGrace).UnixMilli()
	o.mu.Lock()
	defer o.mu.Unlock()
	var ids []string
	for _, s := range o.sessions {
		if s.State != "active" || s.StartedAt > cutoff {
			continue
		}
		if cid := agy.ConversationID(s.ID); cid != "" {
			ids = append(ids, cid)
		}
	}
	return ids
}

// HasActiveAgy reports whether any Antigravity session is currently active.
func (o *Office) HasActiveAgy() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, s := range o.sessions {
		if s.State == "active" && s.Client == "antigravity" {
			return true
		}
	}
	return false
}

// EndExitedAgySessions ends active local Antigravity sessions whose conversation ID is not in liveIDs.
func (o *Office) EndExitedAgySessions(liveIDs map[string]bool) {
	o.EndExitedAgySessionsForOrigin("", liveIDs)
}

// EndExitedAgySessionsForOrigin ends active Antigravity sessions belonging to origin whose conversation ID is not in liveIDs.
func (o *Office) EndExitedAgySessionsForOrigin(origin string, liveIDs map[string]bool) {
	nowMs := time.Now().UnixMilli()
	var events []any

	o.mu.Lock()
	for _, s := range o.sessions {
		if s.State != "active" || s.Origin != origin {
			continue
		}
		rawID := s.ID
		if origin != "" {
			if !strings.HasPrefix(rawID, origin+"/") {
				continue
			}
			rawID = strings.TrimPrefix(rawID, origin+"/")
		}
		cid := agy.ConversationID(rawID)
		if cid == "" || liveIDs[cid] {
			continue
		}
		o.endSessionLocked(s, "exited", nowMs)
		events = append(events, o.sessionEventLocked(s, "session_ended", nowMs))
	}
	o.mu.Unlock()

	if o.broadcast != nil {
		for _, ev := range events {
			o.broadcast(ev)
		}
	}
}

// HandleAgyLogEntry processes a parsed confirmation event from local agy's cli-*.log.
func (o *Office) HandleAgyLogEntry(ent agy.LogEntry) {
	o.HandleAgyLogEntryForOrigin("", ent)
}

// AgySessionForSurfacing resolves the active local agy session for a log step.
func (o *Office) AgySessionForSurfacing(step int) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	match := o.findAgySessionForStepLocked("", step)
	if match == nil {
		return ""
	}
	return match.ID
}

func (o *Office) findAgySessionForStepLocked(origin string, step int) *Session {
	var active []*Session
	var match *Session
	var bestAt int64 = -1
	for _, session := range o.sessions {
		if session.State != "active" || session.Client != "antigravity" || session.Origin != origin {
			continue
		}
		active = append(active, session)
		if open, ok := o.agyOpenSteps[session.ID]; ok && open.step == step && open.at > bestAt {
			match = session
			bestAt = open.at
		}
	}
	if match == nil && len(active) == 1 {
		match = active[0]
	}
	return match
}

// HandleAgyLogEntryForOrigin processes a parsed confirmation event for sessions belonging to origin.
func (o *Office) HandleAgyLogEntryForOrigin(origin string, ent agy.LogEntry) {
	if ent.Kind == "cancelled" && ent.ConversationID != "" {
		sid := agy.SessionPrefix + ent.ConversationID
		if origin != "" {
			sid = origin + "/" + sid
		}

		o.mu.Lock()
		s := o.sessions[sid]
		if s == nil || s.State != "active" || s.Client != "antigravity" || s.Origin != origin ||
			(s.Main.State != "working" && s.Main.State != "needs-you") {
			o.mu.Unlock()
			return
		}
		o.mu.Unlock()

		endEvent := map[string]any{"type": "session_turn_end", "sessionId": sid}
		if origin != "" {
			endEvent["origin"] = origin
		}
		_, _ = o.IngestEvent(endEvent)
		return
	}

	if ent.Kind == "surfacing" {
		o.mu.Lock()
		match := o.findAgySessionForStepLocked(origin, ent.Step)
		if match == nil {
			o.mu.Unlock()
			return
		}
		open := o.agyOpenSteps[match.ID]
		toolName := open.tool
		if toolName == "" {
			toolName = "tool"
		}
		summary := open.summary
		if summary == "" {
			summary = toolName
		}
		matchID := match.ID
		o.mu.Unlock()

		needsYou := map[string]any{
			"type":      "session_needs_you",
			"sessionId": matchID,
			"origin":    origin,
			"kind":      "permission",
			"toolName":  toolName,
			"summary":   summary,
		}
		_, _ = o.IngestEvent(needsYou)
		o.NotifyTerminalAsk("antigravity", needsYou)
		return
	}

	if ent.Kind == "resolved" && ent.ConversationID != "" {
		sid := agy.SessionPrefix + ent.ConversationID
		if origin != "" {
			sid = origin + "/" + sid
		}
		nowMs := time.Now().UnixMilli()
		var ev map[string]any

		o.mu.Lock()
		s := o.sessions[sid]
		if s == nil || s.State != "active" || s.Origin != origin {
			o.mu.Unlock()
			return
		}
		if open, ok := o.agyOpenSteps[sid]; ok && open.step == ent.Step {
			delete(o.agyOpenSteps, sid)
		}
		if s.Main.State == "needs-you" && s.Main.NeedsYou != nil &&
			(s.Main.NeedsYou.Kind == "permission" || s.Main.NeedsYou.Kind == "screen-menu") {
			s.Main.State = "working"
			s.Main.NeedsYou = nil
			s.Main.UpdatedAt = nowMs
			ev = o.mainEventLocked(s, "tool confirmed", nowMs)
		}
		o.mu.Unlock()

		if ev != nil && o.broadcast != nil {
			o.broadcast(ev)
		}
	}
}

// SweepStale marks inactive sessions and agents as ended/completed after staleAfter.
func (o *Office) SweepStale() {
	nowMs := time.Now().UnixMilli()
	cutoff := nowMs - o.staleAfter.Milliseconds()
	var events []any

	o.mu.Lock()
	for _, s := range o.sessions {
		if s.State == "active" && s.LastActivityAt < cutoff {
			o.endSessionLocked(s, "stale", nowMs)
			events = append(events, o.sessionEventLocked(s, "session_ended", nowMs))
		}
	}
	for _, a := range o.agents {
		if a.State == "working" && a.LastActivityAt < cutoff {
			a.State = "completed"
			a.Result = "went quiet, clocking out"
			a.CompletedAt = nowMs
			events = append(events, map[string]any{
				"type":      "agent_completed",
				"agentId":   a.ID,
				"sessionId": a.SessionID,
				"result":    a.Result,
				"timestamp": nowMs,
			})
		}
	}
	o.mu.Unlock()

	o.Status.ExpireStale(o.staleAfter)
	if o.broadcast != nil {
		for _, ev := range events {
			o.broadcast(ev)
		}
	}
}

// ApplyRegistry reconciles local ~/.claude/sessions/*.json entries with active local sessions.
func (o *Office) ApplyRegistry(entries map[string]RegistryEntry) {
	o.ApplyRegistryForOrigin("", entries)
}

// ApplyRegistryForOrigin reconciles registry entries strictly scoped to origin.
// When origin != "", only session keys prefixed with "<origin>/" are accepted.
func (o *Office) ApplyRegistryForOrigin(origin string, entries map[string]RegistryEntry) {
	if origin != "" {
		filtered := make(map[string]RegistryEntry, len(entries))
		prefix := origin + "/"
		for id, entry := range entries {
			if strings.HasPrefix(id, prefix) {
				entry.SessionID = id
				filtered[id] = entry
			}
		}
		entries = filtered
	}

	nowMs := time.Now().UnixMilli()
	var events []any

	var regReleases []struct {
		sid      string
		reason   string
		closedAt int64
	}

	o.mu.Lock()
	// End hooked Claude sessions belonging to origin whose registry entry disappeared (process exited).
	for id, s := range o.sessions {
		if s.State != "active" || s.Client != "" || s.Origin != origin {
			continue
		}
		entry, alive := entries[id]
		if !alive {
			if s.Registry != nil && s.Registry.Status == "waiting" && s.Hooked {
				regReleases = append(regReleases, struct {
					sid      string
					reason   string
					closedAt int64
				}{id, "the dialog closed in the terminal (registry: waiting -> gone)", nowMs})
			}
			if !s.Hooked {
				o.endSessionLocked(s, "exited", nowMs)
				events = append(events, o.sessionEventLocked(s, "session_ended", nowMs))
			} else if s.Registry != nil {
				s.Registry = nil
				o.endSessionLocked(s, "exited", nowMs)
				events = append(events, o.sessionEventLocked(s, "session_ended", nowMs))
			}
			continue
		}
		if s.Registry != nil && s.Registry.Status == "waiting" && entry.Status != "waiting" && s.Hooked {
			closedAt := entry.StatusUpdatedAt
			if closedAt == 0 {
				closedAt = nowMs
			}
			regReleases = append(regReleases, struct {
				sid      string
				reason   string
				closedAt int64
			}{id, "the dialog closed in the terminal (registry: waiting -> " + entry.Status + ")", closedAt})
		}
		eCopy := entry
		if s.Registry == nil || s.Registry.Status != entry.Status || s.Registry.Name != entry.Name {
			s.Registry = &eCopy
			if !s.Hooked {
				s.Main.State = registryMainState(entry.Status)
				s.Main.UpdatedAt = nowMs
			}
			events = append(events, o.sessionEventLocked(s, "session_registry", nowMs))
		}
	}

	// Add unhooked sessions discovered in registry.
	for id, entry := range entries {
		if _, exists := o.sessions[id]; exists {
			continue
		}
		eCopy := entry
		s := &Session{
			ID:             id,
			Hooked:         false,
			Origin:         origin,
			Project:        projectName("", entry.CWD),
			CWD:            entry.CWD,
			Source:         "registry",
			State:          "active",
			StartedAt:      entry.StartedAt,
			LastActivityAt: nowMs,
			Registry:       &eCopy,
			Main: SessionMain{
				State:     registryMainState(entry.Status),
				UpdatedAt: nowMs,
			},
		}
		if s.StartedAt == 0 {
			s.StartedAt = nowMs
		}
		o.sessions[id] = s
		events = append(events, o.sessionEventLocked(s, "session_started", nowMs))
	}
	o.mu.Unlock()

	if o.broadcast != nil {
		for _, ev := range events {
			o.broadcast(ev)
		}
	}
	if o.Perms != nil {
		for _, rr := range regReleases {
			closedAt := rr.closedAt
			o.Perms.ResolveSession(rr.sid, rr.reason, func(p perms.PermissionRecord) bool {
				return p.CreatedAt <= closedAt
			})
		}
	}
}

func registryMainState(status string) string {
	switch status {
	case "busy", "shell":
		return "working"
	case "waiting":
		return "needs-you"
	default:
		return "idle"
	}
}

func (o *Office) touchSessionLocked(body map[string]any, nowMs int64) *Session {
	id := clampStr(body["sessionId"], 120)
	if id == "" {
		return nil
	}
	s := o.sessions[id]
	if s == nil {
		s = o.createSessionLocked(id, body, nowMs)
		if o.broadcast != nil {
			ev := o.sessionEventLocked(s, "session_started", nowMs)
			o.mu.Unlock()
			o.broadcast(ev)
			o.mu.Lock()
		}
		return s
	}
	if !s.Hooked {
		s.Hooked = true
		s.Source = "implicit"
		s.Main = SessionMain{State: "idle", UpdatedAt: nowMs}
		s.LastActivityAt = nowMs
	}
	// Revive agy -c conversations that were ended by presence sweep.
	if s.State == "ended" && s.Reason == "exited" && strings.HasPrefix(id, "antigravity:") {
		s.State = "active"
		s.EndedAt = 0
		s.Reason = ""
		s.Source = "resume"
		s.WorklaneID = o.worklaneForSessionLocked(id, body)
		s.Main = SessionMain{State: "idle", UpdatedAt: nowMs}
		s.LastActivityAt = nowMs
	}
	if s.State == "active" {
		s.LastActivityAt = nowMs
	}
	if s.Project == "" {
		s.Project = projectName(clampStr(body["project"], 120), clampStr(body["cwd"], 400))
	}
	if s.CWD == "" {
		s.CWD = clampStr(body["cwd"], 400)
	}
	if s.Client == "" {
		s.Client = clampStr(body["client"], 40)
	}
	if s.Origin == "" {
		s.Origin = clampStr(body["origin"], 40)
	}
	if tp := clampStr(body["transcriptPath"], 400); tp != "" {
		s.TranscriptPath = tp
	}
	o.fillTranscriptModelLocked(s)
	if pid, ok := toInt(body["pid"]); ok && pid > 0 {
		s.HookPID = pid
		if startMs, ok := toInt64(body["pidStartMs"]); ok && startMs > 0 {
			s.HookPIDStartMs = startMs
		}
	}
	return s
}

// ApplyCompanionTaskBoard stores or removes a task board reported by a client companion.
// Any sessionID not prefixed with "<origin>/" is ignored.
func (o *Office) ApplyCompanionTaskBoard(origin, sessionID string, board *TaskBoard) {
	if origin == "" || !strings.HasPrefix(sessionID, origin+"/") {
		return
	}
	o.mu.Lock()
	if board == nil || len(board.Tasks) == 0 {
		delete(o.companionBoards, sessionID)
	} else {
		b := *board
		b.SessionID = sessionID
		o.companionBoards[sessionID] = b
	}
	o.mu.Unlock()
}

// SweepDeadPIDs ends active client sessions (origin != "") whose recorded HookPID is no longer alive
// (or whose start time changed), only while that origin's companion is offline.
// Main-user sessions (origin == "") are never ended by PID fallback.
func (o *Office) SweepDeadPIDs(isCompanionOnline func(origin string) bool, probe func(pid int, expectedStartMs int64) bool) {
	if probe == nil {
		probe = ProcessMatches
	}
	nowMs := time.Now().UnixMilli()
	var events []any

	o.mu.Lock()
	for _, s := range o.sessions {
		if s.State != "active" || s.Origin == "" || s.HookPID <= 0 {
			continue
		}
		if isCompanionOnline != nil && isCompanionOnline(s.Origin) {
			continue
		}
		if !probe(s.HookPID, s.HookPIDStartMs) {
			o.endSessionLocked(s, "exited", nowMs)
			events = append(events, o.sessionEventLocked(s, "session_ended", nowMs))
		}
	}
	o.mu.Unlock()

	if o.broadcast != nil {
		for _, ev := range events {
			o.broadcast(ev)
		}
	}
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		return int64(x), true
	default:
		return 0, false
	}
}

func (o *Office) createSessionLocked(id string, body map[string]any, nowMs int64) *Session {
	cwd := clampStr(body["cwd"], 400)
	src := clampStr(body["source"], 40)
	if src == "" {
		src = "implicit"
	}
	s := &Session{
		ID:             id,
		WorklaneID:     o.worklaneForSessionLocked(id, body),
		Hooked:         true,
		Project:        projectName(clampStr(body["project"], 120), cwd),
		CWD:            cwd,
		Source:         src,
		State:          "active",
		Model:          clampStr(body["model"], 80),
		Title:          clampStr(body["title"], 200),
		Client:         clampStr(body["client"], 40),
		Origin:         clampStr(body["origin"], 40),
		TranscriptPath: clampStr(body["transcriptPath"], 400),
		StartedAt:      nowMs,
		LastActivityAt: nowMs,
		Main:           SessionMain{State: "idle", UpdatedAt: nowMs},
		Controllable:   o.isControllableLocked(id),
		Stoppable:      o.isControllableLocked(id),
	}
	if pid, ok := toInt(body["pid"]); ok && pid > 0 {
		s.HookPID = pid
		if startMs, ok := toInt64(body["pidStartMs"]); ok && startMs > 0 {
			s.HookPIDStartMs = startMs
		}
	}
	o.sessions[id] = s
	o.fillTranscriptModelLocked(s)
	return s
}

func (o *Office) worklaneForSessionLocked(id string, body map[string]any) string {
	if clampStr(body["origin"], 40) != "" || o.WorklaneFor == nil {
		return ""
	}
	return clampStr(o.WorklaneFor(id), 80)
}

func (o *Office) fillTranscriptModelLocked(s *Session) {
	if s == nil || s.Model != "" || s.TranscriptPath == "" || s.Origin != "" {
		return
	}
	if s.Client != "" && s.Client != "claude" {
		return
	}
	now := time.Now().UnixMilli()
	if s.transcriptModelCheckedAt != 0 && now-s.transcriptModelCheckedAt < 30_000 {
		return
	}
	s.transcriptModelCheckedAt = now
	if model := transcript.LastAssistantModel(s.TranscriptPath, o.transcriptRoots); model != "" {
		s.Model = model
	}
}

func (o *Office) endSessionLocked(s *Session, reason string, nowMs int64) {
	s.State = "ended"
	s.EndedAt = nowMs
	s.Reason = reason
	s.Main.State = "idle"
	s.Main.NeedsYou = nil
	s.Main.UpdatedAt = nowMs
	for _, a := range o.agents {
		if a.SessionID == s.ID && a.State != "completed" {
			a.State = "completed"
			a.Result = "session ended"
			a.CompletedAt = nowMs
		}
	}
}

func (o *Office) spawnAgentLocked(raw map[string]any, sess *Session, nowMs int64) *Agent {
	id := clampStr(raw["id"], 120)
	if id == "" {
		o.agentSeq++
		id = fmt.Sprintf("agent-%d", o.agentSeq)
	}
	name := clampStr(raw["name"], 80)
	role := clampStr(raw["role"], 80)
	if role == "" {
		role = "general-purpose"
	}
	if name == "" {
		name = role
	}
	sid := ""
	proj := ""
	orig := ""
	if sess != nil {
		sid = sess.ID
		proj = sess.Project
		orig = sess.Origin
	}
	ag := &Agent{
		ID:               id,
		Name:             name,
		Role:             role,
		Task:             clampStr(raw["task"], 400),
		State:            "working",
		SessionID:        sid,
		Origin:           orig,
		ParentID:         clampStr(raw["parentId"], 120),
		ParentSubagentID: clampStr(raw["parentSubagentId"], 120),
		AgentType:        clampStr(raw["agentType"], 80),
		Project:          proj,
		SpawnedAt:        nowMs,
		LastActivityAt:   nowMs,
	}
	o.agents[id] = ag
	return ag
}

func (o *Office) agentBelongsToOriginLocked(ag *Agent, origin string) bool {
	if ag == nil {
		return false
	}
	if ag.Origin != origin {
		return false
	}
	if ag.SessionID != "" {
		if s := o.sessions[ag.SessionID]; s != nil && s.Origin != origin {
			return false
		}
	}
	return true
}

func (o *Office) lookupAgentIDLocked(ref string) string {
	if ref == "" {
		return ""
	}
	if _, ok := o.agents[ref]; ok {
		return ref
	}
	if mapped, ok := o.subagentMap[ref]; ok {
		return mapped
	}
	return ""
}

func (o *Office) recordActivityLocked(id, kind, text string, at int64) {
	o.recordToolActivityLocked(id, kind, text, "", false, at)
}

func (o *Office) recordToolActivityLocked(id, kind, text, tool string, failed bool, at int64) {
	if id == "" {
		return
	}
	if tool != "" && !failed {
		if o.toolCounts[id] == nil {
			o.toolCounts[id] = make(map[string]int)
		}
		o.toolCounts[id][tool]++
	}
	if text == "" {
		return
	}
	list := append(o.activity[id], ActivityEntry{Kind: kind, Text: text, At: at, Tool: tool, Failed: failed})
	if len(list) > MaxActivityItems {
		list = list[len(list)-MaxActivityItems:]
	}
	o.activity[id] = list
}

func (o *Office) recomputeCountsLocked() {
	for _, s := range o.sessions {
		live, working := 0, 0
		for _, a := range o.agents {
			if a.SessionID == s.ID && a.Server == "" && a.State != "completed" {
				live++
				if a.State == "working" {
					working++
				}
			}
		}
		s.AgentCount = live
		s.WorkingCount = working
	}
}

func (o *Office) sessionEventLocked(s *Session, typ string, nowMs int64) map[string]any {
	return map[string]any{
		"type":           typ,
		"sessionId":      s.ID,
		"worklaneId":     s.WorklaneID,
		"hooked":         s.Hooked,
		"project":        s.Project,
		"cwd":            s.CWD,
		"source":         s.Source,
		"state":          s.State,
		"model":          s.Model,
		"title":          s.Title,
		"client":         s.Client,
		"origin":         s.Origin,
		"controllable":   s.Controllable,
		"officeHired":    s.OfficeHired,
		"stoppable":      s.Stoppable || s.Controllable || s.ModControlUntil > nowMs,
		"mention":        o.mentionNameForSession(s),
		"startedAt":      s.StartedAt,
		"lastActivityAt": s.LastActivityAt,
		"endedAt":        s.EndedAt,
		"reason":         s.Reason,
		"registry":       s.Registry,
		"main":           s.Main,
		"agentCount":     s.AgentCount,
		"workingCount":   s.WorkingCount,
		"timestamp":      nowMs,
	}
}

func (o *Office) mainEventLocked(s *Session, reason string, nowMs int64) map[string]any {
	return map[string]any{
		"type":      "session_main",
		"sessionId": s.ID,
		"project":   s.Project,
		"reason":    reason,
		"main":      s.Main,
		"timestamp": nowMs,
	}
}

func (o *Office) trimPromptText(text string) string {
	switch o.settings.LogPrompts {
	case "off":
		return ""
	case "summary":
		runes := []rune(text)
		if len(runes) > DefaultLogSummary {
			return string(runes[:DefaultLogSummary])
		}
		return text
	default:
		return text
	}
}

func projectName(project, cwd string) string {
	if project != "" {
		return project
	}
	if cwd != "" {
		return filepath.Base(cwd)
	}
	return ""
}

func toMapSlice(v any) []map[string]any {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
