package chat

import (
	"regexp"
	"strings"
)

const minIDPrefix = 6

var (
	whitespaceRe = regexp.MustCompile(`\s+`)
	mentionRe    = regexp.MustCompile(`^@([^\s@]{1,120}?)[:,]?\s+(\S[\s\S]*)$`)
)

// MentionTarget is the minimal session view needed for @mention resolution.
type MentionTarget struct {
	ID           string
	State        string
	Client       string
	Origin       string
	Hooked       bool
	MainState    string
	LastStatus   string
	Controllable bool
	RegistryName string
	Title        string
	Project      string
}

// ParsedMention holds the target slug and prompt body extracted from `@name body`.
type ParsedMention struct {
	Name string
	Body string
}

// MentionResolution is the outcome of ResolveMention.
type MentionResolution struct {
	Session   *MentionTarget
	Ambiguous []*MentionTarget
}

// MentionSlug normalizes a name into a mention slug: trimmed, lowercase, whitespace -> '-'.
func MentionSlug(value string) string {
	s := strings.TrimSpace(strings.ToLower(value))
	if s == "" {
		return ""
	}
	return whitespaceRe.ReplaceAllString(s, "-")
}

// SupportsPromptQueue reports whether chat @mentions and prompt queuing are supported for client.
func SupportsPromptQueue(client string) bool {
	return client == "" || client == "codex" || client == "antigravity"
}

// MentionName returns the chat @-autocomplete name for a session that supports prompt queuing,
// or "" for unsupported AI tools.
func MentionName(s MentionTarget) string {
	if !SupportsPromptQueue(s.Client) {
		return ""
	}
	candidate := s.RegistryName
	if candidate == "" {
		candidate = s.Title
	}
	if candidate == "" {
		candidate = s.Project
	}
	if candidate == "" {
		rawID := s.ID
		if s.Origin != "" {
			rawID = strings.TrimPrefix(rawID, s.Origin+"/")
		}
		if len(rawID) > 8 {
			candidate = rawID[:8]
		} else {
			candidate = rawID
		}
	}
	slug := MentionSlug(candidate)
	if slug == "" {
		return ""
	}
	if s.Origin != "" {
		if orig := MentionSlug(s.Origin); orig != "" {
			return orig + "/" + slug
		}
	}
	return slug
}

// ParseMention parses a chat line starting with `@<session> <prompt>`.
func ParseMention(text string) *ParsedMention {
	m := mentionRe.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return nil
	}
	body := strings.TrimSpace(m[2])
	if body == "" {
		return nil
	}
	return &ParsedMention{
		Name: MentionSlug(m[1]),
		Body: body,
	}
}

// ResolveMention resolves a mention slug against live sessions in order:
// 1. RegistryName or Title
// 2. Project
// 3. Session ID prefix (>= 6 chars)
// Client sessions (Origin != "") match ONLY "@<origin>/<name>"; plain "@<name>" matches only Origin == "".
func ResolveMention(sessions []MentionTarget, name string) *MentionResolution {
	if name == "" {
		return nil
	}
	wantOrigin := ""
	target := name
	if orig, rest, hasSlash := strings.Cut(name, "/"); hasSlash {
		if orig == "" || rest == "" {
			return nil
		}
		wantOrigin = orig
		target = rest
	}

	var live []*MentionTarget
	for i := range sessions {
		s := &sessions[i]
		if s.State != "ended" && SupportsPromptQueue(s.Client) && MentionSlug(s.Origin) == wantOrigin {
			live = append(live, s)
		}
	}

	tiers := []func(*MentionTarget) bool{
		func(s *MentionTarget) bool {
			return MentionSlug(s.RegistryName) == target || MentionSlug(s.Title) == target
		},
		func(s *MentionTarget) bool {
			return MentionSlug(s.Project) == target
		},
		func(s *MentionTarget) bool {
			if len(target) < minIDPrefix {
				return false
			}
			rawID := s.ID
			if s.Origin != "" {
				rawID = strings.TrimPrefix(rawID, s.Origin+"/")
			}
			return strings.HasPrefix(strings.ToLower(rawID), target)
		},
	}

	for _, match := range tiers {
		var hits []*MentionTarget
		for _, s := range live {
			if match(s) {
				hits = append(hits, s)
			}
		}
		if len(hits) == 1 {
			return &MentionResolution{Session: hits[0]}
		}
		if len(hits) > 1 {
			return &MentionResolution{Ambiguous: hits}
		}
	}
	return nil
}
