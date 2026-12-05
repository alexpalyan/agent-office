package tools

// TranslateGemini converts a raw Gemini CLI hook payload into office events.
func TranslateGemini(p map[string]any, event string) []map[string]any {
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
	base := SessionBase("gemini", sid, Short(p["cwd"], 400), "")
	tool := Short(p["tool_name"], 80)
	toolInput, _ := p["tool_input"].(map[string]any)

	switch name {
	case "SessionStart":
		src := Short(p["source"], 20)
		if src == "" {
			src = "startup"
		}
		fields := map[string]any{"source": src}
		if model := Short(p["model"], 80); model != "" {
			fields["model"] = model
		}
		return []map[string]any{cloneBase(base, "session_started", fields)}

	case "SessionEnd":
		reason := Short(p["reason"], 40)
		if reason == "" {
			reason = "other"
		}
		return []map[string]any{cloneBase(base, "session_ended", map[string]any{"reason": reason})}

	case "BeforeAgent":
		return []map[string]any{cloneBase(base, "session_prompt", map[string]any{"text": Short(p["prompt"], 2000)})}

	case "BeforeModel":
		req, _ := p["llm_request"].(map[string]any)
		model := Short(req["model"], 80)
		if model == "" {
			return nil
		}
		return []map[string]any{cloneBase(base, "session_model", map[string]any{"model": model})}

	case "AfterAgent":
		return []map[string]any{cloneBase(base, "session_turn_end", map[string]any{"text": Short(p["prompt_response"], 2000)})}

	case "BeforeTool":
		return []map[string]any{
			cloneBase(base, "agent_working", map[string]any{"status": ToolStatus(tool, toolInput), "tool": tool}),
		}

	case "AfterTool":
		if respMap, ok := p["tool_response"].(map[string]any); ok {
			if errMsg := Short(respMap["error"], 120); errMsg != "" {
				tName := tool
				if tName == "" {
					tName = "tool"
				}
				return []map[string]any{
					cloneBase(base, "agent_working", map[string]any{
						"status": "failed: " + tName + " — " + errMsg,
						"failed": true,
						"tool":   tool,
					}),
				}
			}
		}
		return []map[string]any{cloneBase(base, "session_tool_done", map[string]any{"toolName": tool})}

	case "Notification":
		if p["notification_type"] != "ToolPermission" {
			return nil
		}
		details, _ := p["details"].(map[string]any)
		summary := Short(p["message"], 200)
		if summary == "" {
			summary = "Gemini CLI needs your OK"
		}
		return []map[string]any{
			cloneBase(base, "session_needs_you", map[string]any{
				"kind":     "permission",
				"toolName": Short(details["tool_name"], 80),
				"summary":  summary,
			}),
		}

	case "PreCompress":
		return []map[string]any{
			cloneBase(base, "session_compact", map[string]any{"phase": "pre", "trigger": Short(p["trigger"], 20)}),
		}

	default:
		return nil
	}
}
