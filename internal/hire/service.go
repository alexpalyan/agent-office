package hire

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alexpalyan/agent-office/internal/agentbin"
	"github.com/alexpalyan/agent-office/internal/stateclient"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

const (
	MaxTaskRunes = 4000
	launchTTL    = 2 * time.Minute
	readyTimeout = 20 * time.Second
)

var launchIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type Model struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Efforts       []string          `json:"efforts,omitempty"`
	DefaultEffort string            `json:"defaultEffort,omitempty"`
	VariantIDs    map[string]string `json:"-"`
}

type Agent struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Models []Model `json:"models"`
}

type Options struct {
	Available        bool    `json:"available"`
	ModelsRefreshing bool    `json:"modelsRefreshing,omitempty"`
	Reason           string  `json:"reason,omitempty"`
	Room             string  `json:"room,omitempty"`
	CWD              string  `json:"cwd,omitempty"`
	WorklaneID       string  `json:"worklaneId,omitempty"`
	Agents           []Agent `json:"agents"`
	Roles            []Role  `json:"roles"`
}

type Request struct {
	Agent           string `json:"agent"`
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	Role            string `json:"role"`
	Task            string `json:"task"`
	WorklaneID      string `json:"worklaneId"`
	CWD             string `json:"cwd,omitempty"`
	Title           string `json:"title,omitempty"`
	RequesterPaneID string `json:"requesterPaneId,omitempty"`
	ResumeLatest    bool   `json:"resumeLatest,omitempty"`
	ResumeSessionID string `json:"resumeSessionId,omitempty"`
}

type Started struct {
	LaunchID   string `json:"launchId"`
	PaneID     string `json:"paneId"`
	WorklaneID string `json:"worklaneId"`
}

type Focus struct {
	CLI           string
	Socket        string
	WorklaneID    string
	PaneID        string
	PaneToken     string
	CWD           string
	Room          string
	WorklaneTitle string
	WorklaneOrder int
}

type Dependencies struct {
	LookPath          func(string) (string, error)
	Focus             func(context.Context) (Focus, error)
	Target            func(context.Context, string) (Focus, error)
	Split             func(context.Context, string, []string, []string) error
	Now               func() time.Time
	CodexModels       func() ([]Model, error)
	AgyModels         func(context.Context) ([]Model, error)
	AgentBinOverrides map[string]string
}

type Service struct {
	homeDir          string
	binary           string
	port             int
	deps             Dependencies
	launchMu         sync.Mutex
	rolesWarn        sync.Once
	modelsMu         sync.RWMutex
	models           map[string][]Model
	agyRefreshAt     time.Time
	agyRefreshing    bool
	agyRefreshDone   chan struct{}
	agyRefreshErr    error
	agyModelsLoaded  bool
	agyRefreshFailed bool
	agyFailureLogged bool
	codexWarn        sync.Once
}

