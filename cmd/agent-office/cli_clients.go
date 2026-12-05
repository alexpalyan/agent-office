package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/companion"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/install"
)

func runPair(args []string) {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	name := fs.String("name", "", "Client name (e.g. work)")
	noWait := fs.Bool("no-wait", false, "Print pairing code and exit without waiting")
	_ = fs.Parse(args)

	if strings.TrimSpace(*name) == "" && fs.NArg() > 0 {
		*name = fs.Arg(0)
	}
	if !auth.ClientNamePattern.MatchString(strings.TrimSpace(*name)) {
		fmt.Fprintln(os.Stderr, "Usage: agent-office pair --name <name> [--no-wait] (letters, digits, _, -)")
		os.Exit(2)
	}

	rt := config.LoadRuntime()
	c := hook.NewClient(rt.HomeDir, rt.Port)
	if c.Token == "" {
		fmt.Fprintf(os.Stderr, "Missing office auth-token in %s; start the server first.\n", rt.HomeDir)
		os.Exit(1)
	}
	body, _ := json.Marshal(map[string]string{"name": strings.TrimSpace(*name)})
	status, respBytes, err := c.DoSigned(http.MethodPost, "/clients/pair", body, 5*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to contact office server on 127.0.0.1:%d: %v\n", rt.Port, err)
		os.Exit(1)
	}
	if status != http.StatusOK {
		fmt.Fprintf(os.Stderr, "Pair failed (%d): %s\n", status, strings.TrimSpace(string(respBytes)))
		os.Exit(1)
	}
	var out struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Code string `json:"code"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil || out.Code == "" {
		fmt.Fprintf(os.Stderr, "Unexpected server response: %s\n", string(respBytes))
		os.Exit(1)
	}
	fmt.Printf("Pairing code for %q (valid 5m): %s\n", out.Name, out.Code)
	fmt.Printf("Run on the client account:\n  agent-office join http://127.0.0.1:%d --code %s\n", rt.Port, out.Code)
	if *noWait {
		return
	}

	deadline := time.Now().Add(auth.PairingTTL + 5*time.Second)
	for time.Now().Before(deadline) {
		st, data, err := c.DoSigned(http.MethodGet, "/clients/pair/"+out.ID+"?wait=25", nil, 30*time.Second)
		if err != nil || st != http.StatusOK {
			break
		}
		var pr auth.PairingRecord
		if json.Unmarshal(data, &pr) != nil {
			break
		}
		switch pr.Status {
		case "joined":
			fmt.Printf("Joined: %s\n", pr.Name)
			return
		case "expired":
			fmt.Fprintln(os.Stderr, "Pairing code expired or burned.")
			os.Exit(1)
		}
	}
}

type joinOptions struct {
	URL           string
	Code          string
	NoLaunchAgent bool
	BinPathFlag   string
	ForceCopy     bool
}

func parseJoinArgs(args []string) (joinOptions, error) {
	var opts joinOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--no-launch-agent" || a == "--no-launchd":
			opts.NoLaunchAgent = true
		case a == "--copy":
			opts.ForceCopy = true
		case a == "--bin-path":
			if i+1 >= len(args) {
				return joinOptions{}, fmt.Errorf("--bin-path requires a value")
			}
			i++
			opts.BinPathFlag = strings.TrimSpace(args[i])
		case strings.HasPrefix(a, "--bin-path="):
			opts.BinPathFlag = strings.TrimSpace(strings.TrimPrefix(a, "--bin-path="))
		case a == "--url":
			if i+1 >= len(args) {
				return joinOptions{}, fmt.Errorf("--url requires a value")
			}
			i++
			opts.URL = strings.TrimSpace(args[i])
		case strings.HasPrefix(a, "--url="):
			opts.URL = strings.TrimSpace(strings.TrimPrefix(a, "--url="))
		case a == "--code":
			if i+1 >= len(args) {
				return joinOptions{}, fmt.Errorf("--code requires a value")
			}
			i++
			opts.Code = strings.TrimSpace(args[i])
		case strings.HasPrefix(a, "--code="):
			opts.Code = strings.TrimSpace(strings.TrimPrefix(a, "--code="))
		case strings.HasPrefix(a, "-"):
			return joinOptions{}, fmt.Errorf("unknown flag: %s", a)
		default:
			if opts.URL == "" {
				opts.URL = strings.TrimSpace(a)
			} else {
				return joinOptions{}, fmt.Errorf("unexpected argument: %s", a)
			}
		}
	}
	if opts.URL == "" || opts.Code == "" {
		return joinOptions{}, fmt.Errorf("missing url or code")
	}
	return opts, nil
}

func runJoin(args []string) {
	jopts, err := parseJoinArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Usage: agent-office join <url> --code <code> [--no-launch-agent] [--bin-path <path>] [--copy]")
		os.Exit(2)
	}
	rawURL, code := jopts.URL, jopts.Code
	if !auth.IsLoopbackURL(rawURL) {
		fmt.Fprintf(os.Stderr, "Refusing non-loopback URL %q (must be http://127.0.0.1, localhost, or [::1])\n", rawURL)
		os.Exit(1)
	}

	rt := config.LoadRuntime()
	body, _ := json.Marshal(map[string]string{"code": code})
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Post(strings.TrimRight(rawURL, "/")+"/clients/join", "application/json", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Join failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "Join rejected (%d): %s\n", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		os.Exit(1)
	}
	var out struct {
		Name string `json:"name"`
		Key  string `json:"key"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil || out.Name == "" || out.Key == "" {
		fmt.Fprintf(os.Stderr, "Unexpected join response: %s\n", string(respBytes))
		os.Exit(1)
	}
	if err := auth.EnsureDirPrivate(rt.HomeDir); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to prepare %s: %v\n", rt.HomeDir, err)
		os.Exit(1)
	}
	if err := auth.WriteClientConfig(rt.HomeDir, auth.ClientConfig{
		Name: out.Name,
		URL:  rawURL,
		Key:  out.Key,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to write client.json: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Joined as %q -> %s\n", out.Name, filepath.Join(rt.HomeDir, auth.ClientConfigFile))

	exe, err := os.Executable()
	if err == nil {
		hookBin, reason, needCopy, resErr := install.ResolveHookBinary(install.ResolveBinaryOptions{
			BinPathFlag: jopts.BinPathFlag,
			ForceCopy:   jopts.ForceCopy,
			OfficeHome:  rt.HomeDir,
			ExePath:     exe,
		})
		if resErr != nil {
			fmt.Fprintf(os.Stderr, "[binary] error: %v\n", resErr)
			os.Exit(1)
		}
		if needCopy {
			dstBin, copied, copyErr := install.InstallBinary(exe, rt.HomeDir)
			if copyErr != nil {
				fmt.Fprintf(os.Stderr, "[binary] error: %v\n", copyErr)
				os.Exit(1)
			}
			hookBin = dstBin
			if copied {
				fmt.Printf("[binary] installed (%s)\n", dstBin)
			}
		} else {
			fmt.Printf("[binary] using %s (%s)\n", hookBin, reason)
		}
		if jopts.NoLaunchAgent {
			fmt.Printf("Skipped LaunchAgent (--no-launch-agent); binary=%s.\n", hookBin)
		} else if runtime.GOOS != "darwin" {
			fmt.Printf("Note: LaunchAgent auto-start is macOS-only; run %q companion manually or via systemd.\n", hookBin)
		} else if uh, err := os.UserHomeDir(); err == nil && uh != "" {
			fmt.Printf("Registering launchd companion agent (%s)...\n", install.CompanionPlistPath(uh))
			if plist, err := install.InstallCompanionLaunchAgent(uh, hookBin, rt.HomeDir, true); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: could not load companion LaunchAgent (%s): %v\n", plist, err)
			} else {
				fmt.Printf("Installed companion LaunchAgent (%s)\n", plist)
			}
		}
	}
}

