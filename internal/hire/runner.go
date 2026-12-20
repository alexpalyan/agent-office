package hire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alexpalyan/agent-office/internal/agentbin"
	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func ParseRunnerArgs(args []string) (homeDir string, port int, launchID string, err error) {
	if len(args) != 5 || args[0] != "--home" || args[2] != "--port" {
		return "", 0, "", errors.New("expected --home <absolute-path> --port <1-65535> <launch-id>")
	}
	homeDir = args[1]
	if !filepath.IsAbs(homeDir) || strings.ContainsAny(homeDir, "\r\n\x00") {
		return "", 0, "", errors.New("invalid office home")
	}
	port, err = strconv.Atoi(args[3])
	if err != nil || port < 1 || port > 65535 {
		return "", 0, "", errors.New("invalid office port")
	}
	launchID = args[4]
	if !launchIDPattern.MatchString(launchID) {
		return "", 0, "", errors.New("invalid launch id")
	}
	return homeDir, port, launchID, nil
}

// ParseLocalRunnerArgs parses the CLI-owned mode without changing the server mode.
func ParseLocalRunnerArgs(args []string) (string, string, error) {
	if len(args) != 4 || args[0] != "--home" || args[2] != "--local" {
		return "", "", errors.New("expected --home <absolute-path> --local <launch-id>")
	}
	if !filepath.IsAbs(args[1]) || strings.ContainsAny(args[1], "\r\n\x00") || !launchIDPattern.MatchString(args[3]) {
		return "", "", errors.New("invalid local launch arguments")
	}
	return args[1], args[3], nil
}

func RunLocal(homeDir, launchID string) error {
	launch, err := ConsumeLocalLaunch(homeDir, launchID, time.Now())
	if err != nil {
		return errors.New("invalid or expired launch")
	}
	cwd, err := ValidateWorkingDirectory(launch.CWD, "")
	if err != nil {
		return errors.New("working directory is unavailable")
	}
	if err := os.Chdir(cwd); err != nil {
		return errors.New("could not enter working directory")
	}
	if launch.Title != "" {
		_ = renameOwnPane(launch.Title)
	}
	program, args, extraEnv, err := prepareAgentLaunch(homeDir, launchID, launch)
	if err != nil {
		return err
	}
	if launch.BinaryPath != "" {
		defer removePrivateAgentBin(homeDir, launchID)
	}
	paneID := os.Getenv("ZENTTY_PANE_ID")
	if err := writeReady(homeDir, launchID, paneID); err != nil {
		removeRoleFile(homeDir, launchID)
		return errors.New("could not report new pane identity")
	}
	extraEnv["AGENT_OFFICE_HIRED"] = "1"
	return runTrackedAgent(homeDir, launch.Agent, os.Getenv("ZENTTY_WORKLANE_ID"), paneID, program, args, mergedEnv(os.Environ(), extraEnv))
}

func renameOwnPane(title string) error {
	if !paneIDRE.MatchString(os.Getenv("ZENTTY_PANE_ID")) || !tokenRE.MatchString(os.Getenv("ZENTTY_PANE_TOKEN")) {
		return errors.New("missing Zentty pane identity")
	}
	cli := os.Getenv("ZENTTY_CLI_BIN")
	if cli == "" {
		var err error
		cli, err = exec.LookPath("zentty")
		if err != nil {
			return err
		}
	}
	cmd := exec.Command(cli, "pane", "rename", title)
	cmd.Env = envWithZenttySocket(os.Environ(), os.Getenv("ZENTTY_INSTANCE_SOCKET"))
	return cmd.Run()
}

func envWithZenttySocket(env []string, socket string) []string {
	out := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, "ZENTTY_INSTANCE_SOCKET=") {
			out = append(out, item)
		}
	}
	return append(out, "ZENTTY_INSTANCE_SOCKET="+socket)
}

