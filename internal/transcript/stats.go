package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
)

// ClaudeStats contains only metadata from a local Claude transcript.
type ClaudeStats struct {
	Tokens        *int64
	ContextTokens *int64
	ToolUses      *int64
	FirstAt       *int64
	LastAt        *int64
	Model         string
}

// ClaudeStatsCache stores one transcript snapshot for a session or worker.
// Main sessions only need the recent context. Workers need totals from the whole file.
type ClaudeStatsCache struct {
	mu      sync.Mutex
	path    string
	info    os.FileInfo
	stats   ClaudeStats
	entries []Entry
}

func (c *ClaudeStatsCache) Read(path string, roots []string, worker, withText bool) (ClaudeStats, []Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if path == "" || !strings.HasSuffix(path, ".jsonl") || !isUnderAnyRoot(path, roots) {
		return ClaudeStats{}, nil, false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ClaudeStats{}, nil, false
	}
	same := c.info != nil && c.path == path && os.SameFile(c.info, info) &&
		c.info.Size() == info.Size() && c.info.ModTime().Equal(info.ModTime())
	if same && (!withText || c.entries != nil) {
		if !withText {
			return c.stats, nil, true
		}
		return c.stats, c.entries, true
	}

	file, err := os.Open(path)
	if err != nil {
		return ClaudeStats{}, nil, false
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return ClaudeStats{}, nil, false
	}
	info = opened
	var tail []byte
	if !worker || withText {
		tail, err = readTail(file, info.Size(), TailBytes)
		if err != nil {
			return ClaudeStats{}, nil, false
		}
	}
	stats := c.stats
	if !same || c.info.Size() != info.Size() || !c.info.ModTime().Equal(info.ModTime()) {
		var input io.Reader = bytes.NewReader(tail)
		if worker {
			input = io.NewSectionReader(file, 0, info.Size())
		}
		stats, err = scanClaudeStats(input, worker)
		if err != nil {
			return ClaudeStats{}, nil, false
		}
	}
	var entries []Entry
	if withText {
		entries = visibleEntries(scanClaude(string(tail)), DefaultMaxEntries)
		if entries == nil {
			entries = []Entry{}
		}
	}
	c.path, c.info, c.stats, c.entries = path, info, stats, entries
	return stats, entries, true
}

type claudeUsage struct {
	Input         *int64 `json:"input_tokens"`
	Output        *int64 `json:"output_tokens"`
	CacheCreation *int64 `json:"cache_creation_input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
}

func tokenSum(values ...*int64) *int64 {
	var sum int64
	var present bool
	for _, v := range values {
		if v != nil && *v >= 0 {
			sum += *v
			present = true
		}
	}
	if !present {
		return nil
	}
	return &sum
}

func scanClaudeStats(input io.Reader, worker bool) (ClaudeStats, error) {
	var stats ClaudeStats
	reader := bufio.NewReader(input)
	// Claude can write several content blocks as separate rows with the same message ID.
	messageTokens := make(map[string]int64)
	toolIDs := make(map[string]bool)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return ClaudeStats{}, err
		}
		var row struct {
			Type      string `json:"type"`
			Timestamp any    `json:"timestamp"`
			Message   struct {
				ID      string      `json:"id"`
				Model   string      `json:"model"`
				Usage   claudeUsage `json:"usage"`
				Content []struct {
					Type string `json:"type"`
					ID   string `json:"id"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) == nil {
			if worker {
				if at := parseTime(row.Timestamp); at != nil {
					if stats.FirstAt == nil {
						stats.FirstAt = at
					} else {
						stats.LastAt = at
					}
				}
			}
			msg := row.Message
			if row.Type == "assistant" && msg.Model != "<synthetic>" {
				if msg.Model != "" {
					stats.Model = clampLine(msg.Model, 80)
				}
				u := msg.Usage
				if !worker {
					stats.ContextTokens = tokenSum(u.Input, u.CacheCreation, u.CacheRead)
				} else {
					if total := tokenSum(u.Input, u.Output, u.CacheCreation, u.CacheRead); total != nil {
						previous := int64(0)
						if msg.ID != "" {
							previous = messageTokens[msg.ID]
							messageTokens[msg.ID] = *total
						}
						if stats.Tokens == nil {
							stats.Tokens = new(int64)
						}
						*stats.Tokens += *total - previous
					}
					if msg.Content != nil && stats.ToolUses == nil {
						stats.ToolUses = new(int64)
					}
					for _, block := range msg.Content {
						if block.Type == "tool_use" && (block.ID == "" || !toolIDs[block.ID]) {
							(*stats.ToolUses)++
							if block.ID != "" {
								toolIDs[block.ID] = true
							}
						}
					}
				}
			}
		}
		if err == io.EOF {
			return stats, nil
		}
	}
}
