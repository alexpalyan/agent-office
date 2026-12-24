package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alexpalyan/agent-office/internal/agy"
	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/hire"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/server"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/stateclient"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/zentty"
	"github.com/alexpalyan/agent-office/web"
)

// prepareWorklaneCatalog blocks on the initial probe and installs the lookup
// before restore starts creating sessions.
func prepareWorklaneCatalog(ctx context.Context, office *state.Office, catalog *zentty.WorklaneCatalog, restore func()) {
	catalog.Refresh(ctx)
	office.WorklaneFor = func(sessionID string) string {
		return catalog.SessionAssociations()[sessionID]
	}
	office.SetSessionWorklaneIDs(catalog.SessionAssociations())
	if restore != nil {
		restore()
	}
}

func paneRecordFromDB(p statedb.Pane) zentty.PaneRecord {
	return zentty.PaneRecord{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, Token: p.Token, Socket: p.Socket, WorklaneID: p.WorklaneID, CLI: p.CLI, UpdatedAt: time.UnixMilli(p.UpdatedAt).UTC()}
}

func paneFromRecord(p zentty.PaneRecord) statedb.Pane {
	return statedb.Pane{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, WorklaneID: p.WorklaneID, Socket: p.Socket, CLI: p.CLI, Token: p.Token, UpdatedAt: p.UpdatedAt.UnixMilli()}
}

func setDBPaneSource(db *statedb.DB) {
	zentty.SetPaneSource(&zentty.PaneSource{
		Get: func(session string) (zentty.PaneRecord, bool, error) {
			p, e := db.GetPane("", session)
			if e != nil {
				return zentty.PaneRecord{}, false, e
			}
			return paneRecordFromDB(*p), true, nil
		},
		List: func() ([]zentty.PaneRecord, error) {
			panes, e := db.ListPanes("")
			if e != nil {
				return nil, e
			}
			out := make([]zentty.PaneRecord, 0, len(panes))
			for _, p := range panes {
				out = append(out, paneRecordFromDB(p))
			}
			return out, nil
		},
		Put:    func(p zentty.PaneRecord) error { return db.PutPane(paneFromRecord(p)) },
		Delete: func(session string) error { return db.DeletePane("", session) },
	})
}

func setClientPaneSource(homeDir string) error {
	client, err := stateclient.New(homeDir, 0)
	if err != nil {
		return err
	}
	if _, err = client.ListPanes("", ""); err != nil {
		return err
	}
	zentty.SetPaneSource(&zentty.PaneSource{
		Get: func(session string) (zentty.PaneRecord, bool, error) {
			p, e := client.GetPane(session)
			if e != nil {
				var apiErr *stateclient.APIError
				if errors.As(e, &apiErr) && apiErr.Status == http.StatusNotFound {
					return zentty.PaneRecord{}, false, nil
				}
				return zentty.PaneRecord{}, false, e
			}
			return paneRecordFromDB(*p), true, nil
		},
		List: func() ([]zentty.PaneRecord, error) {
			panes, e := client.ListPanes("", "")
			if e != nil {
				return nil, e
			}
			out := make([]zentty.PaneRecord, 0, len(panes))
			for _, p := range panes {
				out = append(out, paneRecordFromDB(p))
			}
			return out, nil
		},
		Put:    func(p zentty.PaneRecord) error { return client.PutPane(paneFromRecord(p)) },
		Delete: func(session string) error { return client.DeletePane(session) },
	})
	return nil
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "start":
		runStart(os.Args[2:])
	case "stop":
		runStop(os.Args[2:])
	case "open":
		runOpen(os.Args[2:])
	case "doctor":
		runDoctor(os.Args[2:])
	case "install-hooks":
		runInstallHooks(os.Args[2:], false)
	case "uninstall-hooks":
		runInstallHooks(os.Args[2:], true)
	case "rotate-token":
		runRotateToken(os.Args[2:])
	case "pair":
		runPair(os.Args[2:])
	case "join":
		runJoin(os.Args[2:])
	case "clients":
		runClients(os.Args[2:])
	case "revoke":
		runRevoke(os.Args[2:])
	case "companion":
		runCompanion(os.Args[2:])
	case "leave":
		runLeave(os.Args[2:])
	case "hook":
		runHook(os.Args[2:])
	case "status-line":
		runStatusLine(os.Args[2:])
	case "prompt-claim":
		runPromptClaim(os.Args[2:])
	case "mod-ping":
		runModPing(os.Args[2:])
	case "hire-run":
		runHireRunner(os.Args[2:])
	case "hire":
		runHireCLI(os.Args[2:])
	case "wait":
		runWaitCLI(os.Args[2:])
	case "answer":
		runAnswerCLI(os.Args[2:])
	case "interrupt":
		runInterruptCLI(os.Args[2:])
	case "dismiss":
		runDismissCLI(os.Args[2:])
	case "hired":
		runHiredCLI(os.Args[2:])
	case "--version", "-v", "version":
		fmt.Println(config.Version)
	case "--help", "-h", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
}

