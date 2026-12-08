package hook

import (
	"encoding/json"
	"io"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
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
	if sessionID == "" || !c.IsClient && !hasPromptClaimMarker(c.HomeDir, sessionID) {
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
	var result struct {
		ItemID    string `json:"id"`
		SessionID string `json:"sessionId"`
		Text      string `json:"text"`
		Interrupt bool   `json:"interrupt"`
		Proof     string `json:"proof"`
	}
	if json.Unmarshal(resp, &result) != nil || result.SessionID != sessionID || result.Text == "" && !result.Interrupt {
		return
	}
	if !auth.VerifyPromptClaimProof(c.Token, nonce, result.SessionID, result.ItemID, result.Text, result.Interrupt, result.Proof) {
		return
	}
	output := make(map[string]any)
	if result.Interrupt {
		output["interrupt"] = true
	}
	if result.Text != "" {
		output["text"] = queuedPromptExplanation(result.Text)
	}
	encoded, err := json.Marshal(output)
	if err == nil {
		_, _ = stdout.Write(append(encoded, '\n'))
	}
}

func hasPromptClaimMarker(homeDir, sessionID string) bool {
	return hasPromptMarker(homeDir, sessionID) || chat.HasInterruptMarker(homeDir, sessionID)
}

func stringValue(value any) string {
	s, _ := value.(string)
	return s
}
