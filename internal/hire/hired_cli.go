package hire

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HiredAgent is the stable, machine-readable summary returned by `hired`.
type HiredAgent struct {
	PaneID    string    `json:"paneId"`
	Agent     string    `json:"agent"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"startedAt"`
}

// ListHiredAgents returns valid hired panes in the current Worklane.
func ListHiredAgents(ctx context.Context, homeDir, cli, socket, worklaneID, ownPaneID string) ([]HiredAgent, error) {
	if !worklaneRE.MatchString(worklaneID) {
		return nil, errors.New("no-worklane")
	}
	if err := CleanupHiredRecords(homeDir, cli, socket); err != nil {
		return nil, errors.New("hired-list-failed")
	}
	if homeDir == "" || rejectSymlink(homeDir) != nil || rejectSymlink(hiredRecordsDir(homeDir)) != nil {
		return []HiredAgent{}, nil
	}
	entries, err := os.ReadDir(hiredRecordsDir(homeDir))
	if errors.Is(err, os.ErrNotExist) {
		return []HiredAgent{}, nil
	}
	if err != nil {
		return nil, errors.New("hired-list-failed")
	}
	result := make([]HiredAgent, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		paneID := strings.TrimSuffix(name, ".json")
		if filepath.Ext(name) != ".json" || !paneIDRE.MatchString(paneID) || entry.IsDir() || paneID == ownPaneID {
			continue
		}
		record, ok := readValidHiredRecord(homeDir, cli, socket, paneID, worklaneID)
		if !ok {
			continue
		}
		pane, err := readTargetWithHired(ctx, cli, socket, worklaneID, paneID, homeDir)
		if err != nil || !pane.HiredRecord {
			continue
		}
		screen, _ := readScreen(ctx, cli, socket, worklaneID, paneID, pane.Token, 80)
		state := resolveHiredAgentState(&pane, screen)
		result = append(result, HiredAgent{
			PaneID: paneID, Agent: record.Agent, Title: pane.Title,
			State: state, StartedAt: record.CreatedAt.UTC(),
		})
	}
	return result, nil
}
