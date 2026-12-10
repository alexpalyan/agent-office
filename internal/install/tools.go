package install

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var codexEvents = []string{
	"SessionStart", "SessionEnd", "UserPromptSubmit", "PreToolUse", "PostToolUse",
	"PermissionRequest", "PreCompact", "PostCompact", "SubagentStart", "SubagentStop",
	"Stop", "Interrupt",
}

var geminiEvents = []string{
	"SessionStart", "SessionEnd", "BeforeAgent", "AfterAgent",
	"BeforeModel", "BeforeTool", "AfterTool", "Notification", "PreCompress",
}

// InstallAgyStatusLine installs the silent Antigravity quota reporter while preserving a prior command.
func InstallAgyStatusLine(paths Paths, binPath string, dryRun bool) (Result, error) {
	res := Result{Tool: "antigravity", File: paths.AgySettings}
	orig, existed, err := readFileOptional(paths.AgySettings)
	if err != nil {
		return res, err
	}
	cfg, err := ParseOrderedObject(orig, paths.AgySettings)
	if err != nil {
		return res, err
	}
	raw, _ := cfg.Get("statusLine")
	cur, _ := raw.(*OrderedObject)
	current := ""
	if cur != nil {
		v, _ := cur.Get("command")
		current, _ = v.(string)
	}
	quoted, err := QuoteBinPath(binPath)
	if err != nil {
		return res, err
	}
	const suffix = " status-line --agent antigravity"
	ours := strings.HasSuffix(current, suffix)
	prevPath := filepath.Join(paths.OfficeHome, "statusline-prev-antigravity")
	if current != "" && !ours {
		res.Changes = append(res.Changes, "wrap statusLine (previous saved)")
	} else if !ours {
		res.Changes = append(res.Changes, "set statusLine")
	}
	if cur == nil {
		cur = NewOrderedObject()
	}
	if current != "" && !ours && !dryRun {
		prev, _, e := readFileOptional(prevPath)
		if e != nil {
			return res, e
		}
		if len(prev) == 0 {
			if err := os.MkdirAll(paths.OfficeHome, 0o700); err != nil {
				return res, err
			}
			if err := os.WriteFile(prevPath, []byte(current+"\n"), 0o600); err != nil {
				return res, err
			}
		}
	}
	cur.Set("type", "command")
	cur.Set("command", quoted+suffix)
	cur.Set("enabled", true)
	cur.Set("stack_with_default", true)
	cfg.Set("statusLine", cur)
	if existed && orderedEqual(cfg, mustParse(orig, paths.AgySettings)) {
		return res, nil
	}
	next, err := FormatOrdered(cfg)
	if err != nil {
		return res, err
	}
	res.Changed = true
	if dryRun {
		return res, nil
	}
	if err := backupOnce(paths.AgySettings, orig); err != nil {
		return res, err
	}
	if err := writeAtomic(paths.AgySettings, next); err != nil {
		return res, err
	}
	return res, nil
}

// UninstallAgyStatusLine restores the user's previous status line when Agent Office owns it.
func UninstallAgyStatusLine(paths Paths, dryRun bool) (Result, error) {
	res := Result{Tool: "antigravity", File: paths.AgySettings}
	orig, existed, err := readFileOptional(paths.AgySettings)
	if err != nil || !existed {
		return res, err
	}
	cfg, err := ParseOrderedObject(orig, paths.AgySettings)
	if err != nil {
		return res, err
	}
	raw, _ := cfg.Get("statusLine")
	cur, _ := raw.(*OrderedObject)
	if cur == nil {
		return res, nil
	}
	v, _ := cur.Get("command")
	cmd, _ := v.(string)
	if !strings.HasSuffix(cmd, " status-line --agent antigravity") {
		return res, nil
	}
	prevPath := filepath.Join(paths.OfficeHome, "statusline-prev-antigravity")
	prev, _, _ := readFileOptional(prevPath)
	if len(bytes.TrimSpace(prev)) > 0 {
		cur.Set("command", strings.TrimSpace(string(prev)))
		cur.Delete("enabled")
		cur.Delete("stack_with_default")
	} else {
		cfg.Delete("statusLine")
	}
	res.Changes = []string{"restore statusLine"}
	res.Changed = true
	if dryRun {
		return res, nil
	}
	next, err := FormatOrdered(cfg)
	if err != nil {
		return res, err
	}
	if err := writeAtomic(paths.AgySettings, next); err != nil {
		return res, err
	}
	_ = os.Remove(prevPath)
	return res, nil
}

