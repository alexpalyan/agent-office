package install

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/alexpalyan/agent-office/internal/auth"
)

// ClaudeEvents lists all Claude Code hook events registered by Agent Office.
var ClaudeEvents = []string{
	"PreToolUse", "PostToolUse", "PostToolUseFailure", "SubagentStart", "SubagentStop",
	"SessionStart", "SessionEnd",
	"UserPromptSubmit", "Stop", "PermissionRequest", "Notification", "StopFailure",
	"PreCompact", "PostCompact", "PostToolBatch", "CwdChanged", "PostModelSwitch",
	"TaskCreated", "TaskCompleted",
	"Elicitation", "ElicitationResult", "PermissionDenied", "TeammateIdle",
}

// InstallClaude registers Agent Office hooks and statusLine in Claude's settings.json,
// preserving existing key order and exact number literals.
func InstallClaude(paths Paths, opts Options) (Result, error) {
	res := Result{Tool: "claude", File: paths.ClaudeSettings}
	quoted, err := QuoteBinPath(opts.BinPath)
	if err != nil {
		return res, err
	}
	hookCmd := quoted + " hook claude"
	statusCmd := quoted + " status-line"

	origBytes, existed, err := readFileOptional(paths.ClaudeSettings)
	if err != nil {
		return res, err
	}
	cfg, err := ParseOrderedObject(origBytes, paths.ClaudeSettings)
	if err != nil {
		return res, err
	}
	origObj, _ := ParseOrderedObject(origBytes, paths.ClaudeSettings)

	if !opts.StatusLineOnly {
		rawHooks, _ := cfg.Get("hooks")
		hooksObj, _ := rawHooks.(*OrderedObject)
		if hooksObj == nil {
			hooksObj = NewOrderedObject()
		}
		for _, ev := range ClaudeEvents {
			rawEv, _ := hooksObj.Get(ev)
			groups := normalizeOrderedGroups(rawEv)
			foundFirst := false
			var nextGroups []any
			for _, g := range groups {
				gm, ok := g.(*OrderedObject)
				if !ok {
					nextGroups = append(nextGroups, g)
					continue
				}
				rawArr, ok := gm.Get("hooks")
				arr, okArr := rawArr.([]any)
				if !ok || !okArr {
					nextGroups = append(nextGroups, g)
					continue
				}
				var keptHooks []any
				hadOurs := false
				for _, h := range arr {
					hm, ok := h.(*OrderedObject)
					if !ok {
						keptHooks = append(keptHooks, h)
						continue
					}
					cmdVal, _ := hm.Get("command")
					cmd, _ := cmdVal.(string)
					if IsOurHookCommand(cmd) {
						hadOurs = true
						if !foundFirst {
							foundFirst = true
							if cmd != hookCmd {
								res.Changes = append(res.Changes, "update hook "+ev)
							}
							hm.Set("type", "command")
							hm.Set("command", hookCmd)
							keptHooks = append(keptHooks, hm)
						} else {
							res.Changes = append(res.Changes, "remove duplicate hook "+ev)
						}
						continue
					}
					keptHooks = append(keptHooks, h)
				}
				if hadOurs && len(keptHooks) == 0 {
					continue
				}
				gm.Set("hooks", keptHooks)
				nextGroups = append(nextGroups, gm)
			}
			if !foundFirst {
				res.Changes = append(res.Changes, "add hook "+ev)
				newHook := NewOrderedObject()
				newHook.Set("type", "command")
				newHook.Set("command", hookCmd)
				newGroup := NewOrderedObject()
				newGroup.Set("matcher", "")
				newGroup.Set("hooks", []any{newHook})
				nextGroups = append(nextGroups, newGroup)
			}
			hooksObj.Set(ev, nextGroups)
		}
		cfg.Set("hooks", hooksObj)
	}

	var prevWrites [][2]string
	var prevToRemove []string
	changes, prevPath, err := migrateSubagentStatusLine(cfg, paths)
	if err != nil {
		return res, err
	}
	if len(changes) > 0 {
		res.Changes = append(res.Changes, changes...)
		if prevPath != "" {
			prevToRemove = append(prevToRemove, prevPath)
		}
	}
	if !opts.NoStatusLine {
		for _, pair := range [][3]string{{"statusLine", "statusline-prev", statusCmd}} {
			key, prevName, cmdVal := pair[0], pair[1], pair[2]
			rawCur, _ := cfg.Get(key)
			cur, _ := rawCur.(*OrderedObject)
			curCmd := ""
			if cur != nil {
				v, _ := cur.Get("command")
				curCmd, _ = v.(string)
			}
			if IsOurStatusCommand(curCmd) {
				if curCmd != cmdVal {
					cur.Set("command", cmdVal)
					res.Changes = append(res.Changes, "update "+key)
				}
				continue
			}
			if curCmd != "" {
				prevWrites = append(prevWrites, [2]string{filepath.Join(paths.OfficeHome, prevName), curCmd + "\n"})
				res.Changes = append(res.Changes, "wrap "+key+" (previous saved)")
			} else {
				res.Changes = append(res.Changes, "set "+key)
			}
			if cur == nil {
				cur = NewOrderedObject()
				cur.Set("type", "command")
				cur.Set("command", cmdVal)
				if key == "statusLine" {
					cur.Set("padding", 0)
				}
			} else {
				cur.Set("type", "command")
				cur.Set("command", cmdVal)
			}
			cfg.Set(key, cur)
		}
	}

	if orderedEqual(cfg, origObj) && existed {
		if len(prevToRemove) == 0 {
			res.Changes = nil
			return res, nil
		}
		res.Changed = true
		if opts.DryRun {
			return res, nil
		}
		for _, p := range prevToRemove {
			_ = os.Remove(p)
		}
		return res, nil
	}
	nextBytes, err := FormatOrdered(cfg)
	if err != nil {
		return res, err
	}
	res.Changed = true
	if opts.DryRun {
		return res, nil
	}
	if err := backupOnce(paths.ClaudeSettings, origBytes); err != nil {
		return res, err
	}
	if len(prevWrites) > 0 {
		if err := auth.EnsureDirPrivate(paths.OfficeHome); err != nil {
			return res, err
		}
		for _, pw := range prevWrites {
			if err := auth.WriteSecretFile(pw[0], pw[1]); err != nil {
				return res, err
			}
		}
	}
	if err := writeAtomic(paths.ClaudeSettings, nextBytes); err != nil {
		return res, err
	}
	for _, p := range prevToRemove {
		_ = os.Remove(p)
	}
	return res, nil
}

