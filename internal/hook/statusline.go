package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexpalyan/agent-office/internal/tools"
)

// RunStatusLine processes Claude Code's status line JSON from stdin. The normal
// status line prints immediately and dispatches POST /status in the background;
// the subagent mode synchronously posts its snapshot and returns a process status.
func RunStatusLine(c *Client, subagents bool, stdin io.Reader, stdout io.Writer) (exitCode int) {
	defer func() {
		if recover() != nil && subagents {
			exitCode = 1
		}
	}()
	raw, err := io.ReadAll(io.LimitReader(stdin, MaxStdinBytes))
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		if subagents {
			return 1
		}
		return 0
	}
	var d map[string]any
	if json.Unmarshal(raw, &d) != nil || d == nil {
		if subagents {
			return 1
		}
		d = map[string]any{}
	}

	sid := tools.Short(d["session_id"], 200)
	var eventBody []byte
	var defaultLine string

	if subagents {
		tasks, ok := d["tasks"].([]any)
		if !ok {
			return 1
		}
		agents := make([]map[string]any, 0, len(tasks))
		for _, item := range tasks {
			if len(agents) >= 32 {
				break
			}
			t, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id := tools.Short(t["id"], 200)
			if id == "" {
				continue
			}
			a := map[string]any{
				"id":     id,
				"tokens": numOrZero(t["tokenCount"]),
				"status": tools.Short(t["status"], 40),
			}
			if sz, ok := finiteNum(t["contextWindowSize"]); ok && sz > 0 {
				a["contextSize"] = sz
			}
			for _, k := range []string{"agentType", "name", "model", "description"} {
				if v := tools.Short(t[k], 120); v != "" {
					a[k] = v
				}
			}
			agents = append(agents, a)
		}
		if sid == "" {
			return 1
		}
		if c == nil || c.Token == "" {
			return 1
		}
		eventBody, _ = json.Marshal(map[string]any{
			"type":      "agent_status",
			"sessionId": sid,
			"agents":    agents,
		})
	} else {
		model, _ := d["model"].(map[string]any)
		cost, _ := d["cost"].(map[string]any)
		ctxWin, _ := d["context_window"].(map[string]any)
		ws, _ := d["workspace"].(map[string]any)

		projDir := tools.Short(ws["project_dir"], 400)
		if projDir == "" {
			projDir = tools.Short(ws["current_dir"], 400)
		}
		if projDir == "" {
			projDir = tools.Short(d["cwd"], 400)
		}
		proj := tools.FolderName(projDir)

		modelName := tools.Short(model["display_name"], 120)
		if modelName == "" {
			modelName = tools.Short(model["id"], 120)
		}
		if modelName == "" {
			modelName = "Claude"
		}
		totalCost := numOrZero(cost["total_cost_usd"])
		used, hasUsed := finiteNum(ctxWin["used_percentage"])
		usedPct := 0
		if hasUsed {
			usedPct = int(math.Round(used))
		}
		defaultLine = fmt.Sprintf("%s · ctx %d%% · $%.2f", modelName, usedPct, totalCost)

		if sid != "" {
			ctxObj := map[string]any{
				"used":   used,
				"size":   nilNum(ctxWin["context_window_size"]),
				"input":  numOrZero(ctxWin["total_input_tokens"]),
				"output": numOrZero(ctxWin["total_output_tokens"]),
			}
			if !hasUsed {
				ctxObj["used"] = nil
			}
			ev := map[string]any{
				"type":          "session_status",
				"sessionId":     sid,
				"project":       proj,
				"model":         modelName,
				"modelId":       tools.Short(model["id"], 120),
				"cost":          totalCost,
				"durationMs":    numOrZero(cost["total_duration_ms"]),
				"apiDurationMs": numOrZero(cost["total_api_duration_ms"]),
				"linesAdded":    numOrZero(cost["total_lines_added"]),
				"linesRemoved":  numOrZero(cost["total_lines_removed"]),
				"context":       ctxObj,
				"exceeds200k":   d["exceeds_200k_tokens"] == true,
			}
			if rl := claudeRateLimits(d["rate_limits"]); rl != nil {
				ev["rateLimits"] = rl
			}
			eventBody, _ = json.Marshal(ev)
		}
	}

	// The subagent mod uses the exit status to decide whether to retry its snapshot.
	if subagents {
		status, _, err := c.DoSigned(http.MethodPost, "/status", eventBody, 1*time.Second)
		if err != nil || status < http.StatusOK || status >= http.StatusMultipleChoices {
			return 1
		}
		return 0
	}

	// Non-blocking POST /status: print status line immediately and fire POST in background.
	var done chan struct{}
	if c != nil && c.Token != "" && len(eventBody) > 0 {
		done = make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = c.DoSigned(http.MethodPost, "/status", eventBody, 1*time.Second)
		}()
	}

	prevFile := "statusline-prev"
	prevCmd := os.Getenv("AGENT_OFFICE_PREV_STATUSLINE")
	if prevCmd == "" && c != nil && c.HomeDir != "" {
		if b, err := os.ReadFile(filepath.Join(c.HomeDir, prevFile)); err == nil {
			prevCmd = strings.TrimSpace(string(b))
		}
	}
	if prevCmd != "" {
		cmd := exec.Command("bash", "-c", prevCmd)
		cmd.Stdin = bytes.NewReader(raw)
		if out, err := cmd.Output(); err == nil && len(bytes.TrimSpace(out)) > 0 {
			_, _ = stdout.Write(out)
			if !bytes.HasSuffix(out, []byte("\n")) {
				_, _ = fmt.Fprintln(stdout)
			}
			if done != nil {
				select {
				case <-done:
				case <-time.After(150 * time.Millisecond):
				}
			}
			return
		}
	}

	if defaultLine != "" {
		_, _ = fmt.Fprintln(stdout, defaultLine)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(150 * time.Millisecond):
		}
	}
	return 0
}

func claudeRateLimits(raw any) map[string]any {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]any{}
	for _, pair := range []struct{ src, used, reset string }{{"five_hour", "fiveHour", "fiveHourResetsAt"}, {"seven_day", "sevenDay", "sevenDayResetsAt"}} {
		w, _ := m[pair.src].(map[string]any)
		if w == nil {
			continue
		}
		if v, ok := finiteNum(w["used_percentage"]); ok && v >= 0 && v <= 100 {
			out[pair.used] = v
		}
		if v, ok := finiteNum(w["resets_at"]); ok && v >= 0 {
			out[pair.reset] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func finiteNum(v any) (float64, bool) {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func numOrZero(v any) float64 {
	f, ok := finiteNum(v)
	if !ok {
		return 0
	}
	return f
}

func nilNum(v any) any {
	if f, ok := finiteNum(v); ok {
		return f
	}
	return nil
}
