package hire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

var (
	paneIDRE   = regexp.MustCompile(`^pn_[0-9a-f-]{36}$`)
	worklaneRE = regexp.MustCompile(`^wl_[0-9a-f-]{36}$`)
	tokenRE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type FocusError struct{ Code string }

func (e *FocusError) Error() string { return e.Code }

type worklaneEntry struct {
	ID            string `json:"id"`
	IsFocused     bool   `json:"isFocused"`
	FocusedPaneID string `json:"focusedPaneID"`
	Title         string `json:"title"`
	Name          string `json:"name"`
	Order         int    `json:"order"`
}

type paneEntry struct {
	ID           string `json:"id"`
	WorklaneID   string `json:"worklaneID"`
	IsFocused    bool   `json:"isFocused"`
	Title        string `json:"title"`
	WorkingDir   string `json:"workingDirectory"`
	ControlToken string `json:"controlToken"`
}

func FindFocusedWorklane(ctx context.Context, officeHome string, lookPath func(string) (string, error)) (Focus, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	cliDefault, _ := lookPath("zentty")
	bySocket := make(map[string]string)
	records, err := zentty.ReadPaneRecords(filepath.Join(officeHome, zentty.DirName))
	if err != nil {
		return Focus{}, &FocusError{Code: err.Error()}
	}
	for _, record := range records {
		if record.Socket == "" || !socketExists(record.Socket) {
			continue
		}
		if record.CLI != "" {
			bySocket[record.Socket] = record.CLI
		} else if bySocket[record.Socket] == "" {
			bySocket[record.Socket] = cliDefault
		}
	}
	if userHome, err := os.UserHomeDir(); err == nil {
		pattern := filepath.Join(userHome, ".config", "zentty", "run", "ipc-*", "zentty.sock")
		paths, _ := filepath.Glob(pattern)
		for _, path := range paths {
			if socketExists(path) && bySocket[path] == "" {
				bySocket[path] = cliDefault
			}
		}
	}
	if len(bySocket) == 0 {
		return Focus{}, &FocusError{Code: "office-unavailable"}
	}

	type candidate struct {
		focus Focus
		cli   string
	}
	var focused []candidate
	answered := false
	for socket, cli := range bySocket {
		if cli == "" {
			continue
		}
		worklanes, err := listWorklanes(ctx, cli, socket)
		if err != nil {
			continue
		}
		answered = true
		for _, wl := range worklanes {
			if wl.IsFocused && worklaneRE.MatchString(wl.ID) && paneIDRE.MatchString(wl.FocusedPaneID) {
				worklaneTitle := strings.TrimSpace(wl.Title)
				if worklaneTitle == "" {
					worklaneTitle = strings.TrimSpace(wl.Name)
				}
				focused = append(focused, candidate{focus: Focus{
					Socket: socket, WorklaneID: wl.ID, PaneID: wl.FocusedPaneID,
					WorklaneTitle: worklaneTitle, WorklaneOrder: wl.Order,
				}, cli: cli})
			}
		}
	}
	if len(focused) > 1 {
		return Focus{}, &FocusError{Code: "ambiguous-focused-worklane"}
	}
	if len(focused) == 0 {
		if answered {
			return Focus{}, &FocusError{Code: "no-focused-worklane"}
		}
		return Focus{}, &FocusError{Code: "office-unavailable"}
	}

	selected := focused[0]
	selected.focus.CLI = selected.cli
	panes, err := listPanes(ctx, selected.cli, selected.focus.Socket, selected.focus.WorklaneID)
	if err != nil {
		return Focus{}, &FocusError{Code: "office-unavailable"}
	}
	for _, pane := range panes {
		if pane.ID == selected.focus.PaneID && pane.WorklaneID == selected.focus.WorklaneID && pane.IsFocused && tokenRE.MatchString(pane.ControlToken) {
			selected.focus.PaneToken = pane.ControlToken
			selected.focus.CWD = pane.WorkingDir
			selected.focus.Room = roomCaption(selected.focus.WorklaneTitle, selected.focus.WorklaneOrder, pane.Title, pane.WorkingDir)
			break
		}
	}
	if selected.focus.PaneToken == "" {
		return Focus{}, &FocusError{Code: "office-unavailable"}
	}
	return selected.focus, nil
}

// FindWorklane resolves an explicitly requested Worklane across every live
// Zentty socket and selects a valid pane token from that lane. The caller must
// first verify the ID against its recently published Worklane catalogue.
func FindWorklane(ctx context.Context, officeHome, worklaneID string, lookPath func(string) (string, error)) (Focus, error) {
	if !worklaneRE.MatchString(worklaneID) {
		return Focus{}, &FocusError{Code: "worklane-closed"}
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	bySocket := zentty.DiscoverSocketCLIs(officeHome, lookPath)
	if len(bySocket) == 0 {
		return Focus{}, &FocusError{Code: "office-unavailable"}
	}
	var found *Focus
	answered := false
	for socket, cli := range bySocket {
		lanes, err := listWorklanes(ctx, cli, socket)
		if err != nil {
			continue
		}
		answered = true
		for _, lane := range lanes {
			if lane.ID != worklaneID {
				continue
			}
			if found != nil {
				return Focus{}, &FocusError{Code: "ambiguous-worklane"}
			}
			title := strings.TrimSpace(lane.Title)
			if title == "" {
				title = strings.TrimSpace(lane.Name)
			}
			selected := Focus{CLI: cli, Socket: socket, WorklaneID: lane.ID, PaneID: lane.FocusedPaneID, WorklaneTitle: title, WorklaneOrder: lane.Order}
			panes, err := listPanes(ctx, cli, socket, lane.ID)
			if err != nil {
				return Focus{}, &FocusError{Code: "worklane-closed"}
			}
			var chosen *paneEntry
			for i := range panes {
				pane := &panes[i]
				if pane.WorklaneID != lane.ID || !paneIDRE.MatchString(pane.ID) || !tokenRE.MatchString(pane.ControlToken) {
					continue
				}
				if pane.ID == lane.FocusedPaneID {
					chosen = pane
					break
				}
				if chosen == nil {
					chosen = pane
				}
			}
			if chosen == nil {
				return Focus{}, &FocusError{Code: "worklane-closed"}
			}
			selected.PaneID, selected.PaneToken, selected.CWD = chosen.ID, chosen.ControlToken, chosen.WorkingDir
			selected.Room = roomCaption(selected.WorklaneTitle, selected.WorklaneOrder, chosen.Title, chosen.WorkingDir)
			found = &selected
		}
	}
	if found != nil {
		return *found, nil
	}
	if !answered {
		return Focus{}, &FocusError{Code: "office-unavailable"}
	}
	return Focus{}, &FocusError{Code: "worklane-closed"}
}

func roomCaption(worklaneTitle string, worklaneOrder int, paneTitle, workingDirectory string) string {
	name := strings.TrimSpace(worklaneTitle)
	if name == "" {
		name = cleanPaneTitle(paneTitle)
	}
	if name == "" && worklaneOrder > 0 {
		name = fmt.Sprintf("Worklane %d", worklaneOrder)
	}
	if name == "" {
		name = "Worklane"
	}
	name = truncateRoomName(name)
	if folder := filepath.Base(strings.TrimSpace(workingDirectory)); folder != "." && folder != string(filepath.Separator) && folder != "" {
		return name + " · " + folder
	}
	return name
}

func cleanPaneTitle(title string) string {
	title = strings.TrimSpace(title)
	for _, spinner := range []string{"✳", "✢", "✻", "✱", "✽"} {
		if strings.HasPrefix(title, spinner) {
			title = strings.TrimSpace(strings.TrimPrefix(title, spinner))
			break
		}
	}
	return truncateRoomName(title)
}

func truncateRoomName(title string) string {
	runes := []rune(title)
	if len(runes) > 60 {
		title = string(runes[:59]) + "…"
	}
	return title
}

func socketExists(path string) bool {
	if !filepath.IsAbs(path) || filepath.Base(path) != "zentty.sock" || strings.Contains(path, "..") {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0 && info.Mode()&os.ModeSymlink == 0
}

// ValidateLocalIdentity verifies the inherited panel credentials before a CLI
// launch can issue a split command.
func ValidateLocalIdentity(paneID, paneToken, worklaneID, socket string) error {
	if !paneIDRE.MatchString(paneID) || !tokenRE.MatchString(paneToken) || !worklaneRE.MatchString(worklaneID) || !socketExists(socket) {
		return errors.New("not-in-office")
	}
	return nil
}

func listWorklanes(parent context.Context, cli, socket string) ([]worklaneEntry, error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "worklane", "list", "--json")
	cmd.Env = zentty.CommandEnv(socket)
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list worklanes: %w", err)
	}
	var entries []worklaneEntry
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return nil, errors.New("invalid worklane list")
	}
	return entries, nil
}

func listPanes(parent context.Context, cli, socket, worklaneID string) ([]paneEntry, error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "list", "--include-control-token", "--json", "--worklane-id", worklaneID, "panes")
	cmd.Env = zentty.CommandEnv(socket)
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list panes: %w", err)
	}
	var entries []paneEntry
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return nil, errors.New("invalid pane list")
	}
	return entries, nil
}
