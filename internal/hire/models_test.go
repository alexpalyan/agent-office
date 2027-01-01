package hire

import (
	"bytes"
	"context"
	"errors"
	"log"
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

func TestParseAgyHeliumVariants(t *testing.T) {
	got, err := parseAgyModels("gemini-helium-high\tGemini Helium (High)\ngemini-helium-xhigh\tGemini Helium (Extra High)\ngemini-helium-medium\tGemini Helium (Medium)\ngemini-helium-low\tGemini Helium (Low)\n")
	if err != nil {
		t.Fatal(err)
	}
	wantEfforts := []string{"low", "medium", "high", "xhigh"}
	if len(got) != 2 || got[1].ID != "gemini-helium" || got[1].Name != "Gemini Helium" || !reflect.DeepEqual(got[1].Efforts, wantEfforts) || got[1].DefaultEffort != "medium" {
		t.Fatalf("Helium model = %#v", got)
	}
	for _, effort := range wantEfforts {
		if got[1].VariantIDs[effort] != "gemini-helium-"+effort {
			t.Fatalf("Helium variant %q = %q", effort, got[1].VariantIDs[effort])
		}
	}
}

func TestAgyModelsWaitDelayParsesOutputFromSuccessfulCommandWithInheritedStdout(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	program := filepath.Join(t.TempDir(), "agy")
	script := "#!/bin/sh\nprintf 'gemini-helium-medium\\tGemini Helium (Medium)\\n'\nsleep 2 &\nexit 0\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	models, err := readAgyModelsWithTimeout(context.Background(), program, 5*time.Second)
	if err != nil {
		t.Fatalf("readAgyModelsWithTimeout error=%v", err)
	}
	if elapsed := time.Since(started); elapsed > 1800*time.Millisecond {
		t.Fatalf("inherited stdout delayed successful result for %s", elapsed)
	}
	if len(models) != 2 || models[1].ID != "gemini-helium" {
		t.Fatalf("parsed models = %#v", models)
	}
}

func TestAgyModelsWaitDelayBoundsTimeoutWithInheritedStdout(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	program := filepath.Join(t.TempDir(), "agy")
	script := "#!/bin/sh\nsleep 2 &\nwhile :; do sleep 1; done\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err := readAgyModelsWithTimeout(context.Background(), program, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("readAgyModelsWithTimeout error=%v, want timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 1800*time.Millisecond {
		t.Fatalf("timeout waited too long for inherited stdout: %s", elapsed)
	}
}

func TestAgyModelsWaitBudgetLeavesTimeToLogTimeoutCause(t *testing.T) {
	if agyModelsWaitTimeout <= agyModelsTimeout+agyWaitDelay {
		t.Fatalf("wait timeout %s must exceed command timeout plus WaitDelay", agyModelsWaitTimeout)
	}
	previous := log.Writer()
	var output bytes.Buffer
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	service := &Service{
		models:        map[string][]Model{"agy": fallbackModels("agy")},
		agyRefreshing: true, agyRefreshDone: make(chan struct{}),
		deps: Dependencies{Now: time.Now, AgyModels: func(context.Context) ([]Model, error) { return nil, errors.New("fixture timeout cause") }},
	}
	go service.refreshAgyModels()
	if err := service.WaitForAgyModels(context.Background()); err == nil || !strings.Contains(err.Error(), "fixture timeout cause") {
		t.Fatalf("WaitForAgyModels error=%v", err)
	}
	if !strings.Contains(output.String(), "fixture timeout cause") {
		t.Fatalf("refresh cause was not logged before wait returned: %q", output.String())
	}
}

func TestHireOptionsSnapshotDoesNotMissAgyRefreshFinishingDuringLookPath(t *testing.T) {
	methods := []struct {
		name string
		call func(*Service) Options
	}{
		{name: "ListOptions", call: func(s *Service) Options { return s.ListOptions(context.Background()) }},
		{name: "ListOptionsForAgent", call: func(s *Service) Options { return s.ListOptionsForAgent(context.Background(), "agy") }},
		{name: "OptionsFor", call: func(s *Service) Options { return s.OptionsFor(context.Background(), "") }},
	}
	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			var service *Service
			updated := false
			lookPath := func(name string) (string, error) {
				if name == "agy" && !updated {
					updated = true
					service.modelsMu.Lock()
					service.models["agy"] = []Model{{ID: "default", Name: "Default"}, {ID: "new-model", Name: "New Model"}}
					service.agyRefreshing = false
					close(service.agyRefreshDone)
					service.agyRefreshDone = nil
					service.modelsMu.Unlock()
				}
				return "/bin/" + name, nil
			}
			models := make(map[string][]Model, len(agentSpecs))
			for _, spec := range agentSpecs {
				models[spec.id] = cloneModels(spec.models)
			}
			models["agy"] = []Model{{ID: "default", Name: "Default"}, {ID: "old-model", Name: "Old Model"}}
			service = &Service{
				homeDir: t.TempDir(), models: models, agyRefreshing: true, agyRefreshAt: time.Now(), agyRefreshDone: make(chan struct{}),
				deps: Dependencies{
					LookPath: lookPath, Now: time.Now,
					CodexModels: func() ([]Model, error) { return fallbackModels("codex"), nil },
					Focus: func(context.Context) (Focus, error) {
						return Focus{WorklaneID: "wl_01234567-89ab-cdef-0123-456789abcdef"}, nil
					},
				},
			}
			options := method.call(service)
			var agy Agent
			for _, agent := range options.Agents {
				if agent.ID == "agy" {
					agy = agent
					break
				}
			}
			if len(agy.Models) == 0 {
				t.Fatal("agy was not included")
			}
			hasNewModel := containsModel(agy.Models, "new-model")
			if !options.ModelsRefreshing && !hasNewModel {
				t.Fatalf("stale model list returned without refreshing flag: %#v", options)
			}
		})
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

