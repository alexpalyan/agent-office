package tools

import (
	"encoding/json"
	"strings"
)

// AgyQuestionTools lists agy tools that put a question to the user in the terminal.
var AgyQuestionTools = map[string]bool{
	"ask_question":          true,
	"ask_for_user_feedback": true,
}

// AgyFileWriteTools lists agy tools that write/edit files (agy asks in terminal even after allow).
var AgyFileWriteTools = map[string]bool{
	"write_file":                 true,
	"write_to_file":              true,
	"create_file":                true,
	"edit_file":                  true,
	"replace":                    true,
	"replace_file_content":       true,
	"multi_replace_file_content": true,
	"apply_edits":                true,
	"delete_file":                true,
	"delete_directory":           true,
	"edit_notebook":              true,
}

// AgyPassThroughTools lists agy tools that never wait on an office permission decision.
var AgyPassThroughTools = map[string]bool{
	"schedule":              true,
	"manage_task":           true,
	"update_steps":          true,
	"view_file":             true,
	"view_file_outline":     true,
	"view_code_item":        true,
	"read_file":             true,
	"read_many_files":       true,
	"list_dir":              true,
	"list_directory":        true,
	"grep_search":           true,
	"find_by_name":          true,
	"find_file":             true,
	"glob":                  true,
	"search_file_content":   true,
	"codebase_search":       true,
	"find_all_references":   true,
	"command_status":        true,
	"read_terminal":         true,
	"search_web":            true,
	"ask_for_user_feedback": true,
	"ask_question":          true,
	"notify_user":           true,
	"task_boundary":         true,
}