func Run(homeDir string, port int, launchID string) error {
	if !validServerRuntime(homeDir, port) {
		return errors.New("invalid office runtime configuration")
	}
	launch, err := ConsumeLaunch(homeDir, launchID, time.Now())
	if err != nil {
		return errors.New("invalid or expired launch")
	}
	program, args, extraEnv, err := prepareAgentLaunch(homeDir, launchID, launch)
	if err != nil {
		return err
	}
	if launch.BinaryPath != "" {
		defer removePrivateAgentBin(homeDir, launchID)
	}
	if err := notifyReady(homeDir, port, launchID); err != nil {
		removeRoleFile(homeDir, launchID)
		return errors.New("could not report the new pane to Agent Office")
	}
	return runTrackedAgent(homeDir, launch.Agent, os.Getenv("ZENTTY_WORKLANE_ID"), os.Getenv("ZENTTY_PANE_ID"), program, args, mergedEnv(os.Environ(), extraEnv))
}

func removeRoleFile(homeDir, launchID string) {
	if launchIDPattern.MatchString(launchID) {
		_ = os.Remove(filepath.Join(homeDir, "hire", "roles", launchID+".md"))
	}
}

func prepareAgentLaunch(homeDir, launchID string, launch launchFile) (string, []string, map[string]string, error) {
	spec, ok := findSpec(launch.Agent)
	if !ok {
		return "", nil, nil, errors.New("unknown agent")
	}
	if err := validateRoleArgs(launch.Agent, launch.AgentArgs); err != nil {
		return "", nil, nil, errInvalidRoleArgs
	}
	program := ""
	wrapped := false
	if launch.BinaryPath != "" {
		if err := agentbin.Validate(launch.Agent, launch.BinaryPath); err != nil {
			return "", nil, nil, err
		}
		program, wrapped = findAgentWrapper(spec.binary, os.Environ())
		if !wrapped {
			program = launch.BinaryPath
		}
	} else {
		var err error
		program, err = findAgentExecutable(spec.binary, os.Environ(), exec.LookPath)
		if err != nil {
			return "", nil, nil, errors.New("agent executable is unavailable in panel PATH")
		}
	}
	rolePath := ""
	if launch.Agent == "claude" {
		var err error
		rolePath, err = WriteRoleFile(homeDir, launchID, launch.Role)
		if err != nil {
			return "", nil, nil, errors.New("could not prepare role file")
		}
	}
	args, extraEnv, err := buildCommand(launch, rolePath, program)
	if err != nil {
		if rolePath != "" {
			_ = os.Remove(rolePath)
		}
		return "", nil, nil, err
	}
	if launch.BinaryPath != "" {
		binDir, err := preparePrivateAgentBin(homeDir, launchID, spec.binary, launch.BinaryPath)
		if err != nil {
			if rolePath != "" {
				_ = os.Remove(rolePath)
			}
			return "", nil, nil, err
		}
		extraEnv["PATH"] = binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	return program, args, extraEnv, nil
}

// findAgentExecutable prefers Zentty's wrapped binaries so the terminal can
// identify the active agent. The environment comes from the newly split pane;
// normal PATH lookup remains the fallback for non-Zentty environments.
func findAgentExecutable(binary string, env []string, lookPath func(string) (string, error)) (string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if wrapper, ok := findAgentWrapper(binary, env); ok {
		return wrapper, nil
	}
	return lookPath(binary)
}

func findAgentWrapper(binary string, env []string) (string, bool) {
	values := make(map[string]string, len(env))
	for _, item := range env {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			values[key] = value
		}
	}
	seen := map[string]bool{}
	for _, key := range []string{"ZENTTY_ALL_WRAPPER_BIN_DIRS", "ZENTTY_WRAPPER_BIN_DIRS", "ZENTTY_WRAPPER_BIN_DIR"} {
		for _, dir := range filepath.SplitList(values[key]) {
			dir = strings.TrimSpace(dir)
			if dir == "" || !filepath.IsAbs(dir) || seen[dir] {
				continue
			}
			seen[dir] = true
			for _, candidate := range []string{filepath.Join(dir, binary), filepath.Join(dir, binary, binary)} {
				info, err := os.Stat(candidate)
				if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
					return candidate, true
				}
			}
		}
	}
	return "", false
}

func privateAgentBinDir(homeDir, launchID string) string {
	return filepath.Join(homeDir, "hire", "bin", launchID)
}