func printUsage() {
	fmt.Println("Usage:")
	fmt.Println("  agent-office start [--no-open]")
	fmt.Println("  agent-office stop | open [--print] | doctor | rotate-token [--force]")
	fmt.Println("  agent-office pair --name <name> [--no-wait] | join <url> --code <code> [--no-launch-agent] [--bin-path <path>] [--copy]")
	fmt.Println("  agent-office clients | revoke <name> | companion | leave")
	fmt.Println("  agent-office install-hooks [--tool all|claude|codex|antigravity|gemini] [--bin-path <path>] [--copy] [--dry-run]")
	fmt.Println("  agent-office uninstall-hooks [--tool all|claude|codex|antigravity|gemini] [--dry-run]")
	fmt.Println("  agent-office hook <claude|codex|antigravity|gemini> [<Event>]")
	fmt.Println("  agent-office status-line [--subagents]")
	fmt.Println("  agent-office prompt-claim")
	fmt.Println("  agent-office hire-run --home <absolute-path> --port <1-65535> <launch-id>")
	fmt.Println("  agent-office hire [options] <task> | --list")
	fmt.Println("  agent-office wait <paneId> [--for states] [--timeout duration] [--tail lines]")
	fmt.Println("  agent-office answer <paneId> --prompt <id> <n> [text] | -- <text>")
	fmt.Println("  agent-office answer <paneId> --interrupt [--timeout duration] -- <text>")
	fmt.Println("  agent-office interrupt <paneId> [--timeout duration]")
	fmt.Println("  agent-office dismiss <paneId>")
	fmt.Println("  agent-office hired")
	fmt.Println("  agent-office mod-ping")
	fmt.Println("  agent-office --version")
}

func processAgyLogEntry(
	office *state.Office,
	entry agy.LogEntry,
	inspect func(context.Context, string) (*control.ScreenMenu, control.Result),
) {
	if office == nil {
		return
	}
	office.HandleAgyLogEntry(entry)
	switch entry.Kind {
	case "surfacing":
		sessionID := office.AgySessionForSurfacing(entry.Step)
		if sessionID == "" || inspect == nil {
			return
		}
		go inspectAgyMenuWithRetries(office, sessionID, inspect)
	case "resolved":
		if entry.ConversationID != "" {
			office.SetScreenMenu(agy.SessionPrefix+entry.ConversationID, nil)
		}
	}
}

const (
	agyMenuInspectAttempts = 5
	agyMenuInspectTimeout  = 750 * time.Millisecond
	agyMenuInspectPause    = 300 * time.Millisecond
)

func inspectAgyMenuWithRetries(
	office *state.Office,
	sessionID string,
	inspect func(context.Context, string) (*control.ScreenMenu, control.Result),
) {
	for attempt := 0; attempt < agyMenuInspectAttempts; attempt++ {
		if !agySurfacingPending(office, sessionID) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), agyMenuInspectTimeout)
		menu, result := inspect(ctx, sessionID)
		cancel()
		if result.OK && menu != nil {
			if !agySurfacingPending(office, sessionID) {
				return
			}
			options := make([]state.ScreenMenuOption, 0, len(menu.Options))
			for _, option := range menu.Options {
				options = append(options, state.ScreenMenuOption{
					Key: option.Key, Label: option.Label, Shortcut: option.Shortcut,
					Safe: option.Safe, Selected: option.Selected,
				})
			}
			office.SetScreenMenu(sessionID, &state.ScreenMenu{Kind: menu.Kind, Question: menu.Question, Options: options})
			return
		}
		if attempt+1 < agyMenuInspectAttempts {
			time.Sleep(agyMenuInspectPause)
		}
	}
}

func agySurfacingPending(office *state.Office, sessionID string) bool {
	for _, session := range office.SessionsList(false) {
		if session.ID == sessionID {
			return session.State == "active" && session.Main.NeedsYou != nil && session.Main.NeedsYou.Kind == "permission"
		}
	}
	return false
}

