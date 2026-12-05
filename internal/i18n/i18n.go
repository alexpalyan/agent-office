package i18n

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// LanguageInfo describes an available UI/server translation catalog.
type LanguageInfo struct {
	Code         string  `json:"code"`
	Name         string  `json:"name"`
	EnglishName  string  `json:"englishName"`
	Status       *string `json:"status"`
	Completeness int     `json:"completeness"`
}

type catalog struct {
	code        string
	name        string
	englishName string
	status      *string
	flat        map[string]string
}

// Store holds loaded locale catalogs and the active language.
type Store struct {
	mu       sync.RWMutex
	catalogs map[string]*catalog
	language string // empty means "not chosen" (renders as English)
}

// NewStore loads all *.json locale files from dirFS under subDir.
func NewStore(dirFS fs.FS, subDir string) *Store {
	s := &Store{
		catalogs: make(map[string]*catalog),
	}
	entries, err := fs.ReadDir(dirFS, subDir)
	if err != nil {
		return s
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		raw, err := fs.ReadFile(dirFS, filepath.Join(subDir, e.Name()))
		if err != nil {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		meta, _ := doc["meta"].(map[string]any)
		name, _ := meta["name"].(string)
		engName, _ := meta["englishName"].(string)
		if name == "" || engName == "" {
			continue
		}
		var status *string
		if st, ok := meta["status"].(string); ok && st == "wip" {
			v := "wip"
			status = &v
		}
		code := strings.TrimSuffix(e.Name(), ".json")
		flat := make(map[string]string)
		flatten("", doc, flat)
		s.catalogs[code] = &catalog{
			code:        code,
			name:        name,
			englishName: engName,
			status:      status,
			flat:        flat,
		}
	}
	return s
}

func flatten(prefix string, obj map[string]any, out map[string]string) {
	for k, v := range obj {
		if prefix == "" && k == "meta" {
			continue
		}
		fullKey := k
		if prefix != "" {
			fullKey = prefix + "." + k
		}
		switch val := v.(type) {
		case string:
			out[fullKey] = val
		case map[string]any:
			flatten(fullKey, val, out)
		}
	}
}

// HasLanguage reports whether code is a loaded locale.
func (s *Store) HasLanguage(code string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.catalogs[code]
	return ok
}

// SetLanguage sets the active language (or empty for default English).
func (s *Store) SetLanguage(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.catalogs[code]; ok {
		s.language = code
	} else {
		s.language = ""
	}
}

// Language returns the active language code, or empty if unset.
func (s *Store) Language() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.language
}

// T translates key using the active language (falling back to English) and substitutes {var} placeholders.
func (s *Store) T(key string, vars map[string]any) string {
	s.mu.RLock()
	lang := s.language
	if lang == "" {
		lang = "en"
	}
	cat := s.catalogs[lang]
	en := s.catalogs["en"]
	s.mu.RUnlock()

	tmpl := ""
	if cat != nil {
		tmpl = cat.flat[key]
	}
	if tmpl == "" && en != nil {
		tmpl = en.flat[key]
	}
	if tmpl == "" {
		return key
	}
	for k, v := range vars {
		tmpl = strings.ReplaceAll(tmpl, "{"+k+"}", fmt.Sprintf("%v", v))
	}
	return tmpl
}

// Languages returns metadata for all loaded locales (English first, then sorted by EnglishName).
func (s *Store) Languages() []LanguageInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	en := s.catalogs["en"]
	enTotal := 0
	if en != nil {
		enTotal = len(en.flat)
	}

	out := make([]LanguageInfo, 0, len(s.catalogs))
	for _, c := range s.catalogs {
		comp := 100
		if c.code != "en" && enTotal > 0 {
			matched := 0
			for k := range en.flat {
				if _, ok := c.flat[k]; ok {
					matched++
				}
			}
			comp = (matched * 100) / enTotal
		}
		out = append(out, LanguageInfo{
			Code:         c.code,
			Name:         c.name,
			EnglishName:  c.englishName,
			Status:       c.status,
			Completeness: comp,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Code == "en" {
			return true
		}
		if out[j].Code == "en" {
			return false
		}
		return out[i].EnglishName < out[j].EnglishName
	})
	return out
}
