package hook

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alexpalyan/agent-office/internal/auth"
)

func TestRunPromptClaimWithoutMarkerQueriesServerAndPrintsNothingWhenEmpty(t *testing.T) {
	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"sessionId": "claude-session", "interrupt": false})
	}))
	defer ts.Close()
	c := &Client{HomeDir: t.TempDir(), BaseURL: ts.URL, Token: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}
	var out strings.Builder
	RunPromptClaim(c, strings.NewReader(`{"session_id":"claude-session"}`), &out)
	if requests.Load() != 1 || out.Len() != 0 {
		t.Fatalf("request count=%d output=%q, want one request and no output", requests.Load(), out.String())
	}
}

func TestRunPromptClaimVerifiesProofAndFormatsExplanation(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(map[bool]string{true: "valid", false: "invalid"}[valid], func(t *testing.T) {
			token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Nonce string `json:"nonce"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Nonce == "" {
					t.Errorf("request body nonce invalid: %v", err)
				}
				proof := auth.PromptClaimProofWithKey(token, request.Nonce, "claude-session", "p1", "continue work", false)
				if !valid {
					proof = "invalid"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "p1", "sessionId": "claude-session", "text": "continue work", "interrupt": false, "proof": proof,
				})
			}))
			defer ts.Close()
			c := &Client{HomeDir: t.TempDir(), BaseURL: ts.URL, Token: token}
			var out strings.Builder
			RunPromptClaim(c, strings.NewReader(`{"session_id":"claude-session"}`), &out)
			if !valid {
				if out.Len() != 0 {
					t.Fatalf("invalid proof produced output: %q", out.String())
				}
				return
			}
			var got struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
				t.Fatalf("output is not JSON: %q: %v", out.String(), err)
			}
			want := queuedPromptExplanation("continue work")
			if got.Text != want {
				t.Fatalf("text=%q, want %q", got.Text, want)
			}
		})
	}
}

func TestRunPromptClaimReturnsSignedInterrupt(t *testing.T) {
	const sessionID = "claude-session"
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Nonce string `json:"nonce"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		proof := auth.PromptClaimProofWithKey(token, req.Nonce, sessionID, "", "", true)
		_ = json.NewEncoder(w).Encode(map[string]any{"sessionId": sessionID, "interrupt": true, "proof": proof})
	}))
	defer ts.Close()
	c := &Client{HomeDir: t.TempDir(), BaseURL: ts.URL, Token: token}
	var out strings.Builder
	RunPromptClaim(c, strings.NewReader(`{"session_id":"`+sessionID+`"}`), &out)
	if out.String() != "{\"interrupt\":true}\n" {
		t.Fatalf("got %q", out.String())
	}
}

func TestRunPromptClaimClientDoesNotNeedMarker(t *testing.T) {
	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"prompt":null}`))
	}))
	defer ts.Close()
	c := &Client{HomeDir: t.TempDir(), BaseURL: ts.URL, Token: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", IsClient: true}
	var out strings.Builder
	RunPromptClaim(c, strings.NewReader(`{"session_id":"claude-session"}`), &out)
	if requests.Load() != 1 || out.Len() != 0 {
		t.Fatalf("requests=%d output=%q, want one request and no output", requests.Load(), out.String())
	}
}