func TestAgyRefreshFailurePreservesLastGoodAndRetriesAfterThirtySeconds(t *testing.T) {
	nowNanos := time.Now().UnixNano()
	var calls atomic.Int32
	good := []Model{{ID: "default", Name: "Default"}, {ID: "known-good", Name: "Known Good"}}
	s := &Service{
		models: map[string][]Model{"agy": cloneModels(good)}, agyModelsLoaded: true,
		deps: Dependencies{
			Now:       func() time.Time { return time.Unix(0, atomic.LoadInt64(&nowNanos)) },
			AgyModels: func(context.Context) ([]Model, error) { calls.Add(1); return nil, os.ErrInvalid },
		},
	}
	s.refreshAgyModels()
	if got := s.modelsFor("agy"); !reflect.DeepEqual(got, good) {
		t.Fatalf("last good models replaced after failure: %#v", got)
	}
	s.scheduleAgyRefresh(false)
	if calls.Load() != 1 {
		t.Fatalf("retried before cooldown: calls=%d", calls.Load())
	}
	atomic.StoreInt64(&nowNanos, time.Now().Add(agyRetryDelay).UnixNano())
	s.scheduleAgyRefresh(false)
	deadline := time.Now().Add(time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 2 {
		t.Fatalf("retry after cooldown calls=%d, want 2", calls.Load())
	}
}

func TestAgyRefreshFailureWithoutGoodListKeepsDefaultFallback(t *testing.T) {
	s := &Service{models: map[string][]Model{"agy": fallbackModels("agy")}, deps: Dependencies{
		Now: time.Now, AgyModels: func(context.Context) ([]Model, error) { return nil, os.ErrInvalid },
	}}
	s.refreshAgyModels()
	if got := s.modelsFor("agy"); !reflect.DeepEqual(got, fallbackModels("agy")) {
		t.Fatalf("fallback without prior success = %#v", got)
	}
}

func TestWaitForAgyModelsWaitsForInitialRefreshAndAllowsValidation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	service := NewService(t.TempDir(), "/bin/agent-office", 3434, Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		AgyModels: func(ctx context.Context) ([]Model, error) {
			calls.Add(1)
			close(started)
			select {
			case <-release:
				return parseAgyModels("gemini-helium-medium\tGemini Helium (Medium)\ngemini-helium-low\tGemini Helium (Low)\n")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	})
	<-started
	waited := make(chan error, 1)
	go func() { waited <- service.WaitForAgyModels(context.Background()) }()
	select {
	case err := <-waited:
		t.Fatalf("wait returned before model load completed: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(release)
	if err := <-waited; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("agy models calls=%d, want single NewService refresh", calls.Load())
	}
	_, model, _, _, err := service.validateRequest(Request{Agent: "agy", Model: "gemini-helium", Effort: "medium", Role: "developer", Task: "task"})
	if err != nil || model.ID != "gemini-helium-medium" {
		t.Fatalf("validated model=%#v err=%v", model, err)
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
		if err := service.WaitForAgyModels(context.Background()); err != nil {
			t.Errorf("wait after release: %v", err)
		}
		if got := service.Options(context.Background()); got.ModelsRefreshing {
			t.Error("modelsRefreshing stayed true after refresh completed")
		}
	}()
	options := make(chan Options, 1)
	go func() { options <- service.Options(context.Background()) }()
	select {
	case got := <-options:
		if !got.Available || got.Room != "Room · project" || !got.ModelsRefreshing {
			t.Fatalf("options = %#v", got)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Options waited for the network model source")
	}
}
