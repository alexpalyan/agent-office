package hire

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/alexpalyan/agent-office/internal/config"
)

const (
	controlLogDirName        = "logs"
	controlLogFileName       = "control.log"
	controlLogMaxBytes       = 1 << 20 // 1 MiB
	controlLogMaxOutputBytes = 2 << 10 // 2 KiB
	controlLogTailLines      = 12
	controlLogMaxLineRunes   = 200
	controlLogTSFormat       = "2006-01-02T15:04:05.000Z"
)

var controlLogMu sync.Mutex

type controlLogEntry struct {
	TS               string   `json:"ts"`
	Version          string   `json:"version"`
	Proc             string   `json:"proc"`
	Op               string   `json:"op"`
	Pane             string   `json:"pane,omitempty"`
	Worklane         string   `json:"worklane,omitempty"`
	Agent            string   `json:"agent,omitempty"`
	StateSource      string   `json:"stateSource,omitempty"`
	Result           string   `json:"result"`
	Reason           string   `json:"reason"`
	AgentTool        *string  `json:"agentTool,omitempty"`
	AgentStatus      *string  `json:"agentStatus,omitempty"`
	HiredRecord      *bool    `json:"hiredRecord,omitempty"`
	AgentPID         *int     `json:"agentPid,omitempty"`
	AgentAlive       *bool    `json:"agentAlive,omitempty"`
	ZenttyArgs       []string `json:"zenttyArgs,omitempty"`
	TextLen          *int     `json:"textLen,omitempty"`
	ZenttyExitCode   *int     `json:"zenttyExitCode,omitempty"`
	ZenttyOutput     *string  `json:"zenttyOutput,omitempty"`
	Menu             *bool    `json:"menu,omitempty"`
	Composer         *bool    `json:"composer,omitempty"`
	Working          *bool    `json:"working,omitempty"`
	ComposerNotEmpty *bool    `json:"composerNotEmpty,omitempty"`
	ScreenTail       []string `json:"screenTail,omitempty"`
}

type controlLogContextKey struct{}

type controlLogMeta struct {
	homeDir     string
	proc        string
	op          string
	pane        string
	worklane    string
	agent       string
	stateSource string
	hasTarget   bool
	target      targetPane
	hasScreen   bool
	screen      string
	menu        bool
	redactToken string
}

func withControlLogMeta(ctx context.Context, meta *controlLogMeta) context.Context {
	return context.WithValue(ctx, controlLogContextKey{}, meta)
}

func controlLogMetaFromContext(ctx context.Context) *controlLogMeta {
	if ctx == nil {
		return nil
	}
	meta, _ := ctx.Value(controlLogContextKey{}).(*controlLogMeta)
	return meta
}

func resolveControlLogHome(homeDir string) string {
	if homeDir != "" {
		return homeDir
	}
	return os.Getenv("AGENT_OFFICE_HOME")
}

func writeControlLog(homeDir string, entry controlLogEntry) {
	home := resolveControlLogHome(homeDir)
	if home == "" {
		return
	}
	if entry.TS == "" {
		entry.TS = time.Now().UTC().Format(controlLogTSFormat)
	}
	if entry.Version == "" {
		entry.Version = config.Version
	}
	payload, err := json.Marshal(entry)
	if err != nil {
		return
	}
	line := append(payload, '\n')

	controlLogMu.Lock()
	defer controlLogMu.Unlock()

	if rejectSymlink(home) != nil {
		return
	}
	logsDir := filepath.Join(home, controlLogDirName)
	if ensurePrivateDir(logsDir) != nil {
		return
	}
	logPath := filepath.Join(logsDir, controlLogFileName)
	backupPath := logPath + ".1"
	if info, err := os.Lstat(logPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return
		}
		if info.Size() > controlLogMaxBytes {
			if rejectSymlink(backupPath) == nil {
				_ = os.Rename(logPath, backupPath)
			}
		}
	}
	if rejectSymlink(logPath) != nil {
		return
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(logPath, flags, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		_ = f.Chmod(0o600)
	}
	_, _ = f.Write(line)
}

func boolPtr(v bool) *bool    { return &v }
func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

func applyTargetFields(entry *controlLogEntry, target targetPane, hiredChecked bool) {
	if target.HasRawTarget {
		entry.AgentTool = strPtr(target.RawAgentTool)
		entry.AgentStatus = strPtr(target.RawAgentStatus)
	}
	if hiredChecked {
		entry.HiredRecord = boolPtr(target.HiredRecord)
	}
	if target.AgentPID > 0 {
		entry.AgentPID = intPtr(target.AgentPID)
		entry.AgentAlive = boolPtr(processIsAlive(target.AgentPID))
	}
}

