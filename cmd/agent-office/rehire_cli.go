package main

import (
	"context"
	"encoding/json"
	"os"

	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hire"
)

func runRehireCLI(args []string) {
	paneID, err := hire.ParseRehireArgs(args)
	if err != nil {
		hireCLIError(err.Error())
		return
	}
	rt := config.LoadRuntime()
	bin, err := os.Executable()
	if err != nil {
		hireCLIError("binary-unavailable")
		return
	}
	if err := setClientPaneSource(rt.HomeDir); err != nil {
		hireCLIError(err.Error())
		return
	}
	svc := hire.NewService(rt.HomeDir, bin, rt.Port, hire.Dependencies{})
	started, err := svc.RehireLocal(context.Background(), paneID, os.Environ())
	if err != nil {
		hireCLIError(err.Error())
		return
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"status": "started", "paneId": started.PaneID, "worklaneId": started.WorklaneID})
}
