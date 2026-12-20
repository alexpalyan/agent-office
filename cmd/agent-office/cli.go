package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alexpalyan/agent-office/claude-plugin"
	"github.com/alexpalyan/agent-office/internal/agentbin"
	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/install"
)

type healthCheckResult struct {
	Reachable bool
	Proven    bool
	Version   string
	Agents    int
	Sessions  int
	HooksSeen int64
}

func checkOfficeHealth(homeDir string, port int) healthCheckResult {
	tok := auth.ReadSecretFile(filepath.Join(homeDir, auth.AuthTokenFile))
	chal, _ := auth.RandomHex(16)
	url := fmt.Sprintf("http://127.0.0.1:%d/health?challenge=%s", port, chal)
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := client.Get(url)
	if err != nil {
		return healthCheckResult{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return healthCheckResult{}
	}
	var body struct {
		Status    string `json:"status"`
		Version   string `json:"version"`
		Agents    int    `json:"agents"`
		Sessions  int    `json:"sessions"`
		HooksSeen int64  `json:"hooksSeen"`
		Proof     string `json:"proof"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&body) != nil || body.Status != "ok" {
		return healthCheckResult{}
	}
	proven := false
	if tok != "" && chal != "" && body.Proof != "" {
		mac := hmac.New(sha256.New, []byte(tok))
		mac.Write([]byte("office-health:" + chal))
		expected := hex.EncodeToString(mac.Sum(nil))
		proven = hmac.Equal([]byte(expected), []byte(body.Proof))
	}
	return healthCheckResult{
		Reachable: true,
		Proven:    proven,
		Version:   body.Version,
		Agents:    body.Agents,
		Sessions:  body.Sessions,
		HooksSeen: body.HooksSeen,
	}
}

func runStop(args []string) {
	rt := config.LoadRuntime()
	os.Exit(execStop(rt.HomeDir, rt.Port, checkOfficeHealth, syscall.Kill, os.Stdout, os.Stderr))
}

func execStop(
	homeDir string,
	port int,
	healthFn func(string, int) healthCheckResult,
	killFn func(int, syscall.Signal) error,
	out, errOut io.Writer,
) int {
	hc := healthFn(homeDir, port)
	if !hc.Reachable {
		_, _ = fmt.Fprintf(out, "Agent Office is not running on 127.0.0.1:%d.\n", port)
		return 0
	}
	if !hc.Proven {
		_, _ = fmt.Fprintf(errOut, "Port %d answered /health without a valid office HMAC proof; refusing to stop an unrelated process.\n", port)
		return 1
	}

	pidPath := filepath.Join(homeDir, "server.pid")
	pid := readPIDFile(pidPath)
	if pid <= 0 {
		pid = findListenerPID(port)
	}
	if pid <= 0 {
		_, _ = fmt.Fprintf(errOut, "Verified Agent Office on port %d, but could not determine its PID.\n", port)
		return 1
	}

	if err := killFn(pid, syscall.SIGTERM); err != nil {
		_, _ = fmt.Fprintf(errOut, "Failed to stop PID %d: %v\n", pid, err)
		return 1
	}
	_ = os.Remove(pidPath)
	_, _ = fmt.Fprintf(out, "Stopped Agent Office (pid %d).\n", pid)
	return 0
}

func readPIDFile(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	p, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || p <= 1 {
		return 0
	}
	return p
}

func findListenerPID(port int) int {
	out, err := exec.Command("lsof", "-nP", fmt.Sprintf("-iTCP:%d", port), "-sTCP:LISTEN", "-t").Output()
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if p, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && p > 1 {
			return p
		}
	}
	return 0
}

func runOpen(args []string) {
	fs := flag.NewFlagSet("open", flag.ExitOnError)
	printOnly := fs.Bool("print", false, "Print the link instead of opening a browser")
	_ = fs.Parse(args)

	rt := config.LoadRuntime()
	tok := auth.ReadSecretFile(filepath.Join(rt.HomeDir, auth.AuthTokenFile))
	if tok == "" {
		fmt.Fprintln(os.Stderr, "No valid auth-token found; start the server first.")
		os.Exit(1)
	}
	hc := checkOfficeHealth(rt.HomeDir, rt.Port)
	if !hc.Reachable {
		fmt.Fprintf(os.Stderr, "Agent Office is not running on 127.0.0.1:%d.\n", rt.Port)
		os.Exit(1)
	}
	if !hc.Proven {
		fmt.Fprintf(os.Stderr, "Port %d failed HMAC proof check; refusing to hand over token.\n", rt.Port)
		os.Exit(1)
	}

	baseURL := fmt.Sprintf("http://%s:%d/", rt.Host, rt.Port)
	if *printOnly {
		fmt.Printf("%s#token=%s\n", baseURL, tok)
		return
	}
	openOfficeInBrowser(rt.HomeDir, baseURL, tok, openBrowser)
}

func runDoctor(args []string) {
	rt := config.LoadRuntime()
	paths := install.ResolvePaths()
	execDoctor(rt, paths, checkOfficeHealth, os.Stdout)
}

func execDoctor(
	rt config.Runtime,
	paths install.Paths,
	healthFn func(string, int) healthCheckResult,
	out io.Writer,
) {
	execDoctorWithClaude(rt, paths, healthFn, out, exec.LookPath, runClaudeCommand)
}

func execDoctorWithClaude(
	rt config.Runtime,
	paths install.Paths,
	healthFn func(string, int) healthCheckResult,
	out io.Writer,
	lookPath lookPathFunc,
	run claudeRunFunc,
) {
	binPath, _ := os.Executable()
	_, _ = fmt.Fprintf(out, "Binary: %s\n", binPath)
	if runtime.GOOS != "darwin" {
		_, _ = fmt.Fprintf(out, "Platform: %s (macOS notifications, LaunchAgent, and sysctl PID start-time check are unavailable)\n", runtime.GOOS)
	}
	if _, err := exec.LookPath("lsof"); err != nil {
		_, _ = fmt.Fprintln(out, "lsof:   not found (antigravity presence check unavailable; sessions will not be auto-closed)")
	}
	_, _ = fmt.Fprintf(out, "Home:   %s\n", rt.HomeDir)
	for _, agent := range []string{"claude", "codex", "gemini", "agy"} {
		path, configured, valid, err := agentbin.Configured(agent, os.Environ())
		if !configured {
			continue
		}
		if valid {
			_, _ = fmt.Fprintf(out, "Agent bin: %s=%s (valid)\n", agentbin.EnvName(agent), path)
		} else {
			_, _ = fmt.Fprintf(out, "Agent bin: %s=%s (invalid: %v)\n", agentbin.EnvName(agent), path, err)
		}
	}

	cfg, _, clientErr := auth.LoadClientConfig(rt.HomeDir)
	if cfg != nil {
		checkDoctorClient(out, cfg)
	} else {
		checkDoctorServer(out, rt, healthFn)
		if clientErr != nil {
			_, _ = fmt.Fprintf(out, "Client: invalid client.json (%v)\n", clientErr)
		}
	}

	var validBins []string
	validBins = append(validBins, checkConfigHooks(out, "claude", paths.ClaudeSettings)...)
	checkClaudePlugin(out, lookPath, run)
	validBins = append(validBins, checkConfigHooks(out, "codex", paths.CodexHooks)...)
	validBins = append(validBins, checkConfigHooks(out, "antigravity", paths.AgyHooks)...)
	validBins = append(validBins, checkConfigHooks(out, "gemini", paths.GeminiSettings)...)

	installedBin := install.InstalledBinPath(rt.HomeDir)
	if len(validBins) > 0 {
		usesCopy := false
		for _, bp := range validBins {
			if filepath.Clean(bp) == filepath.Clean(installedBin) {
				usesCopy = true
				break
			}
		}
		if !usesCopy {
			if _, err := os.Stat(installedBin); err == nil {
				plistUsed := false
				if paths.HomeDir != "" {
					if plistRaw, pErr := os.ReadFile(install.CompanionPlistPath(paths.HomeDir)); pErr == nil {
						if strings.Contains(string(plistRaw), installedBin) {
							plistUsed = true
						}
					}
				}
				if plistUsed {
					_, _ = fmt.Fprintf(out, "Note:   copy at %s is used by companion LaunchAgent; run join again (or re-register) to move it to PATH\n", installedBin)
				} else {
					_, _ = fmt.Fprintf(out, "Note:   unused copy at %s (hooks do not use it; safe to remove)\n", installedBin)
				}
			}
		}
	}

	if pathBin, err := exec.LookPath("agent-office"); err == nil {
		if pathInfo, err := os.Stat(pathBin); err == nil {
			for _, bp := range validBins {
				hookInfo, err := os.Stat(bp)
				if err != nil {
					continue
				}
				if !os.SameFile(pathInfo, hookInfo) && pathInfo.ModTime().After(hookInfo.ModTime()) {
					_, _ = fmt.Fprintf(out, "Note:   newer agent-office in PATH (%s) than %s — run install-hooks to update\n", pathBin, bp)
					break
				}
			}
		}
	}
}

func checkDoctorServer(out io.Writer, rt config.Runtime, healthFn func(string, int) healthCheckResult) {
	tok := auth.ReadSecretFile(filepath.Join(rt.HomeDir, auth.AuthTokenFile))
	if tok != "" {
		_, _ = fmt.Fprintln(out, "Token:  ok (0600)")
	} else {
		_, _ = fmt.Fprintln(out, "Token:  missing or insecure permissions")
	}

	if _, err := os.Stat(filepath.Join(rt.HomeDir, "chat.db")); err == nil {
		_, _ = fmt.Fprintln(out, "DB:     chat.db present")
	} else {
		_, _ = fmt.Fprintln(out, "DB:     chat.db not created yet")
	}

	hc := healthFn(rt.HomeDir, rt.Port)
	switch {
	case !hc.Reachable:
		_, _ = fmt.Fprintf(out, "Server: not running on 127.0.0.1:%d\n", rt.Port)
	case !hc.Proven:
		_, _ = fmt.Fprintf(out, "Server: port %d responded, but HMAC proof FAILED\n", rt.Port)
	default:
		_, _ = fmt.Fprintf(out, "Server: ok (%s, sessions=%d, agents=%d, hooksSeen=%d)\n", hc.Version, hc.Sessions, hc.Agents, hc.HooksSeen)
	}
}

func checkDoctorClient(out io.Writer, cfg *auth.ClientConfig) {
	_, _ = fmt.Fprintf(out, "Client: %s (%s)\n", cfg.Name, cfg.URL)
	_, _ = fmt.Fprintln(out, "Client key: present (private client.json, written as 0600 by join)")

	client := hook.Client{BaseURL: cfg.URL, Token: cfg.Key}
	status, data, err := client.DoSigned(http.MethodGet, "/companion/status", nil, 2*time.Second)
	switch {
	case err != nil:
		_, _ = fmt.Fprintln(out, "Office connection: unavailable")
		return
	case status != http.StatusOK:
		_, _ = fmt.Fprintf(out, "Office connection: signed check failed (HTTP %d)\n", status)
		return
	}

	var companion struct {
		Online *bool `json:"online"`
	}
	if json.Unmarshal(data, &companion) != nil || companion.Online == nil {
		_, _ = fmt.Fprintln(out, "Office connection: unexpected companion status response")
		return
	}
	_, _ = fmt.Fprintln(out, "Office connection: signed check ok")
	if *companion.Online {
		_, _ = fmt.Fprintln(out, "Companion: online")
	} else {
		_, _ = fmt.Fprintln(out, "Companion: offline")
	}
}

type lookPathFunc func(string) (string, error)
type claudeRunFunc func(string, ...string) ([]byte, error)

func checkClaudePlugin(out io.Writer, lookPath lookPathFunc, run claudeRunFunc) {
	claudePath, err := lookPath("claude")
	if err != nil {
		_, _ = fmt.Fprintln(out, "Claude Code mod: unknown (claude CLI not found)")
		return
	}
	data, err := run(claudePath, "plugin", "list", "--json")
	if err != nil {
		_, _ = fmt.Fprintf(out, "Claude Code mod: check failed (%v)\n", err)
		return
	}
	var plugins []struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.Unmarshal(data, &plugins); err != nil {
		_, _ = fmt.Fprintf(out, "Claude Code mod: check failed (invalid plugin list: %v)\n", err)
		return
	}
	for _, plugin := range plugins {
		if plugin.ID == install.ClaudePluginID {
			state := "installed"
			if !plugin.Enabled {
				state = "disabled"
			}
			_, _ = fmt.Fprintf(out, "Claude Code mod: %s (%s v%s)\n", state, plugin.ID, plugin.Version)
			return
		}
	}
	_, _ = fmt.Fprintln(out, "Claude Code mod: not installed")
}

func runClaudeCommand(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	return cmd.CombinedOutput()
}

func checkConfigHooks(out io.Writer, tool, file string) []string {
	data, err := os.ReadFile(file)
	if err != nil {
		_, _ = fmt.Fprintf(out, "Hooks [%s]: not found (%s)\n", tool, file)
		return nil
	}
	text := string(data)
	binPaths := install.ExtractHookBinaries(data)
	hasGo := len(binPaths) > 0 || strings.Contains(text, "agent-office")
	hasLegacy := install.IsLegacyCommand(text)
	var missingBins []string
	var validBins []string
	for _, bp := range binPaths {
		st, statErr := os.Stat(bp)
		if statErr != nil || st.IsDir() || st.Mode().Perm()&0o111 == 0 {
			missingBins = append(missingBins, bp)
		} else {
			validBins = append(validBins, bp)
		}
	}
	switch {
	case hasGo && hasLegacy:
		_, _ = fmt.Fprintf(out, "Hooks [%s]: Go binary + LEGACY Python/sh entries found (%s) — run install-hooks to migrate\n", tool, file)
	case len(missingBins) > 0:
		_, _ = fmt.Fprintf(out, "Hooks [%s]: binary missing or not executable (%s) — run install-hooks\n", tool, strings.Join(missingBins, ", "))
	case hasGo:
		_, _ = fmt.Fprintf(out, "Hooks [%s]: ok (%s)\n", tool, file)
		if tool == "codex" {
			_, _ = fmt.Fprintln(out, "  warning: Codex requires approving updated hook commands in /hooks (trusted_hash)")
		}
	case hasLegacy:
		_, _ = fmt.Fprintf(out, "Hooks [%s]: legacy Python/sh entries (%s)\n", tool, file)
	default:
		_, _ = fmt.Fprintf(out, "Hooks [%s]: not installed (%s)\n", tool, file)
	}
	return validBins
}

func runInstallHooks(args []string, uninstall bool) {
	name := "install-hooks"
	if uninstall {
		name = "uninstall-hooks"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	toolFlag := fs.String("tool", "all", "Tool to configure: all, claude, codex, antigravity, gemini")
	dryRun := fs.Bool("dry-run", false, "Show planned changes without writing files")
	noStatus := fs.Bool("no-status-line", false, "Skip Claude statusLine")
	statusOnly := fs.Bool("status-line-only", false, "Only configure Claude statusLine")
	binPathFlag := fs.String("bin-path", "", "Explicit path to agent-office binary for hooks (no copy)")
	copyFlag := fs.Bool("copy", false, "Copy binary to $AGENT_OFFICE_HOME/bin/agent-office")
	_ = fs.Parse(args)

	exePath, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to resolve executable path: %v\n", err)
		os.Exit(1)
	}

	paths := install.ResolvePaths()
	var claudePath string
	var claudeErr error
	if *toolFlag == "all" || *toolFlag == "claude" {
		claudePath, claudeErr = exec.LookPath("claude")
		if !uninstall {
			var claudeVersion string
			if claudeErr == nil {
				claudeVersion, claudeErr = install.CheckClaudeVersion(claudePath, runClaudeCommand)
			} else {
				claudeVersion, claudeErr = install.CheckClaudeVersion("", runClaudeCommand)
			}
			if *dryRun {
				reportClaudeVersionCheck(os.Stdout, claudeVersion, claudeErr)
			}
			if claudeErr != nil {
				fmt.Fprintf(os.Stderr, "[claude] error: %v\n", claudeErr)
			}
		}
	}
	var targets []string
	if *toolFlag == "all" {
		targets = []string{"claude", "codex", "antigravity", "gemini"}
	} else {
		targets = []string{*toolFlag}
	}
	if claudeErr != nil && !uninstall {
		filtered := targets[:0]
		for _, target := range targets {
			if target != "claude" {
				filtered = append(filtered, target)
			}
		}
		targets = filtered
	}
	if len(targets) == 0 && claudeErr != nil {
		os.Exit(1)
	}
	hookBinPath := exePath
	if !uninstall {
		resolvedPath, reason, needCopy, resErr := install.ResolveHookBinary(install.ResolveBinaryOptions{
			BinPathFlag: *binPathFlag,
			ForceCopy:   *copyFlag,
			OfficeHome:  paths.OfficeHome,
			ExePath:     exePath,
		})
		if resErr != nil {
			fmt.Fprintf(os.Stderr, "[binary] error: %v\n", resErr)
			os.Exit(1)
		}
		hookBinPath = resolvedPath
		if *dryRun {
			if needCopy {
				fmt.Printf("[binary] would copy %s -> %s (%s)\n", exePath, hookBinPath, reason)
			} else {
				fmt.Printf("[binary] using %s (%s)\n", hookBinPath, reason)
			}
		} else if needCopy {
			dst, copied, copyErr := install.InstallBinary(exePath, paths.OfficeHome)
			if copyErr != nil {
				fmt.Fprintf(os.Stderr, "[binary] error: %v\n", copyErr)
				os.Exit(1)
			}
			hookBinPath = dst
			if copied {
				fmt.Printf("[binary] installed (%s)\n", dst)
			}
		} else {
			fmt.Printf("[binary] using %s (%s)\n", hookBinPath, reason)
		}
	}
	opts := install.Options{
		BinPath:        hookBinPath,
		DryRun:         *dryRun,
		NoStatusLine:   *noStatus,
		StatusLineOnly: *statusOnly,
	}

	failed := claudeErr != nil && !uninstall
	for _, t := range targets {
		var res install.Result
		var extraResults []install.Result
		var opErr error
		var modChanges []string
		if t == "claude" && (uninstall || *noStatus) {
			modChanges, opErr = install.UninstallClaudeMod(paths.OfficeHome, claudePath, *dryRun, runClaudeCommand)
			if opErr != nil {
				fmt.Fprintf(os.Stderr, "[claude] error: %v\n", opErr)
				failed = true
				if !uninstall {
					continue
				}
			}
		}
		if t == "claude" {
			if uninstall {
				res, opErr = install.UninstallClaude(paths, opts)
			} else {
				res, opErr = install.InstallClaude(paths, opts)
			}
		} else {
			if uninstall {
				res, opErr = install.UninstallTool(t, paths, opts)
				if t == "antigravity" && opErr == nil {
					var sl install.Result
					sl, opErr = install.UninstallAgyStatusLine(paths, *dryRun)
					if opErr == nil {
						extraResults = append(extraResults, sl)
					}
				}
			} else {
				res, opErr = install.InstallTool(t, paths, opts)
				if t == "antigravity" && !*noStatus && opErr == nil {
					var sl install.Result
					sl, opErr = install.InstallAgyStatusLine(paths, hookBinPath, *dryRun)
					if opErr == nil {
						extraResults = append(extraResults, sl)
					}
				}
			}
		}
		if opErr != nil {
			fmt.Fprintf(os.Stderr, "[%s] error: %v\n", t, opErr)
			failed = true
			continue
		}
		if t == "claude" {
			if !uninstall && !*noStatus {
				modChanges, opErr = install.InstallClaudeMod(paths.OfficeHome, paths.ClaudeSettings, claudePath, hookBinPath, config.Version, claudeplugin.Files, *dryRun, runClaudeCommand)
			}
			if opErr != nil {
				fmt.Fprintf(os.Stderr, "[claude] error: %v\n", opErr)
				failed = true
				continue
			}
			res.Changes = append(res.Changes, modChanges...)
			if len(modChanges) > 0 {
				res.Changed = true
			}
		}
		printInstallResult(os.Stdout, res, *dryRun, uninstall)
		for _, extra := range extraResults {
			printInstallResult(os.Stdout, extra, *dryRun, uninstall)
		}
	}
	if uninstall && !*dryRun {
		if removed, err := install.UninstallCompanionLaunchAgent(paths.HomeDir, true); err != nil {
			fmt.Fprintf(os.Stderr, "[companion] warning: %v\n", err)
		} else if removed {
			fmt.Println("[companion] removed LaunchAgent")
		}
	}
	if failed {
		os.Exit(1)
	}
}

func printInstallResult(out io.Writer, res install.Result, dryRun, uninstall bool) {
	action := "unchanged"
	if res.Changed {
		if dryRun {
			action = "would update"
		} else if uninstall {
			action = "removed"
		} else {
			action = "updated"
		}
	}
	fmt.Fprintf(out, "[%s] %s (%s)\n", res.Tool, action, res.File)
	if dryRun {
		for _, ch := range res.Changes {
			fmt.Fprintf(out, "  - %s\n", ch)
		}
	}
	for _, note := range res.Notes {
		fmt.Fprintf(out, "  note: %s\n", note)
	}
}

func reportClaudeVersionCheck(out io.Writer, version string, err error) {
	if err == nil {
		fmt.Fprintf(out, "[claude] version check: %s (minimum %s) supported\n", version, install.MinClaudeCodeVersion)
		return
	}
	if version != "" {
		fmt.Fprintf(out, "[claude] version check: %s (minimum %s) unsupported: %v\n", version, install.MinClaudeCodeVersion, err)
		return
	}
	fmt.Fprintf(out, "[claude] version check unavailable (minimum %s): %v\n", install.MinClaudeCodeVersion, err)
}
