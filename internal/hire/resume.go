package hire

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexpalyan/agent-office/internal/transcript"
)

var errUnknownSession = errors.New("unknown-session")

// ParseResumeSession validates a native or agent-prefixed session identifier
// and returns the normalized agent and canonical session key.
func ParseResumeSession(agent string, agentExplicit bool, raw string) (string, string, error) {
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00/\\") {
		return "", "", errors.New("invalid-session-id")
	}
	if prefix, native, ok := strings.Cut(raw, ":"); ok {
		prefixedAgent := ""
		switch prefix {
		case "claude":
			prefixedAgent = "claude"
		case "codex":
			prefixedAgent = "codex"
		case "antigravity":
			prefixedAgent = "agy"
		default:
			return "", "", errors.New("invalid-session-id")
		}
		if agentExplicit && agent != prefixedAgent {
			return "", "", errors.New("resume-agent-mismatch")
		}
		agent, raw = prefixedAgent, native
	}
	if !cliResumeIDRE.MatchString(raw) {
		return "", "", errors.New("invalid-session-id")
	}
	if agent != "claude" && agent != "codex" && agent != "agy" {
		return "", "", errors.New("resume-unsupported")
	}
	prefix := agent
	if agent == "agy" {
		prefix = "antigravity"
	}
	return agent, prefix + ":" + raw, nil
}

// ResolveResumeSession finds a named conversation in the agent's own data and
// returns its canonical key and working directory.
func ResolveResumeSession(agent, canonicalID string) (string, error) {
	prefix, nativeID, ok := strings.Cut(canonicalID, ":")
	if !ok || nativeID == "" || !cliResumeIDRE.MatchString(nativeID) {
		return "", errors.New("invalid-session-id")
	}
	var path string
	var roots []string
	var cwd string
	switch prefix {
	case "claude":
		if agent != "claude" {
			return "", errors.New("resume-agent-mismatch")
		}
		claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
		if claudeDir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", errUnknownSession
			}
			claudeDir = filepath.Join(home, ".claude")
		}
		root := filepath.Join(claudeDir, "projects")
		roots = []string{root}
		matches, _ := filepath.Glob(filepath.Join(root, "*", nativeID+".jsonl"))
		for _, candidate := range matches {
			if transcript.Exists(candidate, roots) {
				path = candidate
				break
			}
		}
	case "codex":
		if agent != "codex" {
			return "", errors.New("resume-agent-mismatch")
		}
		codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if codexHome == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", errUnknownSession
			}
			codexHome = filepath.Join(home, ".codex")
		}
		root := filepath.Join(codexHome, "sessions")
		roots = []string{root}
		_ = filepath.WalkDir(root, func(candidate string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if !entry.IsDir() && strings.HasPrefix(entry.Name(), "rollout-") && strings.HasSuffix(entry.Name(), "-"+nativeID+".jsonl") && transcript.Exists(candidate, roots) {
				path = candidate
				return filepath.SkipAll
			}
			return nil
		})
	case "antigravity":
		if agent != "agy" {
			return "", errors.New("resume-agent-mismatch")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errUnknownSession
		}
		root := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
		roots = []string{root}
		candidate := filepath.Join(root, nativeID, ".system_generated", "logs", "transcript.jsonl")
		if transcript.Exists(candidate, roots) {
			path = candidate
			cwd = agyWorkspaceDirectory(home, nativeID)
		}
	default:
		return "", errors.New("invalid-session-id")
	}
	if path == "" {
		return "", errUnknownSession
	}
	if prefix != "antigravity" {
		cwd = sessionTranscriptCWD(path, roots)
	}
	if cwd == "" {
		return "", errUnknownSession
	}
	return cwd, nil
}

func agyWorkspaceDirectory(home, sessionID string) string {
	if home == "" || sessionID == "" || filepath.Base(sessionID) != sessionID {
		return ""
	}
	metadataPath := filepath.Join(home, ".gemini", "antigravity-cli", "cache", "conversation_metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return ""
	}
	var metadata struct {
		Conversations map[string]struct {
			Summary struct {
				WorkspaceURIs []string `json:"WorkspaceURIs"`
			} `json:"summary"`
		} `json:"conversations"`
	}
	if json.Unmarshal(data, &metadata) != nil {
		return ""
	}
	conversation, ok := metadata.Conversations[sessionID]
	if !ok {
		return ""
	}
	for _, raw := range conversation.Summary.WorkspaceURIs {
		workspace, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(workspace.Scheme, "file") {
			continue
		}
		if workspace.Host != "" && !strings.EqualFold(workspace.Host, "localhost") || !filepath.IsAbs(workspace.Path) {
			return ""
		}
		return filepath.Clean(workspace.Path)
	}
	return ""
}

func ResolveResumeWorkingDirectory(agent, sessionID, requestedDir, invocationDir string) (string, error) {
	sessionCWD, err := ResolveResumeSession(agent, sessionID)
	if err != nil {
		return "", err
	}
	sessionCWD, err = ValidateWorkingDirectory(sessionCWD, "")
	if err != nil {
		return "", errUnknownSession
	}
	if requestedDir == "" {
		return sessionCWD, nil
	}
	requested, err := ValidateWorkingDirectory(requestedDir, invocationDir)
	if err != nil {
		return "", err
	}
	if requested != sessionCWD {
		return "", errors.New("resume-cwd-mismatch")
	}
	return sessionCWD, nil
}

func sessionTranscriptCWD(path string, roots []string) string {
	if !transcript.Exists(path, roots) {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024), 128<<10)
	for rows := 0; rows < 100 && scanner.Scan(); rows++ {
		var row struct {
			CWD            string   `json:"cwd"`
			WorkspacePaths []string `json:"workspacePaths"`
			Payload        struct {
				CWD            string   `json:"cwd"`
				WorkspacePaths []string `json:"workspacePaths"`
			} `json:"payload"`
		}
		if json.Unmarshal(scanner.Bytes(), &row) != nil {
			continue
		}
		for _, candidate := range []string{row.CWD, row.Payload.CWD} {
			if filepath.IsAbs(candidate) {
				return candidate
			}
		}
		for _, paths := range [][]string{row.WorkspacePaths, row.Payload.WorkspacePaths} {
			for _, candidate := range paths {
				if filepath.IsAbs(candidate) {
					return candidate
				}
			}
		}
	}
	return ""
}