func mustParse(data []byte, path string) *OrderedObject {
	o, _ := ParseOrderedObject(data, path)
	if o == nil {
		return NewOrderedObject()
	}
	return o
}

var antigravityEvents = []struct {
	name    string
	grouped bool
	timeout int
}{
	{"SessionStart", false, 2},
	{"PreInvocation", false, 2},
	{"PreToolUse", true, 600},
	{"PostToolUse", true, 2},
	{"Stop", false, 2},
}

// TargetFile returns the config file path for tool (codex, gemini, antigravity).
func TargetFile(tool string, paths Paths) (string, error) {
	switch tool {
	case "codex":
		return paths.CodexHooks, nil
	case "gemini":
		return paths.GeminiSettings, nil
	case "antigravity":
		return paths.AgyHooks, nil
	default:
		return "", fmt.Errorf("unknown tool: %s", tool)
	}
}

// InstallTool installs or migrates Agent Office hooks for codex, gemini, or antigravity,
// preserving existing key order and exact number literals. Never creates answer-agy-permissions.
func InstallTool(tool string, paths Paths, opts Options) (Result, error) {
	file, err := TargetFile(tool, paths)
	if err != nil {
		return Result{Tool: tool}, err
	}
	res := Result{Tool: tool, File: file}
	quoted, err := QuoteBinPath(opts.BinPath)
	if err != nil {
		return res, err
	}

	origBytes, existed, err := readFileOptional(file)
	if err != nil {
		return res, err
	}
	cfg, err := ParseOrderedObject(origBytes, file)
	if err != nil {
		return res, err
	}
	origObj, _ := ParseOrderedObject(origBytes, file)

	removed := stripToolOrdered(tool, cfg)
	added := addToolOrdered(tool, cfg, quoted)

	if orderedEqual(cfg, origObj) && existed {
		return res, nil
	}
	for _, c := range removed {
		res.Changes = append(res.Changes, "replace "+c)
	}
	if len(removed) == 0 {
		res.Changes = append(res.Changes, added...)
	}

	nextBytes, err := FormatOrdered(cfg)
	if err != nil {
		return res, err
	}
	res.Changed = true
	if tool == "codex" {
		res.Notes = append(res.Notes, "Codex requires approving updated hook commands in /hooks (trusted_hash).")
	}
	if opts.DryRun {
		return res, nil
	}
	if err := backupOnce(file, origBytes); err != nil {
		return res, err
	}
	if err := writeAtomic(file, nextBytes); err != nil {
		return res, err
	}
	return res, nil
}

// UninstallTool removes Agent Office hooks for codex, gemini, or antigravity.
func UninstallTool(tool string, paths Paths, opts Options) (Result, error) {
	file, err := TargetFile(tool, paths)
	if err != nil {
		return Result{Tool: tool}, err
	}
	res := Result{Tool: tool, File: file}

	origBytes, existed, err := readFileOptional(file)
	if err != nil || !existed {
		return res, err
	}
	cfg, err := ParseOrderedObject(origBytes, file)
	if err != nil {
		return res, err
	}
	origObj, _ := ParseOrderedObject(origBytes, file)

	removed := stripToolOrdered(tool, cfg)
	if orderedEqual(cfg, origObj) {
		return res, nil
	}
	for _, c := range removed {
		res.Changes = append(res.Changes, "remove "+c)
	}
	res.Changed = true
	if opts.DryRun {
		return res, nil
	}
	bakBytes, _, _ := readFileOptional(file + BackupSuffix)
	if bakBytes != nil {
		if bakObj, err := ParseOrderedObject(bakBytes, file); err == nil && orderedEqual(cfg, bakObj) {
			return res, writeAtomic(file, bakBytes)
		}
	}
	if cfg.Len() == 0 && bakBytes == nil {
		return res, os.Remove(file)
	}
	nextBytes, err := FormatOrdered(cfg)
	if err != nil {
		return res, err
	}
	return res, writeAtomic(file, nextBytes)
}

