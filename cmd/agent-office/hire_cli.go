package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/alexpalyan/agent-office/internal/agentbin"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hire"
)

func runHireCLI(args []string) {
	parsed, err := hire.ParseCLIArgs(args, os.Stdin)
	if err != nil {
		hireCLIError(err.Error())
		return
	}
	if parsed.Help {
		fmt.Print(hire.CLIHelp())
		return
	}
	rt := config.LoadRuntime()
	bin, err := os.Executable()
	if err != nil {
		hireCLIError("binary-unavailable")
		return
	}
	deps := hire.Dependencies{}
	if parsed.Bin != "" {
		deps.AgentBinOverrides = map[string]string{parsed.Agent: parsed.Bin}
	}
	svc := hire.NewService(rt.HomeDir, bin, rt.Port, deps)
	if parsed.List {
		if shouldWaitForAgyModels(parsed, agyCLIAvailable()) {
			// The refresh logs one warning with its cause on failure; don't emit a
			// second CLI warning for the same attempt.
			_ = svc.WaitForAgyModels(context.Background())
		}
		_ = json.NewEncoder(os.Stdout).Encode(svc.ListOptions(context.Background()))
		return
	}
	if os.Getenv("AGENT_OFFICE_HIRED") == "1" {
		hireCLIError("hired-cannot-hire")
		return
	}
	if len([]rune(parsed.Task)) > hire.MaxTaskRunes || strings.IndexByte(parsed.Task, 0) >= 0 {
		hireCLIError("bad-request")
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		hireCLIError("working-directory-unavailable")
		return
	}
	var dir string
	if parsed.ResumeSession != "" {
		dir, err = hire.ResolveResumeWorkingDirectory(parsed.Agent, parsed.ResumeSession, parsed.Directory, cwd)
	} else {
		dir, err = hire.ValidateWorkingDirectory(parsed.Directory, cwd)
	}
	if err != nil {
		hireCLIError(err.Error())
		return
	}
	title, err := hire.ValidateTitle(parsed.Title)
	if err != nil {
		hireCLIError("invalid-title")
		return
	}
	if parsed.Agent == "agy" && parsed.Model != "default" {
		if shouldWaitForAgyModels(parsed, agyCLIAvailable()) {
			if err := svc.WaitForAgyModels(context.Background()); err != nil {
				hireCLIError("models-unavailable")
				return
			}
		}
	}
	options := svc.ListOptionsForAgent(context.Background(), parsed.Agent)
	role := parsed.Role
	if role == "" {
		for _, item := range options.Roles {
			if item.ID == "developer" {
				role = item.ID
				break
			}
		}
		if role == "" && len(options.Roles) > 0 {
			role = options.Roles[0].ID
		}
	}
	effort := parsed.Effort
	for _, agent := range options.Agents {
		if agent.ID != parsed.Agent {
			continue
		}
		for _, model := range agent.Models {
			if model.ID == parsed.Model {
				if len(model.Efforts) == 0 {
					effort = ""
				} else if parsed.Agent != "codex" && effort == "default" && !hasEffort(model.Efforts, "default") {
					effort = model.DefaultEffort
					if effort == "" {
						effort = model.Efforts[0]
					}
				}
			}
		}
	}
	req := hire.Request{Agent: parsed.Agent, Model: parsed.Model, Effort: effort, Role: role, Task: parsed.Task, WorklaneID: os.Getenv("ZENTTY_WORKLANE_ID"), CWD: dir, Title: title, RequesterPaneID: os.Getenv("ZENTTY_PANE_ID"), ResumeLatest: parsed.Resume && parsed.ResumeSession == "", ResumeSessionID: parsed.ResumeSession}
	if err := setClientPaneSource(rt.HomeDir); err != nil {
		hireCLIError(err.Error())
		return
	}
	started, err := svc.StartLocal(context.Background(), req, dir, title, os.Environ())
	if err != nil {
		hireCLIError(err.Error())
		return
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"status": "started", "paneId": started.PaneID, "worklaneId": started.WorklaneID})
}

func agyCLIAvailable() bool {
	_, err := agentbin.Resolve("agy", "", os.Environ(), exec.LookPath)
	return err == nil
}

func shouldWaitForAgyModels(parsed hire.CLIOptions, agyAvailable bool) bool {
	return agyAvailable && (parsed.List || parsed.Agent == "agy" && parsed.Model != "default")
}

func hasEffort(efforts []string, wanted string) bool {
	for _, effort := range efforts {
		if effort == wanted {
			return true
		}
	}
	return false
}

func hireCLIError(reason string) {
	stderr, payload := hireCLIErrorPayload(reason)
	fmt.Fprintln(os.Stderr, stderr)
	_ = json.NewEncoder(os.Stdout).Encode(payload)
	os.Exit(1)
}

func hireCLIErrorPayload(detail string) (string, map[string]string) {
	payload := map[string]string{"status": "error", "reason": detail}
	if strings.HasPrefix(detail, "invalid-agent-bin:") {
		payload["reason"] = "invalid-agent-bin"
		payload["detail"] = detail
	}
	return detail, payload
}
