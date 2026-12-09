package hook

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/tools"
)

var (
	taskIDRe     = regexp.MustCompile(`<task-id>\s*([^<\s]+)\s*</task-id>`)
	taskStatusRe = regexp.MustCompile(`<status>\s*([^<\s]+)\s*</status>`)
	taskSumRe    = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
)

var claudeNotificationKinds = map[string]string{
	"permission_prompt":          "permission",
	"idle_prompt":                "idle",
	"quota_auto_resume_fired":    "quota",
	"quota_auto_resume_stale":    "quota",
	"quota_auto_resume_disabled": "quota",
	"agent_needs_input":          "agent-input",
}

// RunClaude processes a Claude Code hook payload from stdin and writes any hook output to stdout.
// Never panics and always leaves the tool unblocked on errors.
func RunClaude(c *Client, stdin io.Reader, stdout io.Writer) {
	defer func() { _ = recover() }()
	if c == nil || os.Getenv("AGENT_OFFICE_RUN") == "1" {
		return
	}
	d, ok := readStdinJSON(stdin)
	if !ok {
		return
	}

	hookEvent := tools.Short(d["hook_event_name"], 80)
	toolName := tools.Short(d["tool_name"], 80)
	sid := tools.Short(d["session_id"], 200)
	updateZenttyPane(c, sid, "claude", hookEvent == "SessionEnd")
	cwd := tools.Short(d["cwd"], 400)
	proj := ""
	if cwd != "" {
		proj = tools.FolderName(cwd)
	}
	tp := tools.Short(d["transcript_path"], 400)
	subAgentID := tools.Short(d["agent_id"], 120)

	addSessionFields := func(ev map[string]any) {
		if sid != "" {
			ev["sessionId"] = sid
		}
		if proj != "" {
			ev["project"] = proj
		}
		if cwd != "" {
			ev["cwd"] = cwd
		}
		if tp != "" {
			ev["transcriptPath"] = tp
		}
		if sid != "" {
			if regPID, regStartMs, ok := lookupClaudeSessionPID(c.ClaudeDir, sid); ok {
				ev["pid"] = regPID
				if regStartMs > 0 {
					ev["pidStartMs"] = regStartMs
				}
			}
		}
	}

	postEvent := func(ev map[string]any, timeout time.Duration) (int, []byte, error) {
		addSessionFields(ev)
		body, err := json.Marshal(ev)
		if err != nil {
			return 0, nil, err
		}
		return c.DoSigned(http.MethodPost, "/event", body, timeout)
	}

	switch hookEvent {
	case "SessionStart":
		if sid == "" {
			return
		}
		src := tools.Short(d["source"], 40)
		if src == "" {
			src = "startup"
		}
		ev := map[string]any{"type": "session_started", "source": src}
		if m := tools.Short(d["model"], 80); m != "" {
			ev["model"] = m
		}
		if t := tools.Short(d["session_title"], 120); t != "" {
			ev["title"] = t
		}
		_, _, _ = postEvent(ev, DefaultTimeout)

	case "SessionEnd":
		if sid == "" {
			return
		}
		reason := tools.Short(d["reason"], 40)
		if reason == "" {
			reason = "other"
		}
		_, _, _ = postEvent(map[string]any{"type": "session_ended", "reason": reason}, DefaultTimeout)

	case "SubagentStart":
		agID := tools.Short(d["agent_id"], 120)
		agType := tools.Short(d["agent_type"], 80)
		if agID != "" && agType != "" {
			_, _, _ = postEvent(map[string]any{
				"type":       "agent_started",
				"subagentId": agID,
				"agentType":  agType,
			}, DefaultTimeout)
		}

	case "SubagentStop":
		agID := tools.Short(d["agent_id"], 120)
		agType := tools.Short(d["agent_type"], 80)
		if agID != "" && agType != "" {
			res := tools.Short(d["last_assistant_message"], 120)
			if res == "" {
				res = "done"
			}
			ev := map[string]any{
				"type":    "agent_completed",
				"agentId": agID,
				"result":  res,
			}
			if atp := tools.Short(d["agent_transcript_path"], 400); atp != "" {
				ev["agentTranscriptPath"] = atp
			}
			_, _, _ = postEvent(ev, DefaultTimeout)
		}

	case "UserPromptSubmit":
		if sid == "" {
			return
		}
		prompt := tools.Short(d["prompt"], 2000)
		ev := map[string]any{"type": "session_prompt", "text": prompt}
		if strings.HasPrefix(strings.TrimSpace(prompt), "<task-notification>") {
			ev["isWakeup"] = true
			if m := taskIDRe.FindStringSubmatch(prompt); m != nil {
				ev["wakeupAgentId"] = tools.Short(m[1], 80)
			}
			if m := taskStatusRe.FindStringSubmatch(prompt); m != nil {
				ev["wakeupStatus"] = tools.Short(m[1], 40)
			}
			if m := taskSumRe.FindStringSubmatch(prompt); m != nil {
				ev["text"] = tools.Short(oneLine(m[1]), 2000)
			} else {
				ev["text"] = "a background task finished"
			}
		}
		_, _, _ = postEvent(ev, DefaultTimeout)

	case "Stop":
		if sid == "" {
			return
		}
		ev := map[string]any{
			"type":           "session_turn_end",
			"text":           tools.Short(d["last_assistant_message"], 2000),
			"stopHookActive": d["stop_hook_active"] == true,
		}
		claimNonce := ""
		if c.IsClient || hasPromptMarker(c.HomeDir, sid) {
			if n, err := auth.RandomHex(16); err == nil {
				claimNonce = n
				ev["claim"] = true
				ev["nonce"] = claimNonce
			}
		}
		status, respBytes, err := postEvent(ev, DefaultTimeout)
		if err != nil || status != http.StatusOK || claimNonce == "" {
			return
		}
		writeStopPromptDecision(stdout, c.Token, claimNonce, respBytes)

	case "PermissionRequest":
		if sid == "" {
			return
		}
		name := toolName
		if name == "" {
			name = "tool"
		}
		inp, _ := d["tool_input"].(map[string]any)
		ev := map[string]any{
			"type":     "session_needs_you",
			"kind":     "permission",
			"toolName": name,
			"summary":  permissionSummary(name, inp),
			"callKey":  CallKey(name, d["tool_input"]),
		}
		if subAgentID != "" {
			ev["agentId"] = subAgentID
		}
		answerMarker := filepath.Join(c.HomeDir, "answer-permissions")
		_, err := os.Stat(answerMarker)
		answerable := err == nil
		var nonce string
		var origSuggestions []any
		if answerable {
			nonce, _ = auth.RandomHex(16)
			permMode := tools.Short(d["permission_mode"], 40)
			if permMode == "" {
				permMode = "default"
			}
			ev["answerable"] = true
			ev["permissionMode"] = permMode
			ev["nonce"] = nonce
			ev["detail"] = permissionDetail(name, inp)
			if rawSug, ok := d["permission_suggestions"].([]any); ok {
				for _, s := range rawSug {
					if m, ok := s.(map[string]any); ok {
						origSuggestions = append(origSuggestions, m)
						if len(origSuggestions) >= 4 {
							break
						}
					}
				}
			}
			if origSuggestions == nil {
				origSuggestions = []any{}
			}
			ev["suggestions"] = origSuggestions
		}
		status, respBytes, postErr := postEvent(ev, DefaultTimeout)
		if postErr != nil || status != http.StatusOK || !answerable || nonce == "" {
			return
		}
		var openResp struct {
			PermissionID string `json:"permissionId"`
		}
		if json.Unmarshal(respBytes, &openResp) != nil || openResp.PermissionID == "" {
			return
		}
		dec, ok := c.PollPermission(openResp.PermissionID, nonce, 10*time.Minute)
		if !ok {
			return
		}
		var decObj map[string]any
		switch dec {
		case "allow":
			decObj = map[string]any{"behavior": "allow"}
		case "allow-remember":
			// Echo ONLY the dialog's own permission_suggestions from stdin, never server JSON.
			decObj = map[string]any{"behavior": "allow", "updatedPermissions": origSuggestions}
		case "deny":
			decObj = map[string]any{"behavior": "deny", "message": "Denied from Agent Office", "interrupt": false}
		default:
			return
		}
		out, err := json.Marshal(map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName": "PermissionRequest",
				"decision":      decObj,
			},
		})
		if err == nil {
			_, _ = fmt.Fprintln(stdout, string(out))
		}

	case "Notification":
		if sid == "" {
			return
		}
		ntype := tools.Short(d["notification_type"], 40)
		kind := claudeNotificationKinds[ntype]
		if kind == "" {
			return
		}
		_, _, _ = postEvent(map[string]any{
			"type":             "session_needs_you",
			"kind":             kind,
			"notificationType": ntype,
			"message":          tools.Short(oneLine(tools.Short(d["message"], 400)), 200),
		}, DefaultTimeout)

	case "StopFailure":
		if sid == "" {
			return
		}
		detail := tools.Short(d["error_details"], 200)
		if detail == "" {
			detail = tools.Short(d["last_assistant_message"], 200)
		}
		errKind := tools.Short(d["error"], 40)
		if errKind == "" {
			errKind = "unknown"
		}
		_, _, _ = postEvent(map[string]any{
			"type":   "session_error",
			"error":  errKind,
			"detail": oneLine(detail),
		}, DefaultTimeout)

	case "PreCompact", "PostCompact":
		if sid == "" {
			return
		}
		phase := "post"
		if hookEvent == "PreCompact" {
			phase = "pre"
		}
		trig := tools.Short(d["trigger"], 20)
		if trig == "" {
			trig = "manual"
		}
		_, _, _ = postEvent(map[string]any{
			"type":    "session_compact",
			"phase":   phase,
			"trigger": trig,
		}, DefaultTimeout)

	case "PostToolBatch":
		if sid == "" {
			return
		}
		calls, _ := d["tool_calls"].([]any)
		ev := map[string]any{
			"type":  "session_tool_done",
			"batch": true,
			"count": len(calls),
		}
		if subAgentID != "" {
			ev["agentId"] = subAgentID
		}
		_, _, _ = postEvent(ev, DefaultTimeout)

	case "CwdChanged":
		if sid == "" {
			return
		}
		if newCwd := tools.Short(d["new_cwd"], 400); newCwd != "" {
			ev := map[string]any{
				"type":    "session_cwd",
				"cwd":     newCwd,
				"project": tools.FolderName(newCwd),
			}
			if oldCwd := tools.Short(d["old_cwd"], 400); oldCwd != "" {
				ev["oldCwd"] = oldCwd
			}
			_, _, _ = postEvent(ev, DefaultTimeout)
		}

	case "PostModelSwitch":
		if sid == "" {
			return
		}
		if m := tools.Short(d["to_model"], 80); m != "" {
			_, _, _ = postEvent(map[string]any{
				"type":  "session_model",
				"model": m,
			}, DefaultTimeout)
		}

	case "TaskCreated", "TaskCompleted":
		if sid == "" {
			return
		}
		typ := "task_created"
		if hookEvent == "TaskCompleted" {
			typ = "task_completed"
		}
		_, _, _ = postEvent(map[string]any{
			"type":    typ,
			"taskId":  tools.Short(d["task_id"], 80),
			"subject": tools.Short(d["task_subject"], 200),
		}, DefaultTimeout)

	case "PreToolUse":
		if toolName == "" {
			return
		}
		inp, _ := d["tool_input"].(map[string]any)
		if toolName == "Agent" || toolName == "Task" {
			desc := tools.Short(inp["description"], 80)
			if desc == "" {
				desc = tools.Short(inp["prompt"], 80)
			}
			if desc == "" {
				desc = "Working on task"
			}
			subType := tools.Short(inp["subagent_type"], 80)
			if subType == "" {
				subType = tools.Short(inp["agent_type"], 80)
			}
			if subType == "" {
				subType = "general-purpose"
			}
			tuid := tools.Short(d["tool_use_id"], 80)
			agID := "agent-" + tuid
			if tuid == "" {
				agID = "agent-" + subType
			}
			ag := map[string]any{
				"id":        agID,
				"name":      subType,
				"role":      subType,
				"task":      desc,
				"agentType": subType,
			}
			if subAgentID != "" {
				ag["parentSubagentId"] = subAgentID
			}
			_, _, _ = postEvent(map[string]any{"type": "agent_spawned", "agent": ag}, DefaultTimeout)
			return
		}
		ev := map[string]any{
			"type":   "agent_working",
			"status": tools.ToolStatus(toolName, inp),
			"tool":   toolName,
		}
		if subAgentID != "" {
			ev["agentId"] = subAgentID
		}
		if toolName == "Bash" {
			if sigs := ClassifyBashSignals(tools.Short(inp["command"], 1000), "PreToolUse", proj, false, nil); len(sigs) > 0 {
				ev["signals"] = sigs
			}
		}
		_, _, _ = postEvent(ev, DefaultTimeout)

	case "PostToolUse":
		if toolName == "" {
			return
		}
		inp, _ := d["tool_input"].(map[string]any)
		if toolName == "Agent" || toolName == "Task" {
			tuid := tools.Short(d["tool_use_id"], 80)
			agID := ""
			if tuid != "" {
				agID = "agent-" + tuid
			}
			resp, _ := d["tool_response"].(map[string]any)
			if encoded, ok := d["tool_response"].(string); ok {
				decoder := json.NewDecoder(strings.NewReader(encoded))
				decoder.UseNumber()
				if decoder.Decode(&resp) != nil {
					resp = nil
				}
			}
			if resp != nil && (resp["status"] == "async_launched" || (inp["run_in_background"] == true && resp["status"] != "completed")) {
				subID := tools.Short(resp["agentId"], 120)
				if subID == "" {
					subID = tools.Short(resp["agent_id"], 120)
				}
				if agID != "" && subID != "" {
					_, _, _ = postEvent(map[string]any{"type": "agent_linked", "agentId": agID, "subagentId": subID}, DefaultTimeout)
				}
				return
			}
			if agID != "" {
				event := map[string]any{"type": "agent_completed", "agentId": agID, "result": "done"}
				for field, key := range map[string]string{
					"totalTokens": "tokens", "totalDurationMs": "durationMs", "totalToolUseCount": "toolUses",
				} {
					if num, ok := resp[field].(json.Number); ok {
						if value, err := num.Float64(); err == nil && value >= 0 && value < 1<<63 && value == float64(int64(value)) {
							event[key] = int64(value)
						}
					}
				}
				if model := tools.Short(resp["resolvedModel"], 80); model != "" {
					event["model"] = model
				}
				_, _, _ = postEvent(event, DefaultTimeout)
			}
			return
		}
		ev := map[string]any{
			"type":     "session_tool_done",
			"toolName": toolName,
			"callKey":  CallKey(toolName, d["tool_input"]),
		}
		if subAgentID != "" {
			ev["agentId"] = subAgentID
		}
		if toolName == "Bash" {
			resp, _ := d["tool_response"].(map[string]any)
			interrupted := resp != nil && resp["interrupted"] == true
			if sigs := ClassifyBashSignals(tools.Short(inp["command"], 1000), "PostToolUse", proj, interrupted, nil); len(sigs) > 0 {
				ev["signals"] = sigs
			}
		}
		_, _, _ = postEvent(ev, DefaultTimeout)

	case "PostToolUseFailure":
		if toolName == "" {
			return
		}
		inp, _ := d["tool_input"].(map[string]any)
		ev := map[string]any{
			"type":   "agent_working",
			"status": "failed: " + toolName,
			"failed": true,
			"tool":   toolName,
		}
		if subAgentID != "" {
			ev["agentId"] = subAgentID
		}
		if toolName == "Bash" {
			interrupted := d["is_interrupt"] == true
			if sigs := ClassifyBashSignals(tools.Short(inp["command"], 1000), "PostToolUseFailure", proj, interrupted, nil); len(sigs) > 0 {
				ev["signals"] = sigs
			}
		}
		_, _, _ = postEvent(ev, DefaultTimeout)
	}
}

