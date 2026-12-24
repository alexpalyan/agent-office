package hook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
)

const (
	MaxStdinBytes    = 2 << 20 // 2 MiB
	MaxResponseBytes = 1 << 20 // 1 MiB
	DefaultTimeout   = 1500 * time.Millisecond
)

// Client sends signed loopback requests to the Agent Office server.
type Client struct {
	HomeDir               string
	ClaudeDir             string
	BaseURL               string
	Token                 string
	IsClient              bool
	HTTP                  *http.Client
	Timeout               time.Duration
	Now                   func() time.Time
	UpdateHiredTranscript func(paneID, path string) bool
}

func (c *Client) requestTimeout() time.Duration {
	if c != nil && c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultTimeout
}

// NewClient initializes a loopback Client. If <homeDir>/client.json exists and is valid (0600,
// O_NOFOLLOW, loopback URL), requests are signed with the client key; otherwise it uses auth-token.
func NewClient(homeDir string, port int) *Client {
	if homeDir == "" {
		homeDir = DefaultHomeDir()
	}
	if port <= 0 || port > 65535 {
		port = 3334
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	var tok string
	isClient := false
	if cfg, exists, err := auth.LoadClientConfig(homeDir); exists {
		if err == nil && cfg != nil {
			baseURL = cfg.URL
			tok = cfg.Key
			isClient = true
		}
	} else {
		tok = auth.ReadSecretFile(filepath.Join(homeDir, auth.AuthTokenFile))
	}
	return &Client{
		HomeDir:  homeDir,
		BaseURL:  baseURL,
		Token:    tok,
		IsClient: isClient,
		HTTP:     newLoopbackHTTPClient(DefaultTimeout),
		Now:      time.Now,
	}
}

// DefaultHomeDir returns AGENT_OFFICE_HOME or ~/.agent-office.
func DefaultHomeDir() string {
	if v := os.Getenv("AGENT_OFFICE_HOME"); v != "" {
		return v
	}
	if uh, err := os.UserHomeDir(); err == nil {
		return filepath.Join(uh, ".agent-office")
	}
	return ""
}

// PortFromEnv returns AGENT_OFFICE_PORT or 3334.
func PortFromEnv() int {
	raw := strings.TrimSpace(os.Getenv("AGENT_OFFICE_PORT"))
	if p, err := strconv.Atoi(raw); err == nil && p >= 1 && p <= 65535 {
		return p
	}
	return 3334
}

func newLoopbackHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 800 * time.Millisecond}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			ResponseHeaderTimeout: timeout,
		},
		// Never follow redirects so the token signature or request never leaves 127.0.0.1.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// DoSigned performs a signed HTTP request to pathWithQuery on BaseURL.
func (c *Client) DoSigned(method, pathWithQuery string, body []byte, timeout time.Duration) (int, []byte, error) {
	if c.Token == "" {
		return 0, nil, errors.New("no token")
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	httpClient := c.HTTP
	if httpClient == nil || httpClient.Timeout != timeout {
		httpClient = newLoopbackHTTPClient(timeout)
	}

	req, err := http.NewRequest(method, strings.TrimRight(c.BaseURL, "/")+pathWithQuery, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	nowFn := c.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ts := strconv.FormatInt(nowFn().UnixMilli(), 10)
	sig := SignBytes(c.Token, method, pathWithQuery, ts, body)
	req.Header.Set("X-Office-Timestamp", ts)
	req.Header.Set("X-Office-Signature", sig)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, respBytes, nil
}

// SignBytes computes HMAC-SHA256(token, method+"\n"+path+"\n"+ts+"\n"+body) hex.
func SignBytes(token, method, pathWithQuery, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(method + "\n" + pathWithQuery + "\n" + ts + "\n"))
	if len(body) > 0 {
		mac.Write(body)
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyPermissionProof verifies HMAC-SHA256(token, nonce+permID+decision) in constant time.
func VerifyPermissionProof(token, nonce, permID, decision, proofHex string) bool {
	if token == "" || nonce == "" || permID == "" || (decision != "allow" && decision != "allow-remember" && decision != "deny" && decision != "terminal") {
		return false
	}
	given, err := hex.DecodeString(proofHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(nonce + permID + decision))
	return hmac.Equal(given, mac.Sum(nil))
}

// VerifyPromptProof verifies HMAC-SHA256(token, "office-prompt\n"+nonce+"\n"+id+"\n"+text) in constant time.
func VerifyPromptProof(token, nonce, promptID, text, proofHex string) bool {
	if token == "" || nonce == "" || promptID == "" || strings.TrimSpace(text) == "" {
		return false
	}
	given, err := hex.DecodeString(proofHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("office-prompt\n" + nonce + "\n" + promptID + "\n" + text))
	return hmac.Equal(given, mac.Sum(nil))
}

// PollPermission long-polls GET /permission/<id>?wait=<s> until decided, expired, or failed.
// Returns a decision only when the matching status and proof are valid and the deadline has not expired.
func (c *Client) PollPermission(permID, nonce string, maxWait time.Duration) (string, bool) {
	if c.Token == "" || !isHexID(permID) || nonce == "" {
		return "", false
	}
	start := c.Now()
	for c.Now().Sub(start) < maxWait {
		left := maxWait - c.Now().Sub(start)
		waitS := int(left.Seconds())
		if waitS > 25 {
			waitS = 25
		}
		if waitS < 1 {
			waitS = 1
		}
		path := fmt.Sprintf("/permission/%s?wait=%d", permID, waitS)
		status, data, err := c.DoSigned(http.MethodGet, path, nil, time.Duration(waitS+5)*time.Second)
		if err != nil || status != http.StatusOK {
			return "", false
		}
		var r struct {
			Status   string  `json:"status"`
			Deadline float64 `json:"deadline"`
			Decision string  `json:"decision"`
			Proof    string  `json:"proof"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return "", false
		}
		if r.Status == "pending" {
			if r.Deadline > 0 && float64(c.Now().UnixMilli()) > r.Deadline+2000 {
				return "", false
			}
			continue
		}
		if r.Status == "resolved_elsewhere" && r.Decision == "terminal" {
			if !VerifyPermissionProof(c.Token, nonce, permID, r.Decision, r.Proof) {
				return "", false
			}
			return "terminal", true
		}
		if r.Status != "allowed" && r.Status != "denied" {
			return "", false
		}
		if !VerifyPermissionProof(c.Token, nonce, permID, r.Decision, r.Proof) {
			return "", false
		}
		return r.Decision, true
	}
	return "", false
}

func isHexID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func readStdinJSON(r io.Reader) (map[string]any, bool) {
	dec := json.NewDecoder(io.LimitReader(r, MaxStdinBytes))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}