func preparePrivateAgentBin(homeDir, launchID, binary, target string) (string, error) {
	if !launchIDPattern.MatchString(launchID) {
		return "", errors.New("invalid launch id")
	}
	if err := ensurePrivateDir(filepath.Join(homeDir, "hire")); err != nil {
		return "", errors.New("could not prepare private agent bin")
	}
	binRoot := filepath.Join(homeDir, "hire", "bin")
	if err := ensurePrivateDir(binRoot); err != nil {
		return "", errors.New("could not prepare private agent bin")
	}
	dir := privateAgentBinDir(homeDir, launchID)
	if err := ensurePrivateDir(dir); err != nil {
		return "", errors.New("could not prepare private agent bin")
	}
	if err := os.Symlink(target, filepath.Join(dir, binary)); err != nil {
		_ = os.RemoveAll(dir)
		return "", errors.New("could not prepare private agent bin")
	}
	return dir, nil
}

func removePrivateAgentBin(homeDir, launchID string) {
	if !launchIDPattern.MatchString(launchID) {
		return
	}
	root := filepath.Join(homeDir, "hire", "bin")
	if rejectSymlink(homeDir) != nil || rejectSymlink(filepath.Join(homeDir, "hire")) != nil || rejectSymlink(root) != nil {
		return
	}
	dir := privateAgentBinDir(homeDir, launchID)
	info, err := os.Lstat(dir)
	if err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		_ = os.RemoveAll(dir)
	}
}

func runAgent(program string, args, env []string) error {
	return runAgentLifecycle(program, args, env, nil, nil)
}

func runTrackedAgent(homeDir, agent, worklaneID, paneID, program string, args, env []string) error {
	return runTrackedAgentWithBootTime(homeDir, agent, worklaneID, paneID, program, args, env, systemBootTime)
}

func runTrackedAgentWithBootTime(homeDir, agent, worklaneID, paneID, program string, args, env []string, bootTimeSource func() (time.Time, error)) error {
	bootTime, err := bootTimeSource()
	if err != nil {
		fmt.Fprintln(os.Stderr, "hire-run: could not read system boot time; continuing without hired-pane record")
		return runAgent(program, args, env)
	}
	recordWritten := false
	return runAgentLifecycle(program, args, env, func(agentPID int) error {
		err := writeHiredPaneRecord(homeDir, paneID, hiredPaneRecord{
			Agent: agent, WorklaneID: worklaneID, PID: os.Getpid(), AgentPID: agentPID, BootTime: bootTime, CreatedAt: time.Now().UTC(),
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "hire-run: could not write hired-pane record; continuing without it")
			return nil
		}
		recordWritten = true
		return nil
	}, func() {
		if recordWritten {
			removeHiredPaneRecord(homeDir, paneID)
		}
	}, func() bool { return hiredPaneMarkedDismissing(homeDir, paneID) })
}

func runAgentLifecycle(program string, args, env []string, onStarted func(int) error, onStop func(), dismissRequested ...func() bool) error {
	command := exec.Command(program, args...)
	command.Env = env
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	// Catch terminal signals in the wrapper without leaving SIG_IGN for the
	// agent to inherit across exec. The child remains in the terminal's group
	// and receives SIGINT/SIGQUIT directly; the wrapper only forwards TERM/HUP.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := command.Start(); err != nil {
		return err
	}
	var cleanupOnce sync.Once
	cleanup := func() {
		if onStop != nil {
			cleanupOnce.Do(onStop)
		}
	}
	defer cleanup()
	if onStarted != nil {
		if err := onStarted(command.Process.Pid); err != nil {
			_ = command.Process.Kill()
			_ = command.Wait()
			return err
		}
	}
	wait := make(chan error, 1)
	go func() { wait <- command.Wait() }()
	for {
		select {
		case err := <-wait:
			dismissing := len(dismissRequested) > 0 && dismissRequested[0]()
			if err != nil && !dismissing {
				return err
			}
			return closeOwnPane()
		case received := <-signals:
			if received == os.Interrupt || received == syscall.SIGQUIT {
				continue
			}
			cleanup()
			if command.Process != nil {
				if err := command.Process.Signal(received); err != nil && !errors.Is(err, os.ErrProcessDone) {
					return err
				}
			}
		}
	}
}

