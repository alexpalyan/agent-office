package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestParseAgyMenuFixtures(t *testing.T) {
	for _, tc := range []struct {
		file, kind, question string
		labels               []string
	}{
		{"agy-permission-menu.txt", agyPermissionMenu, "Grant requested permission?", []string{
			"Yes, grant permission",
			"Yes, and always grant permission for 'tool:update_steps' in this conversation",
			"Yes, and always grant permission for 'tool:update_steps' (Persist to settings.json)",
			"No, deny permission",
			"No, and always deny permission for 'tool:update_steps' in this conversation",
			"No, and always deny permission for 'tool:update_steps' (Persist to settings.json)",
		}},
		{"agy-command-menu.txt", agyCommandMenu, "Run this command?\nRequesting permission for:\nrm rm-target.txt", []string{"Yes, run command", "No, cancel"}},
		{"agy-file-edit-menu.txt", agyFileEditMenu, "Allow creation of this file?\nFile: edit-target.txt", []string{
			"Yes, allow creation",
			"Yes, and always allow non-workspace access",
			"No, deny creation",
		}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			text, err := os.ReadFile(filepath.Join("testdata", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			menu := ParseAgyMenu(string(text))
			if menu == nil || menu.Kind != tc.kind || menu.Question != tc.question || len(menu.Options) != len(tc.labels) {
				t.Fatalf("menu = %+v", menu)
			}
			for i, label := range tc.labels {
				if menu.Options[i].Label != label || !menu.Options[i].Safe {
					t.Fatalf("option %d = %+v", i, menu.Options[i])
				}
				if menu.Options[i].Selected != (i == 0) {
					t.Fatalf("option %d selection = %+v", i, menu.Options[i])
				}
			}
		})
	}
	for _, text := range []string{
		"ordinary terminal text\n> 1. Yes\n  2. No",
		"Grant requested permission?\n  1. Yes\n  2. No",
		"Allow creation of this file?\n> 1. Yes",
	} {
		if ParseAgyMenu(text) != nil {
			t.Fatalf("unconfirmed or incomplete screen parsed as a menu: %q", text)
		}
	}
}

func TestInspectAndAnswerAgyMenu(t *testing.T) {
	zentty.SetPaneSource(testPaneSource())
	t.Cleanup(func() { zentty.SetPaneSource(nil) })
	home := t.TempDir()
	currentPath := filepath.Join(home, "screen.json")
	selectedPath := filepath.Join(home, "selected.json")
	dismissedPath := filepath.Join(home, "dismissed.json")
	listPath := filepath.Join(home, "pane-list.json")
	commandsPath := filepath.Join(home, "pane-commands.log")
	writeScreen := func(path, name string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(map[string]string{"text": string(data)})
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeScreen(currentPath, "agy-command-menu.txt")
	selected, err := os.ReadFile(filepath.Join("testdata", "agy-command-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	selectedText := strings.Replace(string(selected), "> 1. Yes, run command\n  2. No, cancel", "  1. Yes, run command\n> 2. No, cancel", 1)
	selectedJSON, _ := json.Marshal(map[string]string{"text": selectedText})
	if err := os.WriteFile(selectedPath, selectedJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	dismissedJSON, _ := json.Marshal(map[string]string{"text": "> "})
	if err := os.WriteFile(dismissedPath, dismissedJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listPath, paneJSON(testAgyPane, "Antigravity", "running"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(home, "zentty")
	script := "#!/bin/sh\n" +
		"case \"$1 $2\" in\n" +
		"'pane list') cat \"$PANE_LIST\";;\n" +
		"'pane read') cat \"$SCREEN_CURRENT\";;\n" +
		"'pane send-key') printf '%s\\n' \"$6\" >> \"$PANE_COMMANDS\"; if [ \"$6\" = Down ]; then cp \"$SCREEN_SELECTED\" \"$SCREEN_CURRENT\"; elif [ \"$6\" = Enter ]; then cp \"$SCREEN_DISMISSED\" \"$SCREEN_CURRENT\"; fi;;\n" +
		"*) exit 8;;\n" +
		"esac\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAgyPaneRecord(t, home, cli)
	t.Setenv("AGENT_OFFICE_HOME", home)
	t.Setenv("PANE_LIST", listPath)
	t.Setenv("SCREEN_CURRENT", currentPath)
	t.Setenv("SCREEN_SELECTED", selectedPath)
	t.Setenv("SCREEN_DISMISSED", dismissedPath)
	t.Setenv("PANE_COMMANDS", commandsPath)

	menu, result := InspectAgyMenu(context.Background(), testAgySession)
	if !result.OK || menu == nil || menu.Kind != agyCommandMenu {
		t.Fatalf("InspectAgyMenu = menu=%+v result=%+v", menu, result)
	}
	result = AnswerAgyMenu(context.Background(), testAgySession, *menu, "No, cancel")
	if !result.OK {
		t.Fatalf("AnswerAgyMenu = %+v", result)
	}
	commands, err := os.ReadFile(commandsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(commands) != "Down\nEnter\n" {
		t.Fatalf("sent keys = %q", commands)
	}
}

func TestAnswerAgyMenuFailsClosedWhenMenuChanged(t *testing.T) {
	zentty.SetPaneSource(testPaneSource())
	t.Cleanup(func() { zentty.SetPaneSource(nil) })
	home := t.TempDir()
	cli := filepath.Join(home, "zentty")
	currentPath := filepath.Join(home, "screen.json")
	listPath := filepath.Join(home, "pane-list.json")
	commandsPath := filepath.Join(home, "pane-commands.log")
	data, err := os.ReadFile(filepath.Join("testdata", "agy-file-edit-menu.txt"))
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(map[string]string{"text": string(data)})
	if err := os.WriteFile(currentPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listPath, paneJSON(testAgyPane, "Antigravity", "needs-input"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = 'pane list' ]; then cat \"$PANE_LIST\"; elif [ \"$1 $2\" = 'pane read' ]; then cat \"$SCREEN_CURRENT\"; elif [ \"$1 $2\" = 'pane send-key' ]; then echo \"$5\" >> \"$PANE_COMMANDS\"; else exit 8; fi\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAgyPaneRecord(t, home, cli)
	t.Setenv("AGENT_OFFICE_HOME", home)
	t.Setenv("PANE_LIST", listPath)
	t.Setenv("SCREEN_CURRENT", currentPath)
	t.Setenv("PANE_COMMANDS", commandsPath)
	expected := ParseAgyMenuFixture(t, "agy-command-menu.txt")
	result := AnswerAgyMenu(context.Background(), testAgySession, expected, "No, cancel")
	if result.OK || result.Reason != "screen-changed" {
		t.Fatalf("AnswerAgyMenu = %+v", result)
	}
	if _, err := os.Stat(commandsPath); !os.IsNotExist(err) {
		t.Fatalf("sent input to changed screen: %v", err)
	}
}

func ParseAgyMenuFixture(t *testing.T, name string) ScreenMenu {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	menu := ParseAgyMenu(string(data))
	if menu == nil {
		t.Fatalf("fixture %s did not parse", name)
	}
	return *menu
}
