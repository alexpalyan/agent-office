package hook

import (
	"regexp"
	"strings"
)

var (
	segmentSplitRe = regexp.MustCompile(`\s*(?:&&|\|\||;|\n)\s*`)
	testCmdRe      = regexp.MustCompile(`\b(?:pytest|vitest|jest|mocha|ava|rspec|phpunit|ctest)\b|\bgo\s+test\b|\bcargo\s+test\b|\b(?:npm|pnpm|yarn|bun)\s+(?:run\s+)?test\b|\bmaven\b|\bmvn\s+test\b|\bgradle\s+test\b`)
	buildCmdRe     = regexp.MustCompile(`\b(?:tsc|vite\s+build|webpack|esbuild|rollup|make)\b|\bgo\s+build\b|\bcargo\s+build\b|\b(?:npm|pnpm|yarn|bun)\s+(?:run\s+)?build\b`)
	deployCmdRe    = regexp.MustCompile(`\b(?:vercel|netlify|fly\s+deploy|flyctl\s+deploy|kubectl\s+apply|helm\s+upgrade|terraform\s+apply|wrangler\s+deploy|firebase\s+deploy)\b|\b(?:npm|pnpm|yarn|bun)\s+(?:run\s+)?deploy\b`)
	pushCmdRe      = regexp.MustCompile(`\bgit\s+push\b`)
)

// ClassifyBashSignals detects deploy, build, test, and git push signals from a Bash command.
func ClassifyBashSignals(command, phase, project string, interrupted bool, exitCode *int) []map[string]any {
	if strings.TrimSpace(command) == "" {
		return nil
	}
	var outcome string
	switch phase {
	case "PreToolUse":
		outcome = "start"
	case "PostToolUse":
		if interrupted {
			outcome = "fail"
		} else {
			outcome = "ok"
		}
	case "PostToolUseFailure":
		outcome = "fail"
	default:
		return nil
	}

	segs := segmentSplitRe.Split(command, -1)
	var out []map[string]any
	seen := make(map[string]bool)

	addSig := func(kind string) {
		if seen[kind] {
			return
		}
		seen[kind] = true
		sig := map[string]any{
			"kind":    kind,
			"command": clampStr(command, 160),
		}
		if project != "" {
			sig["target"] = clampStr(project, 80)
		}
		if outcome == "fail" {
			if interrupted {
				sig["interrupted"] = true
			}
			if exitCode != nil {
				sig["exitCode"] = *exitCode
			}
		}
		out = append(out, sig)
	}

	for _, seg := range segs {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		switch {
		case deployCmdRe.MatchString(seg):
			addSig(signalName("deploy", outcome))
		case pushCmdRe.MatchString(seg):
			addSig(signalName("push", outcome))
		case buildCmdRe.MatchString(seg):
			addSig(signalName("build", outcome))
		case testCmdRe.MatchString(seg):
			addSig(signalName("test", outcome))
		}
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func signalName(base, outcome string) string {
	switch base {
	case "deploy":
		switch outcome {
		case "start":
			return "deploy_start"
		case "ok":
			return "deploy_success"
		default:
			return "deploy_fail"
		}
	case "build":
		switch outcome {
		case "start":
			return "build_start"
		case "ok":
			return "build_ok"
		default:
			return "build_failed"
		}
	case "test":
		switch outcome {
		case "start":
			return "test_start"
		case "ok":
			return "test_ok"
		default:
			return "test_failed"
		}
	case "push":
		switch outcome {
		case "start":
			return "push"
		case "ok":
			return "push_done"
		default:
			return "push_failed"
		}
	}
	return ""
}

func clampStr(s string, max int) string {
	runes := []rune(s)
	if len(runes) > max {
		return string(runes[:max])
	}
	return s
}