type launchFile struct {
	Agent           string    `json:"agent"`
	BinaryPath      string    `json:"binaryPath,omitempty"`
	Model           string    `json:"model"`
	Effort          string    `json:"effort,omitempty"`
	Role            string    `json:"role"`
	AgentArgs       []string  `json:"agentArgs,omitempty"`
	Task            string    `json:"task"`
	CWD             string    `json:"cwd,omitempty"`
	Title           string    `json:"title,omitempty"`
	ResumeSessionID string    `json:"resumeSessionId,omitempty"`
	ResumeLatest    bool      `json:"resumeLatest,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
}

func launchToState(id string, value launchFile, worklaneID string) statedb.Launch {
	args, _ := json.Marshal(value.AgentArgs)
	return statedb.Launch{LaunchID: id, Agent: value.Agent, Model: value.Model, Effort: value.Effort, RolePrompt: value.Role, AgentArgsJSON: string(args), Task: value.Task, BinPath: value.BinaryPath, WorklaneID: worklaneID, CreatedAt: value.CreatedAt.UTC().UnixMilli(), State: "pending", CWD: value.CWD, Title: value.Title, ResumeSessionID: value.ResumeSessionID, ResumeLatest: value.ResumeLatest}
}

func launchFromState(value *statedb.Launch) (launchFile, error) {
	var args []string
	if err := json.Unmarshal([]byte(value.AgentArgsJSON), &args); err != nil {
		return launchFile{}, errors.New("invalid launch arguments")
	}
	return launchFile{Agent: value.Agent, BinaryPath: value.BinPath, Model: value.Model, Effort: value.Effort, Role: value.RolePrompt, AgentArgs: args, Task: value.Task, CWD: value.CWD, Title: value.Title, ResumeSessionID: value.ResumeSessionID, ResumeLatest: value.ResumeLatest, CreatedAt: time.UnixMilli(value.CreatedAt).UTC()}, nil
}

func (s *Service) validateRequest(req Request) (agentSpec, Model, Role, Request, error) {
	return s.validateRequestWithEnv(req, os.Environ())
}

func (s *Service) validateRequestWithEnv(req Request, env []string) (agentSpec, Model, Role, Request, error) {
	if len([]rune(req.Task)) > MaxTaskRunes || strings.IndexByte(req.Task, 0) >= 0 {
		return agentSpec{}, Model{}, Role{}, req, errors.New("bad-request")
	}
	spec, ok := findSpec(req.Agent)
	if !ok {
		return agentSpec{}, Model{}, Role{}, req, errors.New("unknown-agent")
	}
	binOverride := s.deps.AgentBinOverrides[req.Agent]
	program, err := agentbin.Resolve(req.Agent, binOverride, env, s.deps.LookPath)
	if err != nil {
		if errors.Is(err, agentbin.ErrInvalid) {
			return agentSpec{}, Model{}, Role{}, req, err
		}
		return agentSpec{}, Model{}, Role{}, req, errors.New("agent-unavailable")
	}
	spec.binary = program
	configured := binOverride != ""
	if !configured {
		_, configured, _, err = agentbin.Configured(req.Agent, env)
		if err != nil {
			return agentSpec{}, Model{}, Role{}, req, err
		}
	}
	if configured {
		spec.launchBinary = program
	}
	if req.Agent == "codex" {
		s.refreshCodexModels()
	}
	models := s.modelsFor(req.Agent)
	if !containsModel(models, req.Model) {
		return agentSpec{}, Model{}, Role{}, req, errors.New("unknown-model")
	}
	model, _ := findModel(models, req.Model)
	defaultRequested := req.Effort == "default"
	if defaultRequested {
		switch {
		case containsEffort(model.Efforts, model.DefaultEffort):
			req.Effort = model.DefaultEffort
		case containsEffort(model.Efforts, "default"):
			req.Effort = ""
		case len(model.Efforts) > 0:
			req.Effort = model.Efforts[0]
		default:
			req.Effort = ""
		}
	}
	if req.Effort != "" && (!effortPattern.MatchString(req.Effort) || !containsEffort(model.Efforts, req.Effort)) {
		return agentSpec{}, Model{}, Role{}, req, errors.New("unknown-effort")
	}
	if req.Effort == "" && len(model.Efforts) > 0 && !defaultRequested {
		return agentSpec{}, Model{}, Role{}, req, errors.New("unknown-effort")
	}
	if req.Agent == "agy" && req.Effort != "" && model.VariantIDs[req.Effort] == "" {
		return agentSpec{}, Model{}, Role{}, req, errors.New("unknown-effort")
	}
	for _, role := range s.loadRoles() {
		if role.ID == req.Role {
			if err := validateRoleArgs(req.Agent, role.Args[req.Agent]); err != nil {
				return agentSpec{}, Model{}, Role{}, req, errInvalidRoleArgs
			}
			if req.Agent == "agy" && req.Effort != "" {
				model.ID = model.VariantIDs[req.Effort]
			}
			return spec, model, role, req, nil
		}
	}
	return agentSpec{}, Model{}, Role{}, req, errors.New("unknown-role")
}

// StartLocal validates and launches directly in the caller's Zentty. It never
// contacts the office server; approval requests are a later workflow.
func (s *Service) StartLocal(ctx context.Context, req Request, cwd, title string, env []string) (Started, error) {
	spec, model, selected, req, err := s.validateRequestWithEnv(req, env)
	if err != nil {
		return Started{}, err
	}
	if err := checkCodexResumeLock(s.homeDir, req, env, "hire"); err != nil {
		return Started{}, err
	}
	if envValue(env, "AGENT_OFFICE_HIRED") == "1" {
		return Started{}, errors.New("hired-cannot-hire")
	}
	paneID, paneToken, worklaneID, socket := envValue(env, "ZENTTY_PANE_ID"), envValue(env, "ZENTTY_PANE_TOKEN"), envValue(env, "ZENTTY_WORKLANE_ID"), envValue(env, "ZENTTY_INSTANCE_SOCKET")
	if err := ValidateLocalIdentity(paneID, paneToken, worklaneID, socket); err != nil {
		return Started{}, err
	}
	if s.binary == "" {
		return Started{}, errors.New("launch-failed")
	}
	normalizedTitle, err := ValidateTitle(title)
	if err != nil {
		return Started{}, errors.New("invalid-title")
	}
	title = normalizedTitle
	cli := envValue(env, "ZENTTY_CLI_BIN")
	if cli == "" {
		cli, err = s.deps.LookPath("zentty")
		if err != nil {
			return Started{}, errors.New("office-unavailable")
		}
	}
	_ = cleanupHiredRecords(s.homeDir, cli, socket, "cli", "hire")
	launch := launchFile{Agent: req.Agent, BinaryPath: spec.launchBinary, Model: model.ID, Effort: req.Effort, Role: selected.Prompt, AgentArgs: append([]string(nil), selected.Args[req.Agent]...), Task: req.Task, CWD: cwd, Title: title, ResumeSessionID: req.ResumeSessionID, ResumeLatest: req.ResumeLatest, CreatedAt: s.deps.Now().UTC()}
	client, err := stateclient.NewWithPort(s.homeDir, s.port, 0)
	if err != nil {
		return Started{}, err
	}
	return s.startLocalLaunch(ctx, client, launch, paneID, paneToken, worklaneID, socket, cli)
}

func (s *Service) startLocalLaunch(ctx context.Context, client *stateclient.Client, launch launchFile, paneID, paneToken, worklaneID, socket, cli string) (Started, error) {
	if s.binary == "" || client == nil {
		return Started{}, errors.New("launch-failed")
	}
	id, err := newLaunchID()
	if err != nil {
		return Started{}, errors.New("launch-failed")
	}
	launch.CreatedAt = s.deps.Now().UTC()
	stateLaunch := launchToState(id, launch, worklaneID)
	stateLaunch.RequestedBy = paneID
	if err = client.CreateLaunch(stateLaunch); err != nil {
		return Started{}, err
	}
	args := []string{"split", "right", "--pane-id", paneID, "--worklane-id", worklaneID, "--pane-token", paneToken, "--", s.binary, "hire-run", "--home", s.homeDir, "--local", id}
	if err := s.deps.Split(ctx, cli, zentty.CommandEnv(socket), args); err != nil {
		_ = client.DeleteLaunch(id)
		return Started{}, errors.New("split-failed")
	}
	return waitForLaunchReady(ctx, client, id, worklaneID, readyTimeout)
}

// RehireLocal creates a fresh pane using the last retained launch tuple and
// conversation for a previously hired pane.
func (s *Service) RehireLocal(ctx context.Context, sourcePaneID string, env []string) (Started, error) {
	if envValue(env, "AGENT_OFFICE_HIRED") == "1" {
		return Started{}, errors.New("hired-cannot-hire")
	}
	paneID, paneToken, worklaneID, socket := envValue(env, "ZENTTY_PANE_ID"), envValue(env, "ZENTTY_PANE_TOKEN"), envValue(env, "ZENTTY_WORKLANE_ID"), envValue(env, "ZENTTY_INSTANCE_SOCKET")
	if err := ValidateLocalIdentity(paneID, paneToken, worklaneID, socket); err != nil {
		return Started{}, err
	}
	cli := envValue(env, "ZENTTY_CLI_BIN")
	if cli == "" {
		var err error
		cli, err = s.deps.LookPath("zentty")
		if err != nil {
			return Started{}, errors.New("office-unavailable")
		}
	}
	client, err := stateclient.NewWithPort(s.homeDir, s.port, 0)
	if err != nil {
		return Started{}, err
	}
	state, err := client.GetHiredForRehire(sourcePaneID)
	if err != nil {
		if api, ok := err.(*stateclient.APIError); ok && api.Status == 404 {
			return Started{}, errors.New("unknown-pane")
		}
		return Started{}, err
	}
	bootTime, bootErr := systemBootTime()
	closeOldRecord := false
	if state.Hired.EndedAt == nil {
		if bootErr != nil || state.Hired.BootTime <= 0 {
			return Started{}, errors.New("already-running")
		}
		if state.Hired.BootTime == bootTime.Unix() && !processConfirmedDead(state.Hired.AgentPID) {
			return Started{}, errors.New("already-running")
		}
		closeOldRecord = true
	}
	if state.Hired.SessionID == "" {
		return Started{}, errors.New("unknown-session")
	}
	agent, sessionID, err := ParseResumeSession(state.Launch.Agent, false, state.Hired.SessionID)
	if err != nil || agent != state.Launch.Agent {
		return Started{}, errors.New("unknown-session")
	}
	launch, err := launchFromState(&state.Launch)
	if err != nil {
		return Started{}, err
	}
	launch.Task = ""
	launch.ResumeLatest = false
	launch.ResumeSessionID = sessionID
	if err := checkCodexResumeLock(s.homeDir, Request{Agent: launch.Agent, ResumeSessionID: launch.ResumeSessionID}, env, "rehire"); err != nil {
		return Started{}, err
	}
	if launch.CWD == "" {
		launch.CWD, err = ResolveResumeSession(launch.Agent, sessionID)
		if err != nil {
			return Started{}, errors.New("unknown-session")
		}
	}
	launch.CWD, err = ValidateWorkingDirectory(launch.CWD, "")
	if err != nil {
		return Started{}, errors.New("unknown-session")
	}
	if launch.Title, err = ValidateTitle(launch.Title); err != nil {
		return Started{}, errors.New("invalid-title")
	}
	if closeOldRecord {
		if err := closeHiredRecord(s.homeDir, sourcePaneID, "cli", "rehire", "rehire", client); err != nil {
			return Started{}, err
		}
	}
	return s.startLocalLaunch(ctx, client, launch, paneID, paneToken, worklaneID, socket, cli)
}

func waitForLaunchReady(ctx context.Context, client *stateclient.Client, id, worklaneID string, timeout time.Duration) (Started, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := client.GetLaunchStatus(id)
		if err != nil {
			return Started{}, err
		}
		if status.State == "ready" {
			return Started{LaunchID: id, PaneID: status.ReadyPaneID, WorklaneID: worklaneID}, nil
		}
		if status.State == "failed" || status.State == "expired" {
			return Started{}, fmt.Errorf("launch-%s", status.State)
		}
		select {
		case <-ctx.Done():
			_ = client.FailLaunch(id)
			return Started{}, errors.New("launch-timeout")
		case <-deadline.C:
			_ = client.FailLaunch(id)
			return Started{}, errors.New("launch-timeout")
		case <-ticker.C:
		}
	}
}

func envValue(env []string, key string) string {
	for _, item := range env {
		k, v, ok := strings.Cut(item, "=")
		if ok && k == key {
			return v
		}
	}
	return ""
}

// ListOptions exposes agent/model/role catalogs without inspecting Zentty.
func (s *Service) ListOptions(ctx context.Context) Options {
	s.refreshCodexModels()
	s.scheduleAgyRefresh(false)
	agents, refreshing := s.availableAgentsSnapshot()
	return Options{Available: true, Agents: agents, Roles: s.loadRoles(), ModelsRefreshing: refreshing}
}

// ListOptionsForAgent refreshes only the model source relevant to a local hire.
// Listing every model remains available through ListOptions/--list.
func (s *Service) ListOptionsForAgent(ctx context.Context, agent string) Options {
	if agent == "codex" {
		s.refreshCodexModels()
	}
	if agent == "agy" {
		s.scheduleAgyRefresh(false)
	}
	agents, refreshing := s.availableAgentsSnapshot()
	return Options{Available: true, Agents: agents, Roles: s.loadRoles(), ModelsRefreshing: refreshing}
}

type agentSpec struct {
	id, name, binary string
	launchBinary     string
	models           []Model
}

var claudeEfforts = []string{"low", "medium", "high", "xhigh", "max"}

var agentSpecs = []agentSpec{
	{id: "claude", name: "Claude Code", binary: "claude", models: []Model{{ID: "default", Name: "Default", Efforts: append([]string{"default"}, claudeEfforts...)}, {ID: "opus", Name: "Opus", Efforts: append([]string{"default"}, claudeEfforts...)}, {ID: "sonnet", Name: "Sonnet", Efforts: append([]string{"default"}, claudeEfforts...)}, {ID: "haiku", Name: "Haiku", Efforts: append([]string{"default"}, claudeEfforts...)}}},
	{id: "codex", name: "Codex", binary: "codex", models: []Model{{ID: "default", Name: "Default"}, {ID: "gpt-6.3-astra", Name: "GPT-6.3-Astra"}, {ID: "gpt-6.2-astra", Name: "GPT-6.2-Astra"}, {ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol"}}},
	{id: "gemini", name: "Gemini CLI", binary: "gemini", models: []Model{{ID: "default", Name: "Default"}, {ID: "gemini-3-pro-preview", Name: "Gemini Pro"}, {ID: "gemini-3-flash-preview", Name: "Gemini Flash"}}},
	{id: "agy", name: "Antigravity", binary: "agy", models: []Model{{ID: "default", Name: "Default"}}},
}

func NewService(homeDir, binary string, port int, deps Dependencies) *Service {
	if deps.LookPath == nil {
		deps.LookPath = exec.LookPath
	}
	if deps.Focus == nil {
		deps.Focus = func(ctx context.Context) (Focus, error) { return FindFocusedWorklane(ctx, homeDir, deps.LookPath) }
	}
	if deps.Split == nil {
		deps.Split = runSplit
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.CodexModels == nil {
		deps.CodexModels = readCodexModels
	}
	if deps.AgyModels == nil {
		deps.AgyModels = func(ctx context.Context) ([]Model, error) {
			path, err := agentbin.Resolve("agy", deps.AgentBinOverrides["agy"], os.Environ(), deps.LookPath)
			if err != nil {
				return nil, err
			}
			return readAgyModels(ctx, path)
		}
	}
	models := make(map[string][]Model, len(agentSpecs))
	for _, spec := range agentSpecs {
		models[spec.id] = cloneModels(spec.models)
	}
	s := &Service{homeDir: homeDir, binary: binary, port: port, deps: deps, models: models}
	s.scheduleAgyRefresh(true)
	return s
}

func (s *Service) Options(ctx context.Context) Options {
	return s.OptionsFor(ctx, "")
}

// OptionsFor resolves hiring metadata for the selected Worklane, or the focused
// Worklane when called by the legacy settings surface.
func (s *Service) OptionsFor(ctx context.Context, worklaneID string) Options {
	s.refreshCodexModels()
	s.scheduleAgyRefresh(false)
	roles := s.loadRoles()
	agents, refreshing := s.availableAgentsSnapshot()
	out := Options{Agents: agents, Roles: roles, ModelsRefreshing: refreshing}
	if len(out.Agents) == 0 {
		out.Reason = "agent-unavailable"
		return out
	}
	var focus Focus
	var err error
	if worklaneID != "" && s.deps.Target != nil {
		focus, err = s.deps.Target(ctx, worklaneID)
	} else if worklaneID != "" {
		err = errors.New("worklane-closed")
	} else {
		focus, err = s.deps.Focus(ctx)
	}
	if err != nil {
		out.Reason = focusReason(err)
		return out
	}
	out.Available = true
	out.WorklaneID = focus.WorklaneID
	out.Room = focus.Room
	out.CWD = focus.CWD
	return out
}

func (s *Service) availableAgentsSnapshot() ([]Agent, bool) {
	s.modelsMu.RLock()
	// Keep the refresh flag and its matching model snapshot coherent; if the
	// refresh finishes during LookPath below, this true flag triggers a retry.
	refreshing := s.agyRefreshing
	modelsByAgent := make(map[string][]Model, len(s.models))
	for id, models := range s.models {
		modelsByAgent[id] = cloneModels(models)
	}
	s.modelsMu.RUnlock()
	var out []Agent
	for _, spec := range agentSpecs {
		if _, err := agentbin.Resolve(spec.id, s.deps.AgentBinOverrides[spec.id], os.Environ(), s.deps.LookPath); err == nil {
			models := modelsByAgent[spec.id]
			if len(models) == 0 {
				models = fallbackModels(spec.id)
			}
			out = append(out, Agent{ID: spec.id, Name: spec.name, Models: models})
		}
	}
	return out, refreshing
}

func (s *Service) Start(ctx context.Context, req Request) (Started, error) {
	s.launchMu.Lock()
	defer s.launchMu.Unlock()
	if !validServerRuntime(s.homeDir, s.port) {
		return Started{}, errors.New("launch-failed")
	}
	spec, model, selected, req, err := s.validateRequest(req)
	if err != nil {
		return Started{}, err
	}
	if err := checkCodexResumeLock(s.homeDir, req, os.Environ(), "server-hire"); err != nil {
		return Started{}, err
	}
	var focus Focus
	if req.WorklaneID == "" || !worklaneRE.MatchString(req.WorklaneID) {
		err = errors.New("worklane-closed")
	} else if s.deps.Target != nil {
		focus, err = s.deps.Target(ctx, req.WorklaneID)
	} else if s.deps.Focus != nil {
		focus, err = s.deps.Focus(ctx)
		if err == nil && focus.WorklaneID != req.WorklaneID {
			err = errors.New("worklane-closed")
		}
	} else {
		err = errors.New("worklane-closed")
	}
	if err != nil {
		return Started{}, errors.New(targetReason(err))
	}
	_ = cleanupHiredRecords(s.homeDir, focus.CLI, focus.Socket, "server", "hire")
	id, err := newLaunchID()
	if err != nil {
		return Started{}, errors.New("launch-failed")
	}
	if s.binary == "" {
		return Started{}, errors.New("launch-failed")
	}
	data := launchFile{Agent: req.Agent, BinaryPath: spec.launchBinary, Model: model.ID, Effort: req.Effort, Role: selected.Prompt, AgentArgs: append([]string(nil), selected.Args[req.Agent]...), Task: req.Task, CWD: req.CWD, Title: req.Title, ResumeSessionID: req.ResumeSessionID, ResumeLatest: req.ResumeLatest, CreatedAt: s.deps.Now().UTC()}
	if data.CWD == "" {
		data.CWD = focus.CWD
	}
	if data.Title == "" {
		data.Title = focus.WorklaneTitle
	}
	stateLaunch := launchToState(id, data, focus.WorklaneID)
	stateLaunch.RequestedBy = req.RequesterPaneID
	if stateLaunch.RequestedBy == "" {
		stateLaunch.RequestedBy = focus.PaneID
	}
	client, err := stateclient.NewWithPort(s.homeDir, s.port, 0)
	if err != nil {
		return Started{}, err
	}
	if err = client.CreateLaunch(stateLaunch); err != nil {
		return Started{}, err
	}
	args := []string{"split", "right", "--worklane-id", focus.WorklaneID, "--pane-token", focus.PaneToken, "--", s.binary, "hire-run", "--home", s.homeDir, "--port", strconv.Itoa(s.port), id}
	if err := s.deps.Split(ctx, focus.CLI, zentty.CommandEnv(focus.Socket), args); err != nil {
		_ = client.DeleteLaunch(id)
		return Started{}, errors.New("split-failed")
	}
	return waitForLaunchReady(ctx, client, id, focus.WorklaneID, readyTimeout)
}

func validServerRuntime(homeDir string, port int) bool {
	return filepath.IsAbs(homeDir) && !strings.ContainsAny(homeDir, "\r\n\x00") && port >= 1 && port <= 65535
}

// HiredSessions returns active pane-backed sessions created by this office.
func (s *Service) HiredSessions() map[string]bool {
	out := make(map[string]bool)
	records, err := zentty.ReadPaneRecords(filepath.Join(s.homeDir, zentty.DirName))
	if err != nil {
		return out
	}
	client, err := stateclient.NewWithPort(s.homeDir, s.port, 0)
	if err != nil {
		return out
	}
	hired, err := client.ListHired("")
	if err != nil {
		return out
	}
	byPane := make(map[string]bool, len(hired))
	for _, h := range hired {
		byPane[h.PaneID] = true
	}
	for _, record := range records {
		if byPane[record.PaneID] {
			out[record.SessionID] = true
		}
	}
	return out
}

func (s *Service) IsOfficeHiredSession(sessionID string) bool {
	record, ok, err := zentty.FindPaneRecord(s.homeDir, sessionID)
	if err != nil || !ok {
		return false
	}
	client, err := stateclient.NewWithPort(s.homeDir, s.port, 0)
	if err != nil {
		return false
	}
	hired, err := client.GetHired(record.PaneID)
	return err == nil && hired.WorklaneID == record.WorklaneID
}

func (s *Service) DismissSession(ctx context.Context, sessionID string) error {
	record, ok, err := zentty.FindPaneRecord(s.homeDir, sessionID)
	if err != nil || !ok || !s.IsOfficeHiredSession(sessionID) {
		writeControlLog(s.homeDir, controlLogEntry{
			Proc:     "server",
			Op:       "server-dismiss",
			Pane:     record.PaneID,
			Worklane: record.WorklaneID,
			Result:   "not-office-hired",
			Reason:   "server-dismiss-not-office-hired",
		})
		return errors.New("not-office-hired")
	}
	cli := record.CLI
	if cli == "" {
		var err error
		cli, err = s.deps.LookPath("zentty")
		if err != nil {
			writeControlLog(s.homeDir, controlLogEntry{
				Proc:     "server",
				Op:       "server-dismiss",
				Pane:     record.PaneID,
				Worklane: record.WorklaneID,
				Result:   "dismiss-failed",
				Reason:   "server-dismiss-office-unavailable",
			})
			return errors.New("dismiss-failed")
		}
	}
	return runDismiss(ctx, cli, record.Socket, record.WorklaneID, record.PaneID, s.homeDir, false, "server", "server-dismiss")
}

func agentExitCommand(agent string) string {
	switch agent {
	case "claude", "codex", "agy":
		return "/exit"
	case "gemini":
		return "/quit"
	default:
		return ""
	}
}

func (s *Service) RoleFile(launchID string) (string, error) {
	if !launchIDPattern.MatchString(launchID) {
		return "", errors.New("invalid launch id")
	}
	return filepath.Join(s.homeDir, "hire", "roles", launchID+".md"), nil
}

func (s *Service) loadRoles() []Role {
	roles, err := LoadRoles(s.homeDir)
	if err == nil {
		return roles
	}
	s.rolesWarn.Do(func() { log.Printf("[hire] could not read roles.json; using built-in roles") })
	return BuiltInRoles()
}

func findSpec(id string) (agentSpec, bool) {
	for _, spec := range agentSpecs {
		if spec.id == id {
			return spec, true
		}
	}
	return agentSpec{}, false
}

func runSplit(ctx context.Context, cli string, env, args []string) error {
	cmd := exec.CommandContext(ctx, cli, args...)
	cmd.Env = env
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

func focusReason(err error) string {
	var focusErr *FocusError
	if errors.As(err, &focusErr) {
		return focusErr.Code
	}
	return "office-unavailable"
}

func targetReason(err error) string {
	var focusErr *FocusError
	if errors.As(err, &focusErr) {
		return focusErr.Code
	}
	return "office-unavailable"
}

func newLaunchID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func shortID(id string) string {
	if len(id) > 13 {
		return id[len(id)-8:]
	}
	return id
}
