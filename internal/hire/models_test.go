package hire

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseCodexModelsFiltersAndSortsByPriority(t *testing.T) {
	data := []byte(`{"models":[
		{"slug":"gpt-hidden","display_name":"Hidden","visibility":"hide","priority":0},
		{"slug":"gpt-later","display_name":"Later","visibility":"list","priority":9},
		{"slug":"gpt-first","display_name":"First","visibility":"list","priority":1},
		{"slug":"bad/id","display_name":"Invalid","visibility":"list","priority":0},
		{"slug":"gpt-tied","display_name":"Tied","visibility":"list","priority":1,
		 "supported_reasoning_levels":["low",{"effort":"high"}],"default_reasoning_level":"low"}
	]}`)
	got, err := parseCodexModels(data)
	if err != nil {
		t.Fatal(err)
	}
	want := []Model{
		{ID: "default", Name: "Default"},
		{ID: "gpt-first", Name: "First"},
		{ID: "gpt-tied", Name: "Tied", Efforts: []string{"default", "low", "high"}, DefaultEffort: "low"},
		{ID: "gpt-later", Name: "Later"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
}

func TestBrokenCodexCacheUsesBuiltInModels(t *testing.T) {
	if _, err := parseCodexModels([]byte(`{"models":[`)); err == nil {
		t.Fatal("malformed cache parsed successfully")
	}
	s := &Service{
		models: map[string][]Model{"codex": fallbackModels("codex")},
		deps:   Dependencies{CodexModels: func() ([]Model, error) { return nil, os.ErrInvalid }},
	}
	s.refreshCodexModels()
	if got := s.modelsFor("codex"); !reflect.DeepEqual(got, fallbackModels("codex")) {
		t.Fatalf("fallback models = %#v", got)
	}
}

func TestParseAgyModelsSkipsFetchingLineAndKeepsDefaultFirst(t *testing.T) {
	got, err := parseAgyModels("Fetching available models...\ngemini-4-neon-high\tGemini 4 Neon (High)\ngemini-4-neon-low\tGemini 4 Neon (Low)\ngemini-pro-orchestrator-neon\tOrchestrator Neon\n")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].ID != "default" || got[1].ID != "gemini-4-neon" || got[1].Name != "Gemini 4 Neon" || !reflect.DeepEqual(got[1].Efforts, []string{"low", "high"}) || got[1].DefaultEffort != "low" {
		t.Fatalf("grouped AGY model = %#v", got[1])
	}
	if got[1].VariantIDs["high"] != "gemini-4-neon-high" {
		t.Fatalf("high variant not retained: %#v", got[1].VariantIDs)
	}
	if got[2].ID != "gemini-pro-orchestrator-neon" || len(got[2].Efforts) != 0 {
		t.Fatalf("orchestrator should remain separate: %#v", got[2])
	}
	if _, err := parseAgyModels("Fetching available models...\n\n"); err == nil {
		t.Fatal("empty output accepted")
	}
}

func TestAgyModelsTimeoutAndFallback(t *testing.T) {
	program := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexec /bin/sleep 2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := readAgyModelsWithTimeout(ctx, program, time.Second); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout error = %v", err)
	}
	s := &Service{models: map[string][]Model{"agy": fallbackModels("agy")}, deps: Dependencies{Now: time.Now, AgyModels: func(context.Context) ([]Model, error) { return nil, context.DeadlineExceeded }}}
	s.refreshAgyModels()
	if got := s.modelsFor("agy"); !reflect.DeepEqual(got, []Model{{ID: "default", Name: "Default"}}) {
		t.Fatalf("agy fallback = %#v", got)
	}
}

func TestAgyModelsStayCachedForTenMinutes(t *testing.T) {
	now := time.Now()
	var calls atomic.Int32
	s := &Service{models: map[string][]Model{"agy": fallbackModels("agy")}, deps: Dependencies{
		Now: func() time.Time { return now },
		AgyModels: func(context.Context) ([]Model, error) {
			call := calls.Add(1)
			id := "model-one"
			if call > 1 {
				id = "model-two"
			}
			return []Model{{ID: "default", Name: "Default"}, {ID: id, Name: id}}, nil
		},
	}}
	s.refreshAgyModels()
	s.scheduleAgyRefresh(false)
	if calls.Load() != 1 {
		t.Fatalf("calls before expiry = %d, want 1", calls.Load())
	}
	now = now.Add(modelCacheTTL)
	s.scheduleAgyRefresh(false)
	deadline := time.Now().Add(time.Second)
	for (calls.Load() != 2 || s.modelsFor("agy")[1].ID != "model-two") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls after expiry = %d, want 2", calls.Load())
	}
}

func TestOptionsDoesNotWaitForAgyModelsAtStartup(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	service := NewService(t.TempDir(), "/bin/agent-office", 3434, Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Focus: func(context.Context) (Focus, error) {
			return Focus{WorklaneID: "wl_01234567-89ab-cdef-0123-456789abcdef", Room: "Room · project", CWD: "/tmp/project"}, nil
		},
		CodexModels: func() ([]Model, error) { return fallbackModels("codex"), nil },
		AgyModels: func(ctx context.Context) ([]Model, error) {
			close(started)
			select {
			case <-release:
				close(finished)
				return []Model{{ID: "default", Name: "Default"}, {ID: "model-one", Name: "Model One"}}, nil
			case <-ctx.Done():
				close(finished)
				return nil, ctx.Err()
			}
		},
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background model load did not start")
	}
	defer func() {
		close(release)
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Error("background model load did not finish")
		}
	}()
	options := make(chan Options, 1)
	go func() { options <- service.Options(context.Background()) }()
	select {
	case got := <-options:
		if !got.Available || got.Room != "Room · project" {
			t.Fatalf("options = %#v", got)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Options waited for the network model source")
	}
}