// CallKey computes 16 hex chars of sha256(toolName + "\0" + canonicalJSON(input)),
// byte-for-byte compatible with call_key in hooks/agent-tracker.py.
// Note: Python rewrites scientific-notation numbers (e.g. 1e5 -> 100000.0) whereas
// Go's json.Number preserves the raw literal; Claude Code does not emit those.
func CallKey(toolName string, input any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(input); err != nil {
		return ""
	}
	blob := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	blob = bytes.ReplaceAll(blob, []byte(`\u2028`), []byte("\u2028"))
	blob = bytes.ReplaceAll(blob, []byte(`\u2029`), []byte("\u2029"))
	h := sha256.New()
	h.Write([]byte(toolName))
	h.Write([]byte{0})
	h.Write(blob)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func permissionSummary(name string, inp map[string]any) string {
	switch name {
	case "Write", "Edit", "Read", "MultiEdit", "NotebookEdit":
		p := tools.Short(inp["file_path"], 400)
		if p == "" {
			p = tools.Short(inp["notebook_path"], 400)
		}
		if f := tools.FolderName(p); f != "" {
			return f
		}
	case "Bash":
		cmd := tools.Short(inp["command"], 80)
		if cmd == "" {
			cmd = tools.Short(inp["description"], 80)
		}
		if cmd != "" {
			return oneLine(cmd)
		}
	}
	return name
}

func permissionDetail(name string, inp map[string]any) string {
	switch name {
	case "Bash":
		if s := tools.Short(inp["command"], 400); s != "" {
			return s
		}
		return tools.Short(inp["description"], 400)
	case "Write", "Edit", "Read", "MultiEdit", "NotebookEdit":
		if s := tools.Short(inp["file_path"], 400); s != "" {
			return s
		}
		return tools.Short(inp["notebook_path"], 400)
	default:
		if b, err := json.Marshal(inp); err == nil {
			return tools.Short(string(b), 400)
		}
		return ""
	}
}

func oneLine(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
}

func lookupClaudeSessionPID(claudeDir, sessionID string) (int, int64, bool) {
	if sessionID == "" {
		return 0, 0, false
	}
	if claudeDir == "" {
		claudeDir = os.Getenv("CLAUDE_CONFIG_DIR")
		if claudeDir == "" {
			if uh, err := os.UserHomeDir(); err == nil && uh != "" {
				claudeDir = filepath.Join(uh, ".claude")
			}
		}
	}
	if claudeDir == "" {
		return 0, 0, false
	}
	sessDir := filepath.Clean(filepath.Join(claudeDir, "sessions"))
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return 0, 0, false
	}
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(name, ".json") || strings.ContainsAny(name, `/\`) {
			continue
		}
		p := filepath.Join(sessDir, name)
		if filepath.Dir(p) != sessDir {
			continue
		}
		flags := os.O_RDONLY
		if runtime.GOOS != "windows" {
			flags |= syscall.O_NOFOLLOW
		}
		f, err := os.OpenFile(p, flags, 0)
		if err != nil {
			continue
		}
		st, statErr := f.Stat()
		if statErr != nil || !st.Mode().IsRegular() || st.Size() > 64*1024 {
			_ = f.Close()
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, 64*1024))
		_ = f.Close()
		if readErr != nil {
			continue
		}
		var rec struct {
			PID       int    `json:"pid"`
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(raw, &rec) == nil && rec.SessionID == sessionID && rec.PID > 0 {
			startMs, _ := state.ProcessStartTimeMs(rec.PID)
			return rec.PID, startMs, true
		}
	}
	return 0, 0, false
}