// AgyDescribeCall extracts a one-line summary and full detail for an agy tool call.
func AgyDescribeCall(tool string, args map[string]any) (summary, detail string) {
	pick := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := args[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	cmd := pick("CommandLine", "commandLine", "command", "cmd")
	file := pick("Path", "TargetFile", "targetFile", "AbsolutePath", "absolutePath", "file_path", "filePath", "path")
	url := pick("Url", "url", "URL")

	main := cmd
	if main == "" {
		main = file
	}
	if main == "" {
		main = url
	}
	detail = main
	if detail == "" && len(args) > 0 {
		if b, err := json.Marshal(args); err == nil && string(b) != "{}" {
			detail = string(b)
		}
	}
	if main != "" {
		summary = strings.SplitN(main, "\n", 2)[0]
	} else {
		summary = ToolStatus(tool, args)
	}
	return Short(summary, 120), Short(detail, 400)
}

// AgyStatus formats the working status line for an agy tool call.
func AgyStatus(tool string, args map[string]any) string {
	status := ToolStatus(tool, args)
	if !strings.HasSuffix(status, " ") {
		return status
	}
	summary, _ := AgyDescribeCall(tool, args)
	if summary != "" && strings.TrimSpace(summary) != strings.TrimSpace(status) {
		if name := FolderName(summary); name != "" {
			return status + name
		}
	}
	return strings.TrimRight(status, " ")
}

// TranslateAntigravity converts a raw Antigravity CLI (agy) hook payload into office events.
func TranslateAntigravity(p map[string]any, event string, askOffice bool) []map[string]any {
	if p == nil || event == "" {
		return nil
	}
	sid := Short(p["conversationId"], 200)
	if sid == "" {
		return nil
	}
	cwd := ""
	if paths, ok := p["workspacePaths"].([]any); ok && len(paths) > 0 {
		cwd = Short(paths[0], 400)
	}
	base := SessionBase("antigravity", sid, cwd, Short(p["transcriptPath"], 400))

	toolCall, _ := p["toolCall"].(map[string]any)
	tool := Short(toolCall["name"], 80)
	args, _ := toolCall["args"].(map[string]any)

	var step *int
	if s, ok := p["stepIdx"].(float64); ok && s == float64(int(s)) {
		v := int(s)
		step = &v
	}

	switch event {
	case "SessionStart":
		fields := map[string]any{"source": "startup"}
		if m := Short(p["modelName"], 80); m != "" {
			fields["model"] = m
		}
		return []map[string]any{cloneBase(base, "session_started", fields)}

	case "PreInvocation":
		var out []map[string]any
		if prompt := Short(p["lastUserInput"], 2000); prompt != "" {
			out = append(out, cloneBase(base, "session_prompt", map[string]any{"text": prompt}))
		}
		out = append(out, cloneBase(base, "agent_working", map[string]any{"status": "thinking"}))
		if model := Short(p["modelName"], 80); model != "" {
			out = append(out, cloneBase(base, "session_model", map[string]any{"model": model}))
		}
		return out

	case "PreToolUse":
		summary, detail := AgyDescribeCall(tool, args)
		workFields := map[string]any{
			"status": AgyStatus(tool, args),
			"tool":   tool,
		}
		if step != nil {
			workFields["step"] = *step
			if summary != "" {
				workFields["summary"] = summary
			}
		}
		working := cloneBase(base, "agent_working", workFields)
		if AgyQuestionTools[tool] {
			fields := map[string]any{
				"kind":     "agent-input",
				"toolName": tool,
				"summary":  AgyQuestionText(args),
			}
			if qs := AgyQuestionsOf(args); len(qs) > 0 {
				fields["questions"] = qs
			}
			return []map[string]any{
				working,
				cloneBase(base, "session_needs_you", fields),
			}
		}
		if !askOffice || AgyPassThroughTools[tool] {
			return []map[string]any{working}
		}
		permTool := tool
		if permTool == "" {
			permTool = "tool"
		}
		return []map[string]any{
			working,
			cloneBase(base, "session_needs_you", map[string]any{
				"kind":       "permission",
				"toolName":   permTool,
				"summary":    summary,
				"detail":     detail,
				"answerable": true,
			}),
		}

	case "PostToolUse":
		if errMsg := Short(p["error"], 120); errMsg != "" {
			tName := tool
			if tName == "" {
				tName = "tool"
			}
			fields := map[string]any{
				"status": "failed: " + tName + " — " + errMsg,
				"failed": true,
				"tool":   tool,
			}
			if step != nil {
				fields["step"] = *step
			}
			return []map[string]any{cloneBase(base, "agent_working", fields)}
		}
		doneFields := map[string]any{"toolName": tool}
		if step != nil {
			doneFields["step"] = *step
		}
		doneEv := cloneBase(base, "session_tool_done", doneFields)
		if AgyQuestionTools[tool] {
			return []map[string]any{doneEv, cloneBase(base, "agent_working", map[string]any{"status": "thinking"})}
		}
		return []map[string]any{doneEv}

	case "Stop":
		if errMsg := Short(p["error"], 400); errMsg != "" {
			return []map[string]any{
				cloneBase(base, "session_error", map[string]any{"error": "agy_error", "detail": errMsg}),
			}
		}
		return []map[string]any{cloneBase(base, "session_turn_end", nil)}

	default:
		return nil
	}
}

// AgyQuestionsOf extracts structured questions from ask_question args.
func AgyQuestionsOf(args map[string]any) []map[string]any {
	rawList, ok := args["questions"].([]any)
	if !ok || len(rawList) == 0 {
		return nil
	}
	var out []map[string]any
	for _, item := range rawList {
		qMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		qText, _ := qMap["question"].(string)
		if strings.TrimSpace(qText) == "" {
			continue
		}
		var opts []string
		if rawOpts, ok := qMap["options"].([]any); ok {
			for _, o := range rawOpts {
				if s, ok := o.(string); ok {
					opts = append(opts, s)
				}
			}
		}
		if opts == nil {
			opts = []string{}
		}
		entry := map[string]any{
			"question": qText,
			"options":  opts,
		}
		if ms, ok := qMap["is_multi_select"].(bool); ok && ms {
			entry["multiSelect"] = true
		}
		out = append(out, entry)
	}
	return out
}

// AgyQuestionText returns the one-line label for an agy question tool call.
func AgyQuestionText(args map[string]any) string {
	if qs := AgyQuestionsOf(args); len(qs) > 0 {
		if q, _ := qs[0]["question"].(string); strings.TrimSpace(q) != "" {
			return Short(strings.SplitN(strings.TrimSpace(q), "\n", 2)[0], 120)
		}
	}
	for _, k := range []string{"Question", "question", "Prompt", "prompt", "Message", "message", "Title", "title"} {
		if s, ok := args[k].(string); ok && strings.TrimSpace(s) != "" {
			return Short(strings.SplitN(strings.TrimSpace(s), "\n", 2)[0], 120)
		}
	}
	for _, v := range args {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return Short(strings.SplitN(strings.TrimSpace(s), "\n", 2)[0], 120)
		}
	}
	return "Antigravity asks you something"
}
