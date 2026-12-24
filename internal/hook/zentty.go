package hook

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"

	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/tools"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func updateZenttyPane(c *Client, sessionID, tool string, ended bool) {
	if c == nil || sessionID == "" || c.Token == "" {
		return
	}
	if ended {
		_, _, _ = c.DoSigned(http.MethodDelete, "/state/panes/"+url.PathEscape(sessionID), nil, c.requestTimeout())
		return
	}
	pane := statedb.Pane{SessionID: sessionID, Tool: tool, PaneID: os.Getenv("ZENTTY_PANE_ID"), Token: os.Getenv("ZENTTY_PANE_TOKEN"), Socket: os.Getenv("ZENTTY_INSTANCE_SOCKET"), WorklaneID: os.Getenv("ZENTTY_WORKLANE_ID"), CLI: os.Getenv("ZENTTY_CLI_BIN")}
	if zentty.ValidatePaneRecord(zentty.PaneRecord{SessionID: pane.SessionID, Tool: pane.Tool, PaneID: pane.PaneID, Token: pane.Token, Socket: pane.Socket, WorklaneID: pane.WorklaneID, CLI: pane.CLI}) != nil {
		return
	}
	body, err := json.Marshal(pane)
	if err != nil {
		return
	}
	status, response, err := c.DoSigned(http.MethodPost, "/state/panes", body, c.requestTimeout())
	if err == nil && (status == http.StatusOK || status == http.StatusConflict) {
		var result struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(response, &result) == nil && result.Reason == "resume-failed" {
			log.Printf("[hire-run] resume-failed: resumed conversation id did not match the requested session")
		}
	}
}

func relaySessionID(tool string, payload map[string]any) string {
	var nativeID string
	switch tool {
	case "codex":
		nativeID = tools.Short(payload["session_id"], 200)
	case "antigravity":
		nativeID = tools.Short(payload["conversationId"], 200)
	default:
		return ""
	}
	if nativeID == "" {
		return ""
	}
	sessionID, _ := tools.SessionBase(tool, nativeID, "", "")["sessionId"].(string)
	return sessionID
}