func runHook(args []string) {
	if len(args) < 1 {
		return
	}
	c := hook.NewClient(hook.DefaultHomeDir(), hook.PortFromEnv())
	tool := args[0]
	event := ""
	if len(args) > 1 {
		event = args[1]
	}
	if tool == "claude" {
		hook.RunClaude(c, os.Stdin, os.Stdout)
		return
	}
	hook.RunRelay(c, tool, event, os.Stdin, os.Stdout)
}

func runStatusLine(args []string) {
	subagents := false
	agent := ""
	for _, a := range args {
		if a == "--subagents" {
			subagents = true
		}
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--agent" {
			agent = args[i+1]
		}
	}
	c := hook.NewClient(hook.DefaultHomeDir(), hook.PortFromEnv())
	if agent == "antigravity" {
		if code := hook.RunAntigravityStatusLine(c, os.Stdin, os.Stdout); code != 0 {
			os.Exit(code)
		}
		return
	}
	if code := hook.RunStatusLine(c, subagents, os.Stdin, os.Stdout); code != 0 {
		os.Exit(code)
	}
}

func runPromptClaim(args []string) {
	if len(args) != 0 {
		return
	}
	c := hook.NewClient(hook.DefaultHomeDir(), hook.PortFromEnv())
	hook.RunPromptClaim(c, os.Stdin, os.Stdout)
}

func runModPing(args []string) {
	if len(args) != 0 {
		return
	}
	c := hook.NewClient(hook.DefaultHomeDir(), hook.PortFromEnv())
	if code := hook.RunModPing(c, os.Stdin); code != 0 {
		os.Exit(code)
	}
}