func closeOwnPane() error {
	paneID, token, worklaneID := os.Getenv("ZENTTY_PANE_ID"), os.Getenv("ZENTTY_PANE_TOKEN"), os.Getenv("ZENTTY_WORKLANE_ID")
	if !paneIDRE.MatchString(paneID) || !worklaneRE.MatchString(worklaneID) || !tokenRE.MatchString(token) {
		return errors.New("missing Zentty pane credentials")
	}
	cli := os.Getenv("ZENTTY_CLI_BIN")
	if cli == "" {
		var err error
		cli, err = exec.LookPath("zentty")
		if err != nil {
			return errors.New("zentty executable is unavailable")
		}
	}
	cmd := exec.Command(cli, "pane", "close", "--pane-id", paneID, "--worklane-id", worklaneID, "--pane-token", token)
	cmd.Env = zentty.CommandEnv(os.Getenv("ZENTTY_INSTANCE_SOCKET"))
	return cmd.Run()
}

func buildCommand(launch launchFile, rolePath, program string) ([]string, map[string]string, error) {
	if !modelIDRE.MatchString(launch.Model) {
		return nil, nil, errors.New("invalid model id")
	}
	if launch.Effort != "" && !effortPattern.MatchString(launch.Effort) {
		return nil, nil, errors.New("invalid reasoning effort")
	}
	if err := validateRoleArgs(launch.Agent, launch.AgentArgs); err != nil {
		return nil, nil, errInvalidRoleArgs
	}
	var args []string
	env := map[string]string{}
	if launch.Model != "default" {
		args = append(args, "--model", launch.Model)
	}
	args = append(args, launch.AgentArgs...)
	switch launch.Agent {
	case "claude":
		if rolePath == "" {
			return nil, nil, errors.New("missing Claude role file")
		}
		args = append(args, "--append-system-prompt-file", rolePath)
		if launch.Effort != "" && launch.Effort != "default" {
			args = append(args, "--effort", launch.Effort)
		}
		if launch.Task != "" {
			args = append(args, "--", launch.Task)
		}
	case "codex":
		encoded, err := json.Marshal(launch.Role)
		if err != nil {
			return nil, nil, errors.New("could not encode Codex role")
		}
		args = append(args, "-c", "developer_instructions="+string(encoded))
		if launch.Effort != "" && launch.Effort != "default" {
			args = append(args, "-c", "model_reasoning_effort=\""+launch.Effort+"\"")
		}
		if launch.Task != "" {
			args = append(args, "--", launch.Task)
		}
	case "gemini":
		if launch.Task != "" {
			args = append(args, "--prompt-interactive", "Role:\n"+launch.Role+"\n\nTask:\n"+launch.Task)
		}
	case "agy":
		// AGY has no supported system-prompt file/config flag here. Keep the role
		// in its first interactive message; with no task, send no message and the
		// role therefore remains unknown to AGY (documented launch exception).
		if launch.Task != "" {
			args = append(args, "--prompt-interactive", "Role:\n"+launch.Role+"\n\nTask:\n"+launch.Task)
		}
	default:
		return nil, nil, errors.New("unsupported agent")
	}
	_ = program
	return args, env, nil
}

func notifyReady(homeDir string, port int, launchID string) error {
	paneID := os.Getenv("ZENTTY_PANE_ID")
	worklaneID := os.Getenv("ZENTTY_WORKLANE_ID")
	if !launchIDPattern.MatchString(launchID) || !paneIDRE.MatchString(paneID) || !worklaneRE.MatchString(worklaneID) {
		return errors.New("missing Zentty panel identity")
	}
	token := auth.ReadSecretFile(filepath.Join(homeDir, auth.AuthTokenFile))
	if token == "" {
		return errors.New("missing office token")
	}
	payload, err := json.Marshal(Ready{LaunchID: launchID, PaneID: paneID, WorklaneID: worklaneID})
	if err != nil {
		return err
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/hire/ready", port)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errors.New("office rejected panel identity")
	}
	return nil
}

func mergedEnv(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			out = append(out, entry)
			continue
		}
		if _, replace := extra[key]; !replace {
			out = append(out, entry)
		}
	}
	for key, value := range extra {
		out = append(out, key+"="+value)
	}
	return out
}
