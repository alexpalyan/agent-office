package stateclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/zentty"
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

// Client wraps the hook HTTP/signing client for the state API.
type Client struct {
	hookClient *hook.Client
	Timeout    time.Duration
}

// New uses the configured server port and the same credentials as hook clients.
func New(homeDir string, timeout time.Duration) (*Client, error) {
	rt := config.LoadRuntime()
	if homeDir == "" {
		homeDir = rt.HomeDir
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Client{hookClient: hook.NewClient(homeDir, rt.Port), Timeout: timeout}, nil
}

func (c *Client) do(method, route string, body []byte, out any) error {
	if c == nil || c.hookClient == nil {
		return ErrServerUnavailable
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	status, raw, err := c.hookClient.DoSigned(method, route, body, timeout)
	if err != nil {
		return ErrServerUnavailable
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		var response struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(raw, &response)
		return &APIError{Status: status, Reason: response.Reason}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) PutPane(p statedb.Pane) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return c.do(http.MethodPost, "/state/panes", body, nil)
}

func (c *Client) DeletePane(sessionID string) error {
	return c.do(http.MethodDelete, "/state/panes/"+url.PathEscape(sessionID), nil, nil)
}

func (c *Client) GetPane(sessionID string) (*statedb.Pane, error) {
	var pane statedb.Pane
	if err := c.do(http.MethodGet, "/state/panes/"+url.PathEscape(sessionID), nil, &pane); err != nil {
		return nil, err
	}
	return &pane, nil
}

func (c *Client) ListPanes(paneID, worklaneID string) ([]statedb.Pane, error) {
	query := url.Values{}
	if paneID != "" {
		query.Set("paneId", paneID)
	}
	if worklaneID != "" {
		query.Set("worklaneId", worklaneID)
	}
	route := "/state/panes"
	if encoded := query.Encode(); encoded != "" {
		route += "?" + encoded
	}
	var response struct {
		Panes []statedb.Pane `json:"panes"`
	}
	if err := c.do(http.MethodGet, route, nil, &response); err != nil {
		return nil, err
	}
	return response.Panes, nil
}

func PaneRecord(p statedb.Pane) zentty.PaneRecord {
	return zentty.PaneRecord{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, Token: p.Token, Socket: p.Socket, WorklaneID: p.WorklaneID, CLI: p.CLI, UpdatedAt: time.UnixMilli(p.UpdatedAt).UTC()}
}

func PaneState(p zentty.PaneRecord) statedb.Pane {
	return statedb.Pane{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, Token: p.Token, Socket: p.Socket, WorklaneID: p.WorklaneID, CLI: p.CLI, UpdatedAt: p.UpdatedAt.UnixMilli()}
}

func (c *Client) PaneSource() *zentty.PaneSource {
	return &zentty.PaneSource{
		Get: func(session string) (zentty.PaneRecord, bool, error) {
			p, err := c.GetPane(session)
			if err != nil {
				var apiErr *APIError
				if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
					return zentty.PaneRecord{}, false, nil
				}
				return zentty.PaneRecord{}, false, err
			}
			return PaneRecord(*p), true, nil
		},
		List: func() ([]zentty.PaneRecord, error) {
			panes, err := c.ListPanes("", "")
			if err != nil {
				return nil, err
			}
			out := make([]zentty.PaneRecord, 0, len(panes))
			for _, p := range panes {
				out = append(out, PaneRecord(p))
			}
			return out, nil
		},
		Put:    func(p zentty.PaneRecord) error { return c.PutPane(PaneState(p)) },
		Delete: func(session string) error { return c.DeletePane(session) },
	}
}