func runHireRunner(args []string) {
	if home, id, err := hire.ParseLocalRunnerArgs(args); err == nil {
		if err := hire.RunLocal(home, id); err != nil {
			fmt.Fprintf(os.Stderr, "hire-run failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	homeDir, port, launchID, err := hire.ParseRunnerArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Usage: agent-office hire-run --home <absolute-path> --port <1-65535> <launch-id>")
		os.Exit(2)
	}
	if err := hire.Run(homeDir, port, launchID); err != nil {
		fmt.Fprintf(os.Stderr, "hire-run failed: %v\n", err)
		os.Exit(1)
	}
}

func runRotateToken(args []string) {
	fsFlags := flag.NewFlagSet("rotate-token", flag.ExitOnError)
	force := fsFlags.Bool("force", false, "Delete auth-token even if the server is running")
	_ = fsFlags.Parse(args)

	rt := config.LoadRuntime()
	running, err := auth.RotateToken(rt.HomeDir, rt.Port, *force)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Deleted auth-token in %s: the next start will write a new office token.\n", rt.HomeDir)
	if running {
		fmt.Println("Warning: the server is still running with the old token; restart it now.")
	}
}

func runStart(args []string) {
	fsFlags := flag.NewFlagSet("start", flag.ExitOnError)
	noOpen := fsFlags.Bool("no-open", false, "Do not open browser automatically")
	_ = fsFlags.Parse(args)

	rt := config.LoadRuntime()

	tokens, err := auth.LoadOrInit(rt.HomeDir)
	if err != nil {
		log.Fatalf("Failed to initialize auth tokens: %v", err)
	}

	chatDB, err := chat.OpenDB(rt.HomeDir)
	if err != nil {
		log.Fatalf("Failed to open chat.db: %v", err)
	}
	defer chatDB.Close()

	stateDB, err := statedb.Open(rt.HomeDir)
	if err != nil {
		log.Fatalf("Failed to open state.db: %v", err)
	}
	defer stateDB.Close()
	setDBPaneSource(stateDB)

	recap, err := state.NewRecap(chatDB.Raw())
	if err != nil {
		log.Fatalf("Failed to initialize recap: %v", err)
	}

	i18nStore := i18n.NewStore(web.Locales, "locales")
	hub := server.NewHub()

	staleMin := state.DefaultStaleMinutes
	if raw := os.Getenv("AGENT_OFFICE_STALE_MINUTES"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			staleMin = v
		}
	}

	office := state.NewOffice(staleMin, i18nStore, recap, hub.Broadcast)

	pq := chat.NewPromptQueue(filepath.Join(rt.HomeDir, chat.MarkerDirName))
	pq.ClearMarkers()
	chat.ClearInterruptMarkers(rt.HomeDir)
	defer pq.ClearMarkers()

	claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if claudeDir == "" {
		if uh, err := os.UserHomeDir(); err == nil {
			claudeDir = filepath.Join(uh, ".claude")
		}
	}
	var transcriptRoots []string
	if claudeDir != "" {
		transcriptRoots = append(transcriptRoots, filepath.Join(claudeDir, "projects"))
	}
	if uh, err := os.UserHomeDir(); err == nil {
		transcriptRoots = append(transcriptRoots,
			filepath.Join(uh, ".codex", "sessions"),
			filepath.Join(uh, ".gemini", "antigravity-cli", "brain"),
		)
	}
	office.ConfigureStorage(rt.HomeDir, transcriptRoots, chatDB, pq)

	var uiFS fs.FS
	if sub, err := fs.Sub(web.Dist, "dist"); err == nil {
		if _, err := fs.Stat(sub, "index.html"); err == nil {
			uiFS = sub
		}
	}

	binPath, err := os.Executable()
	if err != nil {
		log.Fatalf("Failed to locate Agent Office executable: %v", err)
	}
	if err := hire.Cleanup(rt.HomeDir, time.Now()); err != nil {
		log.Printf("[hire] could not clean old temporary files")
	}
	worklaneCatalog := zentty.NewWorklaneCatalog(rt.HomeDir, nil)
	hireService := hire.NewService(rt.HomeDir, binPath, rt.Port, hire.Dependencies{
		Target: func(ctx context.Context, worklaneID string) (hire.Focus, error) {
			if !worklaneCatalog.Has(worklaneID) {
				return hire.Focus{}, &hire.FocusError{Code: "worklane-closed"}
			}
			return hire.FindWorklane(ctx, rt.HomeDir, worklaneID, nil)
		},
	})

	office.Health = state.NewHealth(
		config.Version,
		uiFS != nil,
		func() (int, int, int) {
			a, sess := office.Counts()
			return a, hub.Count(), sess
		},
		hub.Broadcast,
	)
	defer office.Health.Stop()

	var startRegistry func()
	if claudeDir != "" {
		regDir := filepath.Join(claudeDir, "sessions")
		office.Registry = state.NewRegistryWatcher(regDir, office.ApplyRegistry)
		startRegistry = func() { office.Registry.Start(2 * time.Second) }
	}
	prepareWorklaneCatalog(context.Background(), office, worklaneCatalog, startRegistry)
	if startRegistry != nil {
		defer office.Registry.Stop()
	}
	if claudeDir != "" {

		tasksDir := os.Getenv("AGENT_OFFICE_TASKS_DIR")
		if tasksDir == "" {
			tasksDir = filepath.Join(claudeDir, "tasks")
		}
		teamsDir := os.Getenv("AGENT_OFFICE_TEAMS_DIR")
		if teamsDir == "" {
			teamsDir = filepath.Join(claudeDir, "teams")
		}
		office.Tasks = state.NewTasksWatcher(tasksDir, teamsDir, func(sessionID string, board *state.TaskBoard) {
			hub.Broadcast(map[string]any{
				"type":      "task_board",
				"sessionId": sessionID,
				"board":     board,
				"timestamp": time.Now().UnixMilli(),
			})
		})
		office.Tasks.Start(2*time.Second, office.ActiveSessionProjects)
		defer office.Tasks.Stop()
	}

	agyPresenceDir := os.Getenv("AGENT_OFFICE_AGY_PRESENCE_DIR")
	agyLogDir := os.Getenv("AGENT_OFFICE_AGY_LOG_DIR")
	if uh, err := os.UserHomeDir(); err == nil {
		if agyPresenceDir == "" {
			agyPresenceDir = filepath.Join(uh, ".gemini", "antigravity-cli", "presence")
		}
		if agyLogDir == "" {
			agyLogDir = filepath.Join(uh, ".gemini", "antigravity-cli", "log")
		}
	}
	var presenceSource agy.PresenceSource
	if agyPresenceDir != "" {
		presenceSource = agy.LocalPresenceSource{Dir: agyPresenceDir}
	}
	if agyLogDir != "" {
		var logWatcher agy.LogSource = agy.NewLogWatcher(agyLogDir, office.HasActiveAgy, func(entry agy.LogEntry) {
			processAgyLogEntry(office, entry, control.InspectAgyMenu)
		})
		logWatcher.Start(agy.DefaultLogPoll)
		defer logWatcher.Stop()
	}

	addr := fmt.Sprintf("%s:%d", rt.Host, rt.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("Failed to listen on %s: %v", addr, err)
	}

	clientStore, err := auth.NewClientStore(rt.HomeDir)
	if err != nil {
		log.Fatalf("Failed to load clients.json: %v", err)
	}

	srv := server.New(rt, uiFS, server.Options{
		Tokens:    tokens,
		Clients:   clientStore,
		Office:    office,
		Hub:       hub,
		Hire:      hireService,
		Worklanes: worklaneCatalog,
		StateDB:   stateDB,
	})
	office.SetSessionWorklaneIDs(worklaneCatalog.SessionAssociations())
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		srv.SetBoundPort(tcpAddr.Port)
	}

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	baseURL := fmt.Sprintf("http://%s/", ln.Addr().String())
	log.Printf("Agent Office (%s) listening on %s (#token=…)", config.Version, baseURL)

	pidFile := filepath.Join(rt.HomeDir, "server.pid")
	_ = auth.WriteSecretFile(pidFile, strconv.Itoa(os.Getpid())+"\n")
	defer os.Remove(pidFile)

	if !*noOpen {
		openOfficeInBrowser(rt.HomeDir, baseURL, tokens.OfficeToken, openBrowser)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go worklaneCatalog.Run(ctx)

	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			live := zentty.LivePanes(ctx, filepath.Join(rt.HomeDir, zentty.DirName))
			office.SetLocalControllableSessions(live)
			pending := make(map[string]bool)
			for _, permission := range office.Perms.Pending() {
				pending[permission.SessionID] = true
			}
			for _, session := range office.SessionsList(false) {
				if (session.Client != "codex" && session.Client != "antigravity") || !session.Controllable || session.Origin != "" {
					continue
				}
				if pending[session.ID] {
					office.SetScreenMenu(session.ID, nil)
					continue
				}
				if _, ok := live[session.ID]; !ok {
					office.SetScreenMenu(session.ID, nil)
					continue
				}
				var menu *control.ScreenMenu
				var result control.Result
				if session.Client == "antigravity" {
					menu, result = control.InspectAgyMenu(ctx, session.ID)
				} else {
					needsYouKind := ""
					if session.Main.NeedsYou != nil {
						needsYouKind = session.Main.NeedsYou.Kind
					}
					menu, result = control.InspectCodexMenu(ctx, session.ID, control.Request{SessionState: session.Main.State, NeedsYouKind: needsYouKind, LastTurnEndAt: session.Main.LastTurnEndAt})
				}
				if result.OK && menu != nil {
					options := make([]state.ScreenMenuOption, 0, len(menu.Options))
					for _, option := range menu.Options {
						options = append(options, state.ScreenMenuOption{Key: option.Key, Label: option.Label, Shortcut: option.Shortcut, Safe: option.Safe, Selected: option.Selected})
					}
					office.SetScreenMenu(session.ID, &state.ScreenMenu{Kind: menu.Kind, Question: menu.Question, Options: options})
				} else {
					office.SetScreenMenu(session.ID, nil)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	// Stale sweep & agy presence ticker.
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				office.SweepStale()
				office.SweepDeadPIDs(srv.CompanionOnline, nil)
				if presenceSource != nil {
					if ids := office.ActiveAgyIDs(time.Now()); len(ids) > 0 {
						if live, ok := presenceSource.LiveIDs(ctx, ids, agy.DefaultProbeTimeout); ok {
							office.EndExitedAgySessions(live)
						}
					}
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				office.ExpireModControl(time.Now())
			case <-ctx.Done():
				return
			}
		}
	}()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("Server error: %v", err)
	}
}

