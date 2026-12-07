package hook

import (
	"github.com/alexpalyan/agent-office/internal/tools"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func updateZenttyPane(c *Client, sessionID, tool string, ended bool) {
	if c == nil || sessionID == "" || c.HomeDir == "" {
		return
	}
	if ended {
		_ = zentty.RemovePane(c.HomeDir, sessionID)
		return
	}
	_ = zentty.RecordFromEnv(c.HomeDir, sessionID, tool)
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
