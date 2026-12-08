package hook

import (
	"encoding/json"
	"io"

	"github.com/alexpalyan/agent-office/internal/chat"
)

// RunModPing renews Claude mod presence for a single session without sending text.
func RunModPing(c *Client, stdin io.Reader) int {
	if c == nil || c.Token == "" {
		return 1
	}
	d, ok := readStdinJSON(stdin)
	if !ok {
		return 1
	}
	sessionID := stringValue(d["session_id"])
	if !chat.SessionIDPattern.MatchString(sessionID) || len(sessionID) > 200 {
		return 1
	}
	body, err := json.Marshal(map[string]string{"session_id": sessionID})
	if err != nil {
		return 1
	}
	status, _, err := c.DoSigned("POST", "/mod-ping", body, c.requestTimeout())
	if err != nil || status != 200 {
		return 1
	}
	return 0
}