func runClients(args []string) {
	rt := config.LoadRuntime()
	c := hook.NewClient(rt.HomeDir, rt.Port)
	var list []auth.ClientPublicInfo
	if c.Token != "" {
		if st, data, err := c.DoSigned(http.MethodGet, "/clients", nil, 3*time.Second); err == nil && st == http.StatusOK {
			var out struct {
				Clients []auth.ClientPublicInfo `json:"clients"`
			}
			if json.Unmarshal(data, &out) == nil {
				list = out.Clients
			}
		}
	}
	if list == nil {
		store, err := auth.NewClientStore(rt.HomeDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to load clients: %v\n", err)
			os.Exit(1)
		}
		list = store.List()
	}
	if len(list) == 0 {
		fmt.Println("No paired clients.")
		return
	}
	for _, cl := range list {
		fmt.Printf("%s\tcreated=%s\n", cl.Name, time.UnixMilli(cl.CreatedAt).Format(time.RFC3339))
	}
}

func runRevoke(args []string) {
	if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
		fmt.Fprintln(os.Stderr, "Usage: agent-office revoke <name>")
		os.Exit(2)
	}
	name := strings.TrimSpace(args[0])
	rt := config.LoadRuntime()
	c := hook.NewClient(rt.HomeDir, rt.Port)
	if c.Token != "" {
		body, _ := json.Marshal(map[string]string{"name": name})
		if st, data, err := c.DoSigned(http.MethodPost, "/clients/revoke", body, 3*time.Second); err == nil {
			if st == http.StatusOK {
				fmt.Printf("Revoked client %q\n", name)
				return
			}
			fmt.Fprintf(os.Stderr, "Revoke failed (%d): %s\n", st, strings.TrimSpace(string(data)))
			os.Exit(1)
		}
	}
	store, err := auth.NewClientStore(rt.HomeDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load clients: %v\n", err)
		os.Exit(1)
	}
	ok, err := store.Revoke(name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to revoke: %v\n", err)
		os.Exit(1)
	}
	if !ok {
		fmt.Fprintf(os.Stderr, "Unknown client: %s\n", name)
		os.Exit(1)
	}
	fmt.Printf("Revoked client %q\n", name)
}

