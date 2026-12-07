package hook

import (
	"encoding/json"
	"io"

	"github.com/alexpalyan/agent-office/internal/auth"
)

// RunPromptClaim polls the authenticated office queue for a Claude mod prompt.
// It prints nothing for missing markers, empty queues, errors, or invalid proofs.
func RunPromptClaim(c *Client, stdin io.Reader, stdout io.Writer) {
	if c == nil || c.Token == "" {
		return
	}
	d, ok := readStdinJSON(stdin)
	if !ok {
		return
	}
	sessionID := stringValue(d["session_id"])
	if sessionID == "" || !c.IsClient && !hasPromptMarker(c.HomeDir, sessionID) {
		return
	}
	nonce, err := auth.RandomHex(16)
	if err != nil {
		return
	}
	body, err := json.Marshal(map[string]string{"session_id": sessionID, "nonce": nonce})
	if err != nil {
		return
	}
	status, resp, err := c.DoSigned("POST", "/prompt-claim", body, c.requestTimeout())
	if err != nil || status != 200 {
		return
	}
	text := verifiedPromptText(c.Token, nonce, resp)
	if text == "" {
		return
	}
	encoded, err := json.Marshal(map[string]string{"text": queuedPromptExplanation(text)})
	if err == nil {
		_, _ = stdout.Write(append(encoded, '\n'))
	}
}

func stringValue(value any) string {
	s, _ := value.(string)
	return s
}
