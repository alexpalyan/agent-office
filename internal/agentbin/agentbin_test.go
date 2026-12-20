package agentbin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveAcceptsChainedSymlinkAndOverrideWins(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "codex.js")
	if err := os.WriteFile(real, []byte("#!/usr/bin/env node\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	link2 := filepath.Join(root, "codex-next")
	link1 := filepath.Join(root, "codex")
	if err := os.Symlink(real, link2); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(link2, link1); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(root, "env-codex")
	if err := os.WriteFile(envPath, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	lookups := 0
	lookPath := func(name string) (string, error) { lookups++; return "", errors.New("must not be used") }
	got, err := Resolve("codex", "", []string{"AGENT_OFFICE_CODEX_BIN=" + link1}, lookPath)
	if err != nil || got != link1 || lookups != 0 {
		t.Fatalf("environment resolution=(%q,%v), lookups=%d", got, err, lookups)
	}
	got, err = Resolve("codex", envPath, []string{"AGENT_OFFICE_CODEX_BIN=" + link1}, lookPath)
	if err != nil || got != envPath || lookups != 0 {
		t.Fatalf("override resolution=(%q,%v), lookups=%d", got, err, lookups)
	}
}

func TestResolveRejectsInvalidOverridesWithoutFallback(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	nonExecutable := filepath.Join(root, "not-executable")
	if err := os.WriteFile(nonExecutable, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"relative/codex", directory, nonExecutable, filepath.Join(root, "missing")} {
		lookups := 0
		_, err := Resolve("codex", path, nil, func(string) (string, error) { lookups++; return "/fallback", nil })
		var invalid *InvalidError
		if !errors.As(err, &invalid) || !errors.Is(err, ErrInvalid) || invalid.Variable != "--bin" || invalid.Path != path || lookups != 0 {
			t.Errorf("path %q: err=%v lookups=%d", path, err, lookups)
		}
		if !strings.Contains(err.Error(), "invalid-agent-bin") || !strings.Contains(err.Error(), "--bin") {
			t.Errorf("error omitted reason or variable: %v", err)
		}
	}
}

func TestEmptyEnvironmentOverrideIsUnset(t *testing.T) {
	lookups := 0
	got, err := Resolve("codex", "", []string{"AGENT_OFFICE_CODEX_BIN="}, func(name string) (string, error) {
		lookups++
		return "/path/codex", nil
	})
	if err != nil || got != "/path/codex" || lookups != 1 {
		t.Fatalf("empty override resolved to (%q, %v), lookups=%d", got, err, lookups)
	}
	path, configured, valid, err := Configured("codex", []string{"AGENT_OFFICE_CODEX_BIN="})
	if err != nil || configured || valid || path != "" {
		t.Fatalf("empty configured value = (%q,%v,%v,%v)", path, configured, valid, err)
	}
}