func applyScreenFields(entry *controlLogEntry, agent, screen string, hasMenu, menu bool, secrets ...string) {
	if hasMenu {
		entry.Menu = boolPtr(menu)
	}
	if screen == "" {
		return
	}
	entry.Composer = boolPtr(screenHasComposer(screen))
	entry.Working = boolPtr(screenHasWorking(screen))
	switch normalizeAgent(agent) {
	case "codex":
		entry.ComposerNotEmpty = boolPtr(codexComposerNotEmpty(screen))
	case "gemini":
		entry.ComposerNotEmpty = boolPtr(geminiScreenState(screen) == geminiComposer)
	}
	entry.ScreenTail = buildScreenTail(screen, secrets...)
}

func screenHasComposer(screen string) bool {
	for _, raw := range strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "›" || strings.HasPrefix(trimmed, "› ") {
			return true
		}
	}
	return false
}

func screenHasWorking(screen string) bool {
	lower := strings.ToLower(screen)
	return strings.Contains(lower, "esc to interrupt") || strings.Contains(lower, "working")
}

func buildScreenTail(screen string, secrets ...string) []string {
	rawLines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	nonEmpty := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		trimmedRight := strings.TrimRight(line, " \t\r")
		if strings.TrimSpace(trimmedRight) == "" {
			continue
		}
		nonEmpty = append(nonEmpty, trimmedRight)
	}
	if len(nonEmpty) > controlLogTailLines {
		nonEmpty = nonEmpty[len(nonEmpty)-controlLogTailLines:]
	}
	if len(nonEmpty) == 0 {
		return nil
	}
	out := make([]string, 0, len(nonEmpty))
	for _, line := range nonEmpty {
		cleaned := scrubSecrets(line, secrets...)
		out = append(out, truncateRunes(cleaned, controlLogMaxLineRunes))
	}
	return out
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if cut == 0 {
		return s[:maxBytes]
	}
	return s[:cut]
}

func scrubSecrets(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	if envToken := os.Getenv("ZENTTY_PANE_TOKEN"); envToken != "" {
		s = strings.ReplaceAll(s, envToken, "***")
	}
	return s
}

func sanitizeZenttyArgs(args []string) ([]string, *int) {
	out := make([]string, 0, len(args))
	var textLen *int
	isSend := len(args) >= 2 && args[0] == "pane" && args[1] == "send"
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if isSend && arg == "--" {
			n := len(strings.Join(args[i+1:], " "))
			textLen = &n
			break
		}
		if arg == "--pane-token" {
			out = append(out, arg)
			if i+1 < len(args) {
				out = append(out, "***")
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--pane-token=") {
			out = append(out, "--pane-token=***")
			continue
		}
		out = append(out, arg)
	}
	return out, textLen
}

func applyFailedZenttyCommand(entry *controlLogEntry, args []string, output []byte, err error, secrets ...string) {
	sanitizedArgs, textLen := sanitizeZenttyArgs(args)
	entry.ZenttyArgs = sanitizedArgs
	entry.TextLen = textLen
	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	entry.ZenttyExitCode = intPtr(exitCode)
	cleanedOut := scrubSecrets(string(output), secrets...)
	truncatedOut := truncateUTF8Bytes(cleanedOut, controlLogMaxOutputBytes)
	entry.ZenttyOutput = strPtr(truncatedOut)
}

func inspectLocalHiredRecord(homeDir, paneID string) (hired bool, pid int, alive bool) {
	if homeDir == "" || !paneIDRE.MatchString(paneID) {
		return false, 0, false
	}
	if rejectSymlink(homeDir) != nil || rejectSymlink(hiredRecordsDir(homeDir)) != nil {
		return false, 0, false
	}
	f, err := openPrivateRegular(filepath.Join(hiredRecordsDir(homeDir), paneID+".json"))
	if err != nil {
		return false, 0, false
	}
	var record hiredPaneRecord
	decodeErr := json.NewDecoder(io.LimitReader(f, 4096)).Decode(&record)
	_ = f.Close()
	if decodeErr != nil {
		return false, 0, false
	}
	return true, record.AgentPID, processIsAlive(record.AgentPID)
}
