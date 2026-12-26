package hire

import (
	"context"
	"errors"
	"time"

	"github.com/alexpalyan/agent-office/internal/transcript"
)

// HiredAgent is the stable, machine-readable summary returned by `hired`.
type HiredAgent struct {
	PaneID       string                     `json:"paneId"`
	Agent        string                     `json:"agent"`
	Title        string                     `json:"title"`
	State        string                     `json:"state"`
	Questions    []transcript.CodexQuestion `json:"questions,omitempty"`
	StartedAt    time.Time                  `json:"startedAt"`
	ResumeFailed bool                       `json:"resumeFailed"`
}

// ListHiredAgents returns valid hired panes in the current Worklane.
func ListHiredAgents(ctx context.Context, homeDir, cli, socket, worklaneID, ownPaneID string) ([]HiredAgent, error) {
	if !worklaneRE.MatchString(worklaneID) {
		return nil, errors.New("no-worklane")
	}
	if err := cleanupHiredRecords(homeDir, cli, socket, "cli", "hired"); err != nil {
		return nil, err
	}
	client, err := hiredStateClient(homeDir)
	if err != nil {
		return nil, errors.New("server-unavailable")
	}
	stored, err := client.ListHired(worklaneID)
	if err != nil {
		return nil, err
	}
	result := make([]HiredAgent, 0, len(stored))
	for _, value := range stored {
		paneID := value.PaneID
		if paneID == ownPaneID {
			continue
		}
		record := hiredFromState(&value)
		if !hiredWrapperIsAlive(record) {
			_ = closeHiredRecord(homeDir, paneID, "cli", "hired", "wrapper-dead", client)
			continue
		}
		boot, bootErr := systemBootTime()
		if bootErr == nil && record.BootTime.Unix() != boot.Unix() {
			_ = closeHiredRecord(homeDir, paneID, "cli", "hired", "boot-changed", client)
			continue
		}
		pane, err := readTargetWithHired(ctx, cli, socket, worklaneID, paneID, homeDir)
		state := "unknown"
		if err == nil && pane.HiredRecord {
			screen, screenErr := readScreen(ctx, cli, socket, worklaneID, paneID, pane.Token, 80)
			if screenErr == nil {
				state = resolveHiredAgentState(&pane, screen)
			}
		} else {
			pane = targetPane{ID: paneID, Worklane: worklaneID, HiredRecord: true, Agent: record.Agent}
		}
		agent := HiredAgent{PaneID: paneID, Agent: record.Agent, Title: pane.Title, State: state, StartedAt: record.CreatedAt.UTC(), ResumeFailed: record.ResumeFailed}
		if normalizeAgent(record.Agent) == "codex" {
			agent.Questions = openCodexQuestions(pane)
			for i := range agent.Questions {
				agent.Questions[i].Options = codexQuestionDisplayOptions(agent.Questions[i])
			}
		}
		result = append(result, agent)
	}
	return result, nil
}
