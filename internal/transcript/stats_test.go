package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClaudeStatsCountsMessagesAndTools(t *testing.T) {
	const rows = `{"type":"user","timestamp":1000}
{"type":"assistant","timestamp":1100,"message":{"id":"one","model":"claude-fixture","usage":{"input_tokens":10,"output_tokens":3,"cache_creation_input_tokens":4,"cache_read_input_tokens":5},"content":[{"type":"tool_use","id":"t1"}]}}
not json
{"type":"assistant","timestamp":1200,"message":{"id":"one","model":"claude-fixture","usage":{"input_tokens":10,"output_tokens":6,"cache_creation_input_tokens":4,"cache_read_input_tokens":5},"content":[{"type":"tool_use","id":"t1"},{"type":"tool_use","id":"t2"}]}}
{"type":"assistant","timestamp":1300,"message":{"id":"two","content":[{"type":"text","text":"Fixture response"}]}}
{"type":"assistant","timestamp":1400,"message":{"id":"three","model":"claude-next","usage":{"input_tokens":21,"output_tokens":1,"cache_read_input_tokens":8}}}
{"type":"system","timestamp":1900}`
	worker, err := scanClaudeStats(strings.NewReader(rows), true)
	if err != nil || worker.Tokens == nil || *worker.Tokens != 55 ||
		worker.ToolUses == nil || *worker.ToolUses != 2 ||
		worker.FirstAt == nil || *worker.FirstAt != 1000 || worker.LastAt == nil || *worker.LastAt != 1900 ||
		worker.Model != "claude-next" {
		t.Fatalf("worker stats = %+v, error = %v", worker, err)
	}
	main, err := scanClaudeStats(strings.NewReader(rows), false)
	if err != nil || main.ContextTokens == nil || *main.ContextTokens != 29 || main.Tokens != nil {
		t.Fatalf("main stats = %+v, error = %v", main, err)
	}
	missing, err := scanClaudeStats(strings.NewReader(rows+`
{"type":"assistant","message":{"id":"missing"}}`), false)
	if err != nil || missing.ContextTokens != nil {
		t.Fatalf("main without latest usage = %+v, error = %v", missing, err)
	}
}

func TestClaudeStatsCacheTracksFileChangesAndKeepsTextPrivate(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "fixture.jsonl")
	stamp := time.Now().Add(-time.Minute)
	const original = `{"type":"assistant","message":{"id":"one","usage":{"input_tokens":10},"content":[{"type":"text","text":"Fixture response"}]}}`
	write := func(content string, modified time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	write(original, stamp)
	var cache ClaudeStatsCache
	check := func(want int64, withText bool) {
		t.Helper()
		stats, entries, found := cache.Read(path, []string{root}, true, withText)
		if !found || stats.Tokens == nil || *stats.Tokens != want {
			t.Fatalf("found = %v, stats = %+v, want %d tokens", found, stats, want)
		}
		if withText && (len(entries) != 1 || entries[0].Text != "Fixture response") {
			t.Fatalf("entries = %+v", entries)
		}
		if !withText && entries != nil {
			t.Fatal("returned transcript text without permission")
		}
	}
	check(10, true)
	// A same-size rewrite with the same stamp should reuse the cached snapshot.
	changed := strings.Replace(original, ":10", ":20", 1)
	write(changed, stamp)
	check(10, false)
	write(changed, stamp.Add(time.Second))
	check(20, false)
	write(changed+"\n"+`{"type":"assistant","message":{"usage":{"output_tokens":3}}}`, stamp.Add(time.Second))
	check(23, true)

	if _, _, found := cache.Read(path, []string{t.TempDir()}, true, true); found {
		t.Fatal("cached transcript was returned outside the allowed roots")
	}
}
