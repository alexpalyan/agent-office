package hire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	agyModelsTimeout     = 10 * time.Second
	agyWaitDelay         = time.Second
	agyWaitMargin        = 250 * time.Millisecond
	agyModelsWaitTimeout = agyModelsTimeout + agyWaitDelay + agyWaitMargin
	modelCacheTTL        = 10 * time.Minute
	agyRetryDelay        = 30 * time.Second
)

var modelIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var effortPattern = regexp.MustCompile(`^[a-z]{2,16}$`)

type codexCache struct {
	Models []struct {
		Slug         string            `json:"slug"`
		DisplayName  string            `json:"display_name"`
		Visibility   string            `json:"visibility"`
		Priority     int               `json:"priority"`
		Levels       []json.RawMessage `json:"supported_reasoning_levels"`
		DefaultLevel string            `json:"default_reasoning_level"`
	} `json:"models"`
}

func readCodexModels() ([]Model, error) {
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		codexHome = filepath.Join(userHome, ".codex")
	}
	return readCodexModelsFrom(filepath.Join(codexHome, "models_cache.json"))
}

func readCodexModelsFrom(path string) ([]Model, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseCodexModels(data)
}

func parseCodexModels(data []byte) ([]Model, error) {
	var cache codexCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, fmt.Errorf("parse Codex model cache: %w", err)
	}
	if cache.Models == nil {
		return nil, errors.New("Codex model cache has no models")
	}
	type prioritized struct {
		model    Model
		priority int
		index    int
	}
	listed := make([]prioritized, 0, len(cache.Models))
	for i, item := range cache.Models {
		if item.Visibility != "list" || !modelIDRE.MatchString(item.Slug) {
			continue
		}
		name := strings.TrimSpace(item.DisplayName)
		if name == "" {
			continue
		}
		var levels []string
		for _, raw := range item.Levels {
			var level string
			if json.Unmarshal(raw, &level) != nil {
				var object struct {
					Effort string `json:"effort"`
				}
				if json.Unmarshal(raw, &object) == nil {
					level = object.Effort
				}
			}
			if effortPattern.MatchString(level) && !containsEffort(levels, level) {
				levels = append(levels, level)
			}
		}
		defaultEffort := item.DefaultLevel
		if effortPattern.MatchString(defaultEffort) && len(levels) > 0 {
			levels = append([]string{"default"}, levels...)
		} else {
			defaultEffort = ""
		}
		listed = append(listed, prioritized{model: Model{ID: item.Slug, Name: name, Efforts: levels, DefaultEffort: defaultEffort}, priority: item.Priority, index: i})
	}
	if len(listed) == 0 {
		return nil, errors.New("Codex model cache has no visible models")
	}
	sort.SliceStable(listed, func(i, j int) bool {
		if listed[i].priority != listed[j].priority {
			return listed[i].priority < listed[j].priority
		}
		return listed[i].index < listed[j].index
	})
	models := make([]Model, 0, len(listed)+1)
	models = append(models, Model{ID: "default", Name: "Default"})
	for _, item := range listed {
		models = append(models, item.model)
	}
	return dedupeModels(models), nil
}

func readAgyModels(parent context.Context, program string) ([]Model, error) {
	return readAgyModelsWithTimeout(parent, program, agyModelsTimeout)
}

func readAgyModelsWithTimeout(parent context.Context, program string, timeout time.Duration) ([]Model, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "models")
	cmd.WaitDelay = agyWaitDelay
	output, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
			return parseAgyModels(string(output))
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(parent.Err(), context.DeadlineExceeded) {
			return nil, errors.New("agy models timed out")
		}
		return nil, fmt.Errorf("run agy models: %w", err)
	}
	return parseAgyModels(string(output))
}

func parseAgyModels(output string) ([]Model, error) {
	models := []Model{{ID: "default", Name: "Default"}}
	indices := map[string]int{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || line == "Fetching available models..." {
			continue
		}
		id, name, ok := strings.Cut(line, "\t")
		id, name = strings.TrimSpace(id), strings.TrimSpace(name)
		if !ok || !modelIDRE.MatchString(id) || name == "" || id == "default" {
			continue
		}
		base, effort := splitAgyEffort(id)
		if effort == "" {
			models = append(models, Model{ID: id, Name: name})
			continue
		}
		index, found := indices[base]
		if !found {
			cleanName := strings.TrimSpace(regexp.MustCompile(`\s*\([^()]*\)\s*$`).ReplaceAllString(name, ""))
			index = len(models)
			indices[base] = index
			models = append(models, Model{ID: base, Name: cleanName, DefaultEffort: "medium", VariantIDs: map[string]string{}})
		}
		model := &models[index]
		model.Efforts = append(model.Efforts, effort)
		if model.VariantIDs == nil {
			model.VariantIDs = map[string]string{}
		}
		model.VariantIDs[effort] = id
	}
	if len(models) == 1 {
		return nil, errors.New("agy models returned no models")
	}
	for i := range models {
		if len(models[i].Efforts) == 0 {
			continue
		}
		ordered := make([]string, 0, len(models[i].Efforts))
		for _, effort := range []string{"low", "medium", "high", "xhigh"} {
			if containsEffort(models[i].Efforts, effort) {
				ordered = append(ordered, effort)
			}
		}
		models[i].Efforts = ordered
		if !containsEffort(ordered, models[i].DefaultEffort) && len(ordered) > 0 {
			models[i].DefaultEffort = ordered[0]
		}
	}
	return dedupeModels(models), nil
}

