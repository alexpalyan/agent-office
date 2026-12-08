package tools

import "strings"

var codexRoleAliases = map[string]string{
	"explore":             "Explore",
	"explorer":            "Explore",
	"general":             "general-purpose",
	"general-purpose":     "general-purpose",
	"worker":              "general-purpose",
	"default":             "general-purpose",
	"reviewer":            "code-reviewer",
	"code-reviewer":       "code-reviewer",
	"frontend":            "frontend-developer",
	"frontend-developer":  "frontend-developer",
	"fullstack":           "fullstack-developer",
	"fullstack-developer": "fullstack-developer",
	"tester":              "test-engineer",
	"test-engineer":       "test-engineer",
	"security":            "security-auditor",
	"security-auditor":    "security-auditor",
	"architect":           "architect-reviewer",
	"architect-reviewer":  "architect-reviewer",
	"devops":              "devops-engineer",
	"devops-engineer":     "devops-engineer",
	"dba":                 "database-architect",
	"database-architect":  "database-architect",
	"typescript":          "typescript-pro",
	"typescript-pro":      "typescript-pro",
	"ai":                  "ai-engineer",
	"ai-engineer":         "ai-engineer",
	"debugger":            "debugger",
}

// CodexRoleFor maps a Codex agent_type to an office role.
func CodexRoleFor(agentType string) string {
	key := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(agentType)), "_", "-")
	if r, ok := codexRoleAliases[key]; ok {
		return r
	}
	return "general-purpose"
}

// TranslateCodex converts a raw Codex CLI hook payload into office events.
func TranslateCodex(p map[string]any, event string, askOffice bool) []map[string]any {
	if p == nil {
		return nil
	}
	sid := Short(p["session_id"], 200)
	if sid == "" {
		return nil
	}
	name := event
	if name == "" {
		name = Short(p["hook_event_name"], 80)
	}
	cwd := Short(p["cwd"], 400)
	tp := Short(p["transcript_path"], 400)
	base := SessionBase("codex", sid, cwd, tp)

	model := Short(p["model"], 80)
	sub := Short(p["agent_id"], 100)
	agentID := ""
	if sub != "" {
		agentID = "codex:" + sub
	}
	tool := Short(p["tool_name"], 80)
	toolInput, _ := p["tool_input"].(map[string]any)

	withModel := func(events []map[string]any) []map[string]any {
		if model != "" && sub == "" {
			return append(events, cloneBase(base, "session_model", map[string]any{"model": model}))
		}
		return events
	}

	switch name {
	case "SessionStart":
		src := Short(p["source"], 20)
		if src == "" {
			src = "startup"
		}
		fields := map[string]any{"source": src}
		if model != "" {
			fields["model"] = model
		}
		return []map[string]any{cloneBase(base, "session_started", fields)}

	case "SessionEnd":
		reason := Short(p["reason"], 40)
		if reason == "" {
			reason = "other"
		}
		return []map[string]any{cloneBase(base, "session_ended", map[string]any{"reason": reason})}

	case "UserPromptSubmit":
		return withModel([]map[string]any{
			cloneBase(base, "session_prompt", map[string]any{"text": Short(p["prompt"], 2000)}),
		})

	case "PreToolUse":
		fields := map[string]any{"status": ToolStatus(tool, toolInput), "tool": tool}
		if agentID != "" {
			fields["agentId"] = agentID
		}
		return withModel([]map[string]any{cloneBase(base, "agent_working", fields)})

	case "PostToolUse":
		fields := map[string]any{"toolName": tool}
		if agentID != "" {
			fields["agentId"] = agentID
		}
		return []map[string]any{cloneBase(base, "session_tool_done", fields)}

	case "PermissionRequest":
		summary := "Codex needs your OK"
		if tool != "" {
			summary = tool + " needs your OK in Codex"
		}
		fields := map[string]any{
			"kind":     "permission",
			"toolName": tool,
			"summary":  summary,
			"detail":   codexPermissionDetail(toolInput),
		}
		if askOffice {
			fields["answerable"] = true
		}
		if agentID != "" {
			fields["agentId"] = agentID
		}
		return []map[string]any{cloneBase(base, "session_needs_you", fields)}

	case "Stop":
		return withModel([]map[string]any{
			cloneBase(base, "session_turn_end", map[string]any{"text": Short(p["last_assistant_message"], 2000)}),
		})

	case "Interrupt":
		return []map[string]any{cloneBase(base, "session_turn_end", nil)}

	case "PreCompact", "PostCompact":
		phase := "post"
		if name == "PreCompact" {
			phase = "pre"
		}
		return []map[string]any{
			cloneBase(base, "session_compact", map[string]any{"phase": phase, "trigger": Short(p["trigger"], 20)}),
		}

	case "SubagentStart":
		if agentID == "" {
			return nil
		}
		agType := Short(p["agent_type"], 80)
		agName := Short(p["agent_type"], 40)
		if agName == "" {
			agName = "Codex agent"
		}
		return []map[string]any{
			cloneBase(base, "agent_spawned", map[string]any{
				"agent": map[string]any{
					"id":        agentID,
					"name":      agName,
					"role":      CodexRoleFor(agType),
					"agentType": agType,
				},
			}),
		}

	case "SubagentStop":
		if agentID == "" {
			return nil
		}
		return []map[string]any{
			cloneBase(base, "agent_completed", map[string]any{
				"agentId": agentID,
				"result":  Short(p["last_assistant_message"], 2000),
			}),
		}

	default:
		return nil
	}
}

// codexPermissionDetail extracts only a short command or path from tool_input.
// Arbitrary payloads are deliberately omitted to avoid exposing full inputs.
func codexPermissionDetail(input map[string]any) string {
	for _, key := range []string{"command", "cmd", "path", "file_path", "target_file", "filename", "url"} {
		if value, ok := input[key].(string); ok && strings.TrimSpace(value) != "" {
			return Short(strings.TrimSpace(value), 400)
		}
	}
	return ""
}
