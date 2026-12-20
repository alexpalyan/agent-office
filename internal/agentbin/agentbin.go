// Package agentbin resolves optional per-agent executable overrides.
package agentbin

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var ErrInvalid = errors.New("invalid-agent-bin")

type InvalidError struct {
	Agent    string
	Variable string
	Path     string
	Problem  string
}

func (e *InvalidError) Error() string {
	return fmt.Sprintf("%s: %s=%q (%s)", ErrInvalid, e.Variable, e.Path, e.Problem)
}

func (e *InvalidError) Unwrap() error { return ErrInvalid }

func EnvName(agent string) string {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "claude":
		return "AGENT_OFFICE_CLAUDE_BIN"
	case "codex":
		return "AGENT_OFFICE_CODEX_BIN"
	case "gemini":
		return "AGENT_OFFICE_GEMINI_BIN"
	case "agy", "antigravity":
		return "AGENT_OFFICE_AGY_BIN"
	default:
		return ""
	}
}

func Configured(agent string, env []string) (string, bool, bool, error) {
	variable := EnvName(agent)
	if variable == "" {
		return "", false, false, nil
	}
	for _, item := range env {
		key, value, ok := strings.Cut(item, "=")
		if ok && key == variable {
			err := Validate(agent, value)
			return value, true, err == nil, err
		}
	}
	return "", false, false, nil
}

func Validate(agent, path string) error {
	variable := EnvName(agent)
	invalid := func(problem string) error {
		return &InvalidError{Agent: agent, Variable: variable, Path: path, Problem: problem}
	}
	if variable == "" {
		return invalid("unknown agent")
	}
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\r\n\x00") {
		return invalid("path must be absolute")
	}
	info, err := os.Stat(path) // Stat follows symlink chains by design.
	if err != nil {
		return invalid("file is unavailable")
	}
	if !info.Mode().IsRegular() {
		return invalid("not a regular file")
	}
	if info.Mode().Perm()&0o111 == 0 {
		return invalid("not executable")
	}
	return nil
}

func Resolve(agent, override string, env []string, lookPath func(string) (string, error)) (string, error) {
	variable := EnvName(agent)
	configured := ""
	for _, item := range env {
		key, value, ok := strings.Cut(item, "=")
		if ok && key == variable {
			configured = value
			break
		}
	}
	if override != "" {
		if err := Validate(agent, override); err != nil {
			return "", err
		}
		return override, nil
	}
	if configured != "" || containsEnv(env, variable) {
		if err := Validate(agent, configured); err != nil {
			return "", err
		}
		return configured, nil
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return lookPath(strings.ToLower(strings.TrimSpace(agent)))
}

func containsEnv(env []string, variable string) bool {
	for _, item := range env {
		key, _, ok := strings.Cut(item, "=")
		if ok && key == variable {
			return true
		}
	}
	return false
}
