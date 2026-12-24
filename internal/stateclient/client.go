package stateclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/statedb"
)

const DefaultTimeout = 2 * time.Second

var ErrServerUnavailable = errors.New("server-unavailable: start the Agent Office server with `agent-office start`")

type APIError struct {
	Status int
	Reason string
}

func (e *APIError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	return fmt.Sprintf("server returned HTTP %d", e.Status)
}

type Client struct {
	BaseURL, Token string
	Timeout        time.Duration
	HTTP           *http.Client
	Now            func() time.Time
}

// New loads client credentials when homeDir is paired; otherwise it signs with auth-token.
func New(homeDir string, timeout time.Duration) (*Client, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", 3334)
	token := ""
	cfg, exists, err := auth.LoadClientConfig(homeDir)
	if exists {
		if err != nil {
			return nil, err
		}
		base = cfg.URL
		token = cfg.Key
	} else {
		token = auth.ReadSecretFile(filepath.Join(homeDir, auth.AuthTokenFile))
	}
	return &Client{BaseURL: strings.TrimRight(base, "/"), Token: token, Timeout: timeout, Now: time.Now}, nil
}

func (c *Client) do(method, route string, body []byte, out any) error {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	fullPath := route
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+route, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	ts := fmt.Sprint(now().UnixMilli())
	req.Header.Set("X-Office-Timestamp", ts)
	req.Header.Set("X-Office-Signature", hook.SignBytes(c.Token, method, fullPath, ts, body))
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return ErrServerUnavailable
	}
	defer resp.Body.Close()
	var raw json.RawMessage
	_ = json.NewDecoder(resp.Body).Decode(&raw)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(raw, &e)
		return &APIError{Status: resp.StatusCode, Reason: e.Reason}
	}
	if out != nil {
		if err = json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) PutPane(p statedb.Pane) error {
	data, e := json.Marshal(p)
	if e != nil {
		return e
	}
	return c.do(http.MethodPost, "/state/panes", data, nil)
}
func (c *Client) DeletePane(sessionID string) error {
	return c.do(http.MethodDelete, "/state/panes/"+url.PathEscape(sessionID), nil, nil)
}
func (c *Client) GetPane(sessionID string) (*statedb.Pane, error) {
	var p statedb.Pane
	e := c.do(http.MethodGet, "/state/panes/"+url.PathEscape(sessionID), nil, &p)
	if e != nil {
		return nil, e
	}
	return &p, nil
}