func openOfficeInBrowser(homeDir, baseURL, token string, openFn func(string)) {
	if openFn == nil {
		return
	}
	link := strings.TrimRight(baseURL, "/") + "/#token=" + token
	redirectFile := filepath.Join(homeDir, "open.html")
	if err := writeRedirectPage(redirectFile, link); err != nil {
		log.Printf("[open] could not write %s (%v); opening read-only page", redirectFile, err)
		openFn(strings.TrimRight(baseURL, "/") + "/")
		return
	}
	openFn("file://" + filepath.ToSlash(redirectFile))
}

func redirectPage(link string) string {
	href := html.EscapeString(link)
	targetBytes, _ := json.Marshal(link)
	target := strings.ReplaceAll(string(targetBytes), "<", `\u003c`)
	return strings.Join([]string{
		"<!doctype html>",
		`<html><head><meta charset="utf-8">`,
		`<meta name="referrer" content="no-referrer">`,
		fmt.Sprintf(`<meta http-equiv="refresh" content="0;url=%s">`, href),
		`<title>Agent Office</title></head>`,
		fmt.Sprintf(`<body><script>location.replace(%s)</script>`, target),
		fmt.Sprintf(`<p><a href="%s">Open Agent Office</a></p></body></html>`, href),
		"",
	}, "\n")
}

func writeRedirectPage(file, link string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(redirectPage(link))
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(file, 0o600)
	}
	return nil
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	default:
		return
	}
	_ = cmd.Start()
}