func stripToolOrdered(tool string, cfg *OrderedObject) []string {
	var removed []string
	if tool == "antigravity" {
		for _, name := range []string{"claude-office", "agent-office"} {
			if _, ok := cfg.Get(name); ok {
				cfg.Delete(name)
				removed = append(removed, name)
			}
		}
		return removed
	}
	rawHooks, ok := cfg.Get("hooks")
	if !ok {
		return nil
	}
	hooksObj, ok := rawHooks.(*OrderedObject)
	if !ok {
		return nil
	}
	var emptyEvents []string
	for _, p := range hooksObj.Pairs {
		ev := p.Key
		groups, ok := p.Value.([]any)
		if !ok {
			continue
		}
		var keptGroups []any
		for _, g := range groups {
			gm, ok := g.(*OrderedObject)
			if !ok {
				keptGroups = append(keptGroups, g)
				continue
			}
			rawArr, ok := gm.Get("hooks")
			arr, okArr := rawArr.([]any)
			if !ok || !okArr {
				keptGroups = append(keptGroups, g)
				continue
			}
			hasOurs := false
			for _, h := range arr {
				if hm, ok := h.(*OrderedObject); ok {
					cmdVal, _ := hm.Get("command")
					if cmd, _ := cmdVal.(string); IsOurHookCommand(cmd) {
						hasOurs = true
						break
					}
				}
			}
			if hasOurs {
				removed = append(removed, "hook "+ev)
			} else {
				keptGroups = append(keptGroups, g)
			}
		}
		if len(keptGroups) == 0 {
			emptyEvents = append(emptyEvents, ev)
		} else {
			hooksObj.Set(ev, keptGroups)
		}
	}
	for _, ev := range emptyEvents {
		hooksObj.Delete(ev)
	}
	if hooksObj.Len() == 0 {
		cfg.Delete("hooks")
	}
	return removed
}

func addToolOrdered(tool string, cfg *OrderedObject, quotedBin string) []string {
	var added []string
	if tool == "antigravity" {
		entry := NewOrderedObject()
		for _, ev := range antigravityEvents {
			handler := NewOrderedObject()
			handler.Set("type", "command")
			handler.Set("command", quotedBin+" hook antigravity "+ev.name)
			handler.Set("timeout", ev.timeout)
			if ev.grouped {
				grp := NewOrderedObject()
				grp.Set("matcher", "")
				grp.Set("hooks", []any{handler})
				entry.Set(ev.name, []any{grp})
			} else {
				entry.Set(ev.name, []any{handler})
			}
			added = append(added, "add hook "+ev.name)
		}
		cfg.Set("agent-office", entry)
		return added
	}

	rawHooks, _ := cfg.Get("hooks")
	hooksObj, _ := rawHooks.(*OrderedObject)
	if hooksObj == nil {
		hooksObj = NewOrderedObject()
	}
	events := codexEvents
	if tool == "gemini" {
		events = geminiEvents
	}
	for _, ev := range events {
		handler := NewOrderedObject()
		if tool == "gemini" {
			handler.Set("name", "agent-office")
			handler.Set("type", "command")
			handler.Set("command", quotedBin+" hook gemini")
			handler.Set("timeout", 2000)
		} else {
			handler.Set("type", "command")
			handler.Set("command", quotedBin+" hook codex")
			if ev == "PermissionRequest" {
				handler.Set("timeout", 600)
			} else {
				handler.Set("timeout", 2)
				handler.Set("async", true)
			}
			handler.Set("statusMessage", "Agent Office: "+ev)
		}
		existing, _ := hooksObj.Get(ev)
		arr, _ := existing.([]any)
		grp := NewOrderedObject()
		grp.Set("hooks", []any{handler})
		hooksObj.Set(ev, append(arr, grp))
		added = append(added, "add hook "+ev)
	}
	cfg.Set("hooks", hooksObj)
	return added
}
