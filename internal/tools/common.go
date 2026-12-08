package tools

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Short truncates a string value to at most maxRunes runes, returning "" for non-strings.
func Short(val any, maxRunes int) string {
	s, ok := val.(string)
	if !ok || s == "" {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = 200
	}
	runes := []rune(s)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return s
}

// FolderName extracts the trailing folder name from a path ("/a/b/demo-app/" -> "demo-app").
func FolderName(cwd string) string {
	trimmed := strings.TrimRight(cwd, `/\`)
	if trimmed == "" {
		return ""
	}
	// Support both slash styles regardless of OS.
	idx := strings.LastIndexAny(trimmed, `/\`)
	if idx >= 0 && idx+1 < len(trimmed) {
		return trimmed[idx+1:]
	}
	return filepath.Base(trimmed)
}

// SessionBase builds the common identity fields for translated tool events.
func SessionBase(client, nativeID, cwd, transcriptPath string) map[string]any {
	sid := client + ":" + nativeID
	if runes := []rune(sid); len(runes) > 200 {
		sid = string(runes[:200])
	}
	base := map[string]any{
		"sessionId": sid,
		"client":    client,
	}
	if dir := Short(cwd, 400); dir != "" {
		base["cwd"] = dir
		if proj := FolderName(dir); proj != "" {
			base["project"] = proj
		}
	}
	if tp := Short(transcriptPath, 400); tp != "" {
		base["transcriptPath"] = tp
	}
	return base
}

// ToolStatus formats a human-readable status line for a tool call.
func ToolStatus(tool string, input map[string]any) string {
	pickFile := func() string {
		for _, k := range []string{"file_path", "path", "filePath"} {
			if s := Short(input[k], 400); s != "" {
				return FolderName(s)
			}
		}
		return ""
	}

	switch tool {
	case "Bash", "shell", "run_shell_command", "bash", "Shell":
		cmd := Short(input["command"], 60)
		if cmd == "" {
			cmd = Short(input["cmd"], 60)
		}
		if cmd == "" {
			cmd = Short(input["description"], 60)
		}
		return "running: " + cmd
	case "Read", "read_file", "read":
		return "reading " + pickFile()
	case "Write", "write_file", "write":
		return "writing " + pickFile()
	case "Edit", "replace", "edit", "apply_patch":
		if f := pickFile(); f != "" {
			return "editing " + f
		}
		return "editing files"
	case "Grep", "grep", "search_file_content":
		return fmt.Sprintf("searching for '%s'", Short(input["pattern"], 30))
	default:
		name := tool
		if name == "" {
			name = "a tool"
		}
		return "using " + Short(name, 40)
	}
}

// Translate dispatches a raw hook payload to the named tool adapter.
// Recovers from any unexpected panic (matching safely() in Node), keeping ok=true
// for known tools so /hook/:tool answers 204 instead of 404.
func Translate(tool string, payload map[string]any, event string, askOffice bool) (events []map[string]any, ok bool) {
	switch tool {
	case "codex":
		return safelyCall(func() []map[string]any { return TranslateCodex(payload, event, askOffice) }), true
	case "antigravity":
		return safelyCall(func() []map[string]any { return TranslateAntigravity(payload, event, askOffice) }), true
	case "gemini":
		return safelyCall(func() []map[string]any { return TranslateGemini(payload, event) }), true
	default:
		return nil, false
	}
}

func safelyCall(fn func() []map[string]any) (events []map[string]any) {
	defer func() {
		if r := recover(); r != nil {
			events = nil
		}
	}()
	return fn()
}

func cloneBase(base map[string]any, typ string, fields map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(fields)+1)
	for k, v := range base {
		out[k] = v
	}
	out["type"] = typ
	for k, v := range fields {
		if v != nil {
			out[k] = v
		}
	}
	return out
}
