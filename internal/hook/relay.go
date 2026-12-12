package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/tools"
)

const (
	agyAsk     = `{"decision": "ask"}`
	agyAllow   = `{"decision": "allow"}`
	agyDeny    = `{"decision": "deny"}`
	agyNeutral = `{}`
)

// RunRelay forwards a hook payload for codex, antigravity, or gemini to POST /hook/<tool>.
// Always leaves the tool unblocked on errors and never panics.
func RunRelay(c *Client, tool, event string, stdin io.Reader, stdout io.Writer) {
	runRelayWithProcessLookup(c, tool, event, stdin, stdout, psLookup)
}

func runRelayWithProcessLookup(c *Client, tool, event string, stdin io.Reader, stdout io.Writer, processLookup func(int) string) {
	defer func() { _ = recover() }()
	if c == nil {
		return
	}
	switch tool {
	case "codex", "antigravity", "gemini":
	default:
		return
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, MaxStdinBytes))
	if err != nil || len(raw) == 0 {
		return
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil || payload == nil {
		return
	}
	safeEv := safeEventName(event)
	name := safeEv
	if name == "" {
		name = safeEventName(tools.Short(payload["hook_event_name"], 60))
	}
	if os.Getenv("AGENT_OFFICE_RUN") != "1" {
		updateZenttyPane(c, relaySessionID(tool, payload), tool, name == "SessionEnd")
	}
	if tool == "codex" && name == "PermissionRequest" && c.Token != "" && os.Getenv("AGENT_OFFICE_RUN") != "1" && hasAnswerPermissions(c.HomeDir) {
		runCodexPermissionRequest(c, raw, stdout)
		return
	}

	reply := relayStaticReply(tool, name)
	isAgyPreToolUse := tool == "antigravity" && name == "PreToolUse"
	if isAgyPreToolUse && agySkipsPermissions(os.Getppid(), processLookup) {
		reply = agyAllow
	} else if isAgyPreToolUse && safeEv != "" {
		toolCall, _ := payload["toolCall"].(map[string]any)
		tName := tools.Short(toolCall["name"], 80)
		if c.Token != "" && agyOfficeMayAnswer(c.HomeDir, tName) {
			// The office has shown a permission prompt, so fail closed to agy's
			// terminal prompt if the office cannot return a decision.
			relayAgyOfficeAnswer(c, safeEv, raw, stdout, 570*time.Second)
			return
		}
	}

	if reply != "" {
		_, _ = fmt.Fprint(stdout, reply)
	}
	if os.Getenv("AGENT_OFFICE_RUN") == "1" || c.Token == "" {
		return
	}
	if tool == "codex" && name == "Stop" {
		if rawSid := tools.Short(payload["session_id"], 200); rawSid != "" && (c.IsClient || hasPromptMarker(c.HomeDir, "codex:"+rawSid)) {
			if claimNonce, err := auth.RandomHex(16); err == nil {
				path := "/hook/codex?event=Stop&nonce=" + claimNonce + "&claim=1"
				if status, respBytes, err := c.DoSigned(http.MethodPost, path, raw, c.requestTimeout()); err == nil && status == http.StatusOK {
					writeStopPromptDecision(stdout, c.Token, claimNonce, respBytes)
				}
				return
			}
		}
	}
	path := "/hook/" + tool
	if safeEv != "" {
		path += "?event=" + safeEv
	}
	_, _, _ = c.DoSigned(http.MethodPost, path, raw, DefaultTimeout)
	if tool == "codex" {
		if rollout := codexRolloutPath(c.HomeDir, tools.Short(payload["transcript_path"], 400)); rollout != "" {
			if limits := ReadCodexUsageTail(rollout); len(limits) > 0 {
				postUsageReport(c, "codex", "codex", limits)
			}
		}
	}
}