// migrateSubagentStatusLine removes Agent Office's deprecated setting and restores
// the user's previous command when it was saved by an earlier install.
func migrateSubagentStatusLine(cfg *OrderedObject, paths Paths) ([]string, string, error) {
	const key, prevName = "subagentStatusLine", "subagent-statusline-prev"
	prevPath := filepath.Join(paths.OfficeHome, prevName)
	prevBytes, prevExists, err := readFileOptional(prevPath)
	if err != nil {
		return nil, "", err
	}
	prevCmd := ""
	prevCmd = strings.TrimSpace(string(prevBytes))
	raw, exists := cfg.Get(key)
	current, _ := raw.(*OrderedObject)
	currentCmd := ""
	if current != nil {
		value, _ := current.Get("command")
		currentCmd, _ = value.(string)
	}

	if currentCmd != "" && !IsOurStatusCommand(currentCmd) {
		return nil, "", nil
	}
	if !exists && !prevExists {
		return nil, "", nil
	}
	if prevCmd != "" {
		if current == nil {
			current = NewOrderedObject()
			current.Set("type", "command")
		}
		current.Set("command", prevCmd)
		current.Set("type", "command")
		cfg.Set(key, current)
		return []string{"restore subagentStatusLine"}, prevPath, nil
	}
	if exists {
		cfg.Delete(key)
		if prevExists {
			return []string{"remove subagentStatusLine"}, prevPath, nil
		}
		return []string{"remove subagentStatusLine"}, "", nil
	}
	if prevExists {
		return []string{"remove stale subagentStatusLine backup"}, prevPath, nil
	}
	return nil, "", nil
}