func splitAgyEffort(id string) (string, string) {
	for _, effort := range []string{"low", "medium", "high", "xhigh"} {
		suffix := "-" + effort
		if strings.HasSuffix(id, suffix) {
			return strings.TrimSuffix(id, suffix), effort
		}
	}
	return id, ""
}

func (s *Service) refreshCodexModels() {
	models, err := s.deps.CodexModels()
	if err != nil || len(models) < 2 {
		s.codexWarn.Do(func() { log.Printf("[hire] Codex model cache unavailable; using built-in models") })
		models = fallbackModels("codex")
	}
	s.modelsMu.Lock()
	s.models["codex"] = cloneModels(models)
	s.modelsMu.Unlock()
}

func (s *Service) scheduleAgyRefresh(force bool) {
	now := s.deps.Now()
	s.modelsMu.Lock()
	cooldown := modelCacheTTL
	if s.agyRefreshFailed {
		cooldown = agyRetryDelay
	}
	if s.agyRefreshing || (!force && !s.agyRefreshAt.IsZero() && now.Sub(s.agyRefreshAt) < cooldown) {
		s.modelsMu.Unlock()
		return
	}
	s.agyRefreshing = true
	s.agyRefreshDone = make(chan struct{})
	s.modelsMu.Unlock()
	go s.refreshAgyModels()
}

func (s *Service) refreshAgyModels() {
	ctx, cancel := context.WithTimeout(context.Background(), agyModelsTimeout)
	models, err := s.deps.AgyModels(ctx)
	cancel()
	if err == nil && len(models) < 2 {
		err = errors.New("agy models returned no models")
	}
	s.modelsMu.Lock()
	logFailure := false
	if err != nil {
		s.agyRefreshFailed = true
		s.agyRefreshErr = err
		if !s.agyModelsLoaded {
			s.models["agy"] = fallbackModels("agy")
		}
		if !s.agyFailureLogged {
			s.agyFailureLogged = true
			logFailure = true
		}
	} else {
		s.models["agy"] = cloneModels(models)
		s.agyModelsLoaded = true
		s.agyRefreshFailed = false
		s.agyRefreshErr = nil
		s.agyFailureLogged = false
	}
	s.agyRefreshAt = s.deps.Now()
	s.agyRefreshing = false
	if logFailure {
		log.Printf("[hire] agy models refresh failed; retaining cached models: %v", err)
	}
	if s.agyRefreshDone != nil {
		close(s.agyRefreshDone)
		s.agyRefreshDone = nil
	}
	s.modelsMu.Unlock()
}

// WaitForAgyModels waits for the refresh already scheduled by NewService.
// It returns an error only when no last-known-good list is available.
func (s *Service) WaitForAgyModels(ctx context.Context) error {
	waitCtx, cancel := context.WithTimeout(ctx, agyModelsWaitTimeout)
	defer cancel()
	s.modelsMu.RLock()
	done := s.agyRefreshDone
	refreshing := s.agyRefreshing
	s.modelsMu.RUnlock()
	if refreshing && done != nil {
		select {
		case <-done:
		case <-waitCtx.Done():
			return waitCtx.Err()
		}
	}
	s.modelsMu.RLock()
	defer s.modelsMu.RUnlock()
	if !s.agyModelsLoaded && s.agyRefreshErr != nil {
		return s.agyRefreshErr
	}
	return nil
}

func (s *Service) modelsFor(agentID string) []Model {
	s.modelsMu.RLock()
	models := cloneModels(s.models[agentID])
	s.modelsMu.RUnlock()
	if len(models) == 0 {
		return fallbackModels(agentID)
	}
	return models
}

func fallbackModels(agentID string) []Model {
	spec, ok := findSpec(agentID)
	if !ok {
		return nil
	}
	return cloneModels(spec.models)
}

func cloneModels(models []Model) []Model {
	out := append([]Model(nil), models...)
	for i := range out {
		out[i].Efforts = append([]string(nil), models[i].Efforts...)
		if models[i].VariantIDs != nil {
			out[i].VariantIDs = make(map[string]string, len(models[i].VariantIDs))
			for effort, id := range models[i].VariantIDs {
				out[i].VariantIDs[effort] = id
			}
		}
	}
	return out
}

func containsEffort(efforts []string, value string) bool {
	for _, effort := range efforts {
		if effort == value {
			return true
		}
	}
	return false
}
func findModel(models []Model, id string) (Model, bool) {
	for _, model := range models {
		if model.ID == id {
			return model, true
		}
	}
	return Model{}, false
}

func dedupeModels(models []Model) []Model {
	seen := make(map[string]bool, len(models))
	out := make([]Model, 0, len(models))
	for _, model := range models {
		if !modelIDRE.MatchString(model.ID) || strings.TrimSpace(model.Name) == "" || seen[model.ID] {
			continue
		}
		seen[model.ID] = true
		out = append(out, model)
	}
	if len(out) == 0 || out[0].ID != "default" {
		out = append([]Model{{ID: "default", Name: "Default"}}, out...)
	}
	return out
}

func containsModel(models []Model, id string) bool {
	if !modelIDRE.MatchString(id) {
		return false
	}
	for _, model := range models {
		if model.ID == id {
			return true
		}
	}
	return false
}