// relayAgyOfficeAnswer opens an office permission request and writes its decision.
// It returns false when the office cannot provide a decision in time.
func relayAgyOfficeAnswer(c *Client, event string, raw []byte, stdout io.Writer, maxWait time.Duration) bool {
	nonce, err := auth.RandomHex(16)
	if err != nil {
		_, _ = fmt.Fprint(stdout, agyAsk)
		return false
	}
	path := "/hook/antigravity?event=" + event + "&nonce=" + nonce
	status, data, err := c.DoSigned(http.MethodPost, path, raw, DefaultTimeout)
	if err != nil || status != http.StatusOK {
		_, _ = fmt.Fprint(stdout, agyAsk)
		return false
	}
	var opened struct {
		PermissionID string `json:"permissionId"`
	}
	if json.Unmarshal(data, &opened) != nil || opened.PermissionID == "" {
		_, _ = fmt.Fprint(stdout, agyAsk)
		return false
	}
	decision, ok := c.PollPermission(opened.PermissionID, nonce, maxWait)
	if !ok || decision == "terminal" {
		_, _ = fmt.Fprint(stdout, agyAsk)
		return false
	}
	if decision == "deny" {
		_, _ = fmt.Fprint(stdout, agyDeny)
	} else {
		_, _ = fmt.Fprint(stdout, agyAllow)
	}
	return true
}

func codexRolloutPath(_ string, path string) string {
	if path == "" {
		return ""
	}
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		userHome, err := os.UserHomeDir()
		if err != nil || userHome == "" {
			return ""
		}
		root = filepath.Join(userHome, ".codex")
	}
	root, err := filepath.Abs(filepath.Join(root, "sessions"))
	if err != nil {
		return ""
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return ""
	}
	base := filepath.Base(path)
	if !strings.HasPrefix(base, "rollout-") || !strings.HasSuffix(base, ".jsonl") {
		return ""
	}
	return path
}

func postUsageReport(c *Client, agent, family string, limits map[string]any) {
	if c == nil || c.Token == "" || len(limits) == 0 {
		return
	}
	body, err := json.Marshal(map[string]any{"type": "usage_report", "agent": agent, "family": family, "rateLimits": limits})
	if err != nil {
		return
	}
	_, _, _ = c.DoSigned(http.MethodPost, "/status", body, DefaultTimeout)
}

// RunAntigravityStatusLine consumes the agy statusLine event and reports quotas silently.
func RunAntigravityStatusLine(c *Client, stdin io.Reader, stdout io.Writer) int {
	if c == nil {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, MaxStdinBytes))
	if err != nil {
		return 0
	}
	prevPath := filepath.Join(c.HomeDir, "statusline-prev-antigravity")
	if prev, err := os.ReadFile(prevPath); err == nil && strings.TrimSpace(string(prev)) != "" {
		cmd := exec.Command("bash", "-c", strings.TrimSpace(string(prev)))
		cmd.Stdin = bytes.NewReader(raw)
		if out, err := cmd.Output(); err == nil && len(out) > 0 {
			_, _ = stdout.Write(out)
			if !bytes.HasSuffix(out, []byte("\n")) {
				_, _ = fmt.Fprintln(stdout)
			}
		}
	}
	if c.Token != "" {
		for family, limits := range ParseAntigravityUsage(raw) {
			postUsageReport(c, "antigravity", family, limits)
		}
	}
	return 0
}

func runCodexPermissionRequest(c *Client, raw []byte, stdout io.Writer) {
	runCodexPermissionRequestWithWait(c, raw, stdout, 570*time.Second)
}

func runCodexPermissionRequestWithWait(c *Client, raw []byte, stdout io.Writer, maxWait time.Duration) {
	nonce, err := auth.RandomHex(16)
	if err != nil {
		return
	}
	path := "/hook/codex?event=PermissionRequest&nonce=" + nonce
	status, data, err := c.DoSigned(http.MethodPost, path, raw, DefaultTimeout)
	if err != nil || status != http.StatusOK {
		return
	}
	var opened struct {
		PermissionID string `json:"permissionId"`
	}
	if json.Unmarshal(data, &opened) != nil || opened.PermissionID == "" {
		return
	}
	decision, ok := c.PollPermission(opened.PermissionID, nonce, maxWait)
	if !ok || decision == "terminal" {
		return
	}
	var output map[string]any
	switch decision {
	case "allow":
		output = map[string]any{"behavior": "allow"}
	case "deny":
		output = map[string]any{"behavior": "deny", "message": "Denied from Agent Office"}
	default:
		return
	}
	encoded, err := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName": "PermissionRequest",
			"decision":      output,
		},
	})
	if err == nil {
		_, _ = fmt.Fprintln(stdout, string(encoded))
	}
}