// UninstallClaude removes Agent Office hooks and restores any previous statusLine in Claude's settings.json.
func UninstallClaude(paths Paths, opts Options) (Result, error) {
	res := Result{Tool: "claude", File: paths.ClaudeSettings}
	origBytes, existed, err := readFileOptional(paths.ClaudeSettings)
	if err != nil {
		return res, err
	}
	if !existed {
		if _, prevExists, prevErr := readFileOptional(filepath.Join(paths.OfficeHome, "subagent-statusline-prev")); prevErr != nil {
			return res, prevErr
		} else if !prevExists {
			return res, nil
		}
	}
	cfg, err := ParseOrderedObject(origBytes, paths.ClaudeSettings)
	if err != nil {
		return res, err
	}
	origObj, _ := ParseOrderedObject(origBytes, paths.ClaudeSettings)

	if rawHooks, ok := cfg.Get("hooks"); ok {
		if hooksObj, ok := rawHooks.(*OrderedObject); ok {
			var emptyEvents []string
			for _, p := range hooksObj.Pairs {
				ev := p.Key
				groups := normalizeOrderedGroups(p.Value)
				var nextGroups []any
				for _, g := range groups {
					gm, ok := g.(*OrderedObject)
					if !ok {
						nextGroups = append(nextGroups, g)
						continue
					}
					rawArr, ok := gm.Get("hooks")
					arr, okArr := rawArr.([]any)
					if !ok || !okArr {
						nextGroups = append(nextGroups, g)
						continue
					}
					var kept []any
					hadOurs := false
					for _, h := range arr {
						if hm, ok := h.(*OrderedObject); ok {
							cmdVal, _ := hm.Get("command")
							if cmd, _ := cmdVal.(string); IsOurHookCommand(cmd) {
								hadOurs = true
								res.Changes = append(res.Changes, "remove hook "+ev)
								continue
							}
						}
						kept = append(kept, h)
					}
					if hadOurs && len(kept) == 0 {
						continue
					}
					gm.Set("hooks", kept)
					nextGroups = append(nextGroups, gm)
				}
				if len(nextGroups) == 0 {
					emptyEvents = append(emptyEvents, ev)
				} else {
					hooksObj.Set(ev, nextGroups)
				}
			}
			for _, ev := range emptyEvents {
				hooksObj.Delete(ev)
			}
			if hooksObj.Len() == 0 {
				cfg.Delete("hooks")
			}
		}
	}

	var prevToRemove []string
	if !opts.NoStatusLine {
		for _, pair := range [][2]string{{"statusLine", "statusline-prev"}} {
			key, prevName := pair[0], pair[1]
			rawCur, ok := cfg.Get(key)
			if !ok {
				continue
			}
			cur, _ := rawCur.(*OrderedObject)
			if cur == nil {
				continue
			}
			cmdVal, _ := cur.Get("command")
			curCmd, _ := cmdVal.(string)
			if !IsOurStatusCommand(curCmd) {
				continue
			}
			prevPath := filepath.Join(paths.OfficeHome, prevName)
			prevCmd := ""
			if b, err := os.ReadFile(prevPath); err == nil {
				prevCmd = strings.TrimSpace(string(b))
			}
			if prevCmd != "" {
				cur.Set("command", prevCmd)
				res.Changes = append(res.Changes, "restore "+key)
			} else {
				cfg.Delete(key)
				res.Changes = append(res.Changes, "remove "+key)
			}
			prevToRemove = append(prevToRemove, prevPath)
		}
	}
	changes, prevPath, err := migrateSubagentStatusLine(cfg, paths)
	if err != nil {
		return res, err
	}
	res.Changes = append(res.Changes, changes...)
	if prevPath != "" {
		prevToRemove = append(prevToRemove, prevPath)
	}

	if orderedEqual(cfg, origObj) && len(prevToRemove) == 0 {
		res.Changes = nil
		return res, nil
	}
	res.Changed = true
	if opts.DryRun {
		return res, nil
	}
	bakBytes, _, _ := readFileOptional(paths.ClaudeSettings + BackupSuffix)
	if bakBytes != nil {
		if bakObj, err := ParseOrderedObject(bakBytes, paths.ClaudeSettings); err == nil && orderedEqual(cfg, bakObj) {
			if err := writeAtomic(paths.ClaudeSettings, bakBytes); err != nil {
				return res, err
			}
			for _, p := range prevToRemove {
				_ = os.Remove(p)
			}
			return res, nil
		}
	}
	if cfg.Len() == 0 && bakBytes == nil {
		if existed {
			if err := os.Remove(paths.ClaudeSettings); err != nil {
				return res, err
			}
		}
	} else {
		nextBytes, err := FormatOrdered(cfg)
		if err != nil {
			return res, err
		}
		if err := writeAtomic(paths.ClaudeSettings, nextBytes); err != nil {
			return res, err
		}
	}
	for _, p := range prevToRemove {
		_ = os.Remove(p)
	}
	return res, nil
}

func normalizeOrderedGroups(v any) []any {
	switch g := v.(type) {
	case []any:
		return g
	case *OrderedObject:
		return []any{g}
	default:
		return nil
	}
}