func runCompanion(_ []string) {
	rt := config.LoadRuntime()
	cfg, exists, err := auth.LoadClientConfig(rt.HomeDir)
	if !exists || err != nil || cfg == nil {
		fmt.Fprintf(os.Stderr, "Missing or invalid client.json in %s: %v\n", rt.HomeDir, err)
		os.Exit(1)
	}
	claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	uh, _ := os.UserHomeDir()
	if claudeDir == "" && uh != "" {
		claudeDir = filepath.Join(uh, ".claude")
	}
	agyPresence := os.Getenv("AGENT_OFFICE_AGY_PRESENCE_DIR")
	if agyPresence == "" && uh != "" {
		agyPresence = filepath.Join(uh, ".gemini", "antigravity-cli", "presence")
	}
	agyLog := os.Getenv("AGENT_OFFICE_AGY_LOG_DIR")
	if agyLog == "" && uh != "" {
		agyLog = filepath.Join(uh, ".gemini", "antigravity-cli", "log")
	}

	runner := companion.NewRunner(companion.Config{
		Client:         *cfg,
		HomeDir:        rt.HomeDir,
		ClaudeDir:      claudeDir,
		TasksDir:       os.Getenv("AGENT_OFFICE_TASKS_DIR"),
		TeamsDir:       os.Getenv("AGENT_OFFICE_TEAMS_DIR"),
		AgyPresenceDir: agyPresence,
		AgyLogDir:      agyLog,
	})
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	_ = runner.Run(ctx)
}

func runLeave(_ []string) {
	rt := config.LoadRuntime()
	if uh, err := os.UserHomeDir(); err == nil && uh != "" {
		if removed, err := install.UninstallCompanionLaunchAgent(uh, true); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: LaunchAgent removal: %v\n", err)
		} else if removed {
			fmt.Println("Removed companion LaunchAgent.")
		}
	}
	cfgPath := filepath.Join(rt.HomeDir, auth.ClientConfigFile)
	if err := os.Remove(cfgPath); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "Failed to remove %s: %v\n", cfgPath, err)
		os.Exit(1)
	}
	fmt.Println("Left office.")
}