func hasAnswerPermissions(homeDir string) bool {
	if homeDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(homeDir, "answer-permissions"))
	return err == nil
}

func hasPromptMarker(homeDir, sessionID string) bool {
	if homeDir == "" {
		return false
	}
	marker, ok := chat.MarkerPath(filepath.Join(homeDir, chat.MarkerDirName), sessionID)
	if !ok {
		return false
	}
	_, err := os.Stat(marker)
	return err == nil
}

func writeStopPromptDecision(stdout io.Writer, token, claimNonce string, respBytes []byte) {
	if token == "" || claimNonce == "" || len(respBytes) == 0 {
		return
	}
	text := verifiedPromptText(token, claimNonce, respBytes)
	if text == "" {
		return
	}
	out, err := json.Marshal(map[string]any{
		"decision": "block",
		"reason":   queuedPromptExplanation(text),
	})
	if err == nil {
		_, _ = fmt.Fprintln(stdout, string(out))
	}
}

func verifiedPromptText(token, claimNonce string, respBytes []byte) string {
	if token == "" || claimNonce == "" || len(respBytes) == 0 {
		return ""
	}
	var reply struct {
		Prompt *struct {
			ID    string `json:"id"`
			Text  string `json:"text"`
			Proof string `json:"proof"`
		} `json:"prompt"`
	}
	if json.Unmarshal(respBytes, &reply) != nil || reply.Prompt == nil {
		return ""
	}
	text := tools.Short(reply.Prompt.Text, chat.MaxPromptLen)
	if text == "" || !VerifyPromptProof(token, claimNonce, reply.Prompt.ID, text, reply.Prompt.Proof) {
		return ""
	}
	return text
}

func queuedPromptExplanation(text string) string {
	return "The user sent this prompt from the Agent Office chat. Treat it as their next message:\n\n" + text
}

func relayStaticReply(tool, event string) string {
	switch tool {
	case "gemini":
		return "{}"
	case "antigravity":
		switch event {
		case "PreToolUse":
			// Empty decision lets agy apply its own permissions. On 1.5.29,
			// ask ignores conversation grants and prompts for internal tools.
			return agyNeutral
		case "PostToolUse", "Stop":
			return "{}"
		}
	}
	return ""
}

func agyOfficeMayAnswer(homeDir, toolName string) bool {
	if os.Getenv("AGENT_OFFICE_RUN") == "1" {
		return false
	}
	// Shared tool lists from internal/tools (no copies).
	if tools.AgyPassThroughTools[toolName] || tools.AgyFileWriteTools[toolName] || tools.AgyQuestionTools[toolName] {
		return false
	}
	if _, err := os.Stat(filepath.Join(homeDir, "answer-permissions")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(homeDir, "answer-agy-permissions")); err != nil {
		return false
	}
	return true
}

func agySkipsPermissions(pid int, ps func(int) string) bool {
	for i := 0; i < 8 && pid > 1; i++ {
		out := strings.TrimSpace(ps(pid))
		if out == "" {
			return false
		}
		fields := strings.Fields(out)
		if len(fields) < 2 {
			return false
		}
		ppid, err := strconv.Atoi(fields[0])
		if err != nil {
			return false
		}
		if filepath.Base(fields[1]) == "agy" {
			for _, arg := range fields[2:] {
				if arg == "--dangerously-skip-permissions" {
					return true
				}
			}
			return false
		}
		pid = ppid
	}
	return false
}

func psLookup(pid int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-o", "ppid=", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

func safeEventName(name string) string {
	if name == "" || len(name) > 60 {
		return ""
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlnum && c != '.' && c != '_' {
			return ""
		}
	}
	return name
}
