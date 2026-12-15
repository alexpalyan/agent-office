package chat

import (
	"regexp"
	"strings"
)

const minIDPrefix = 6

var (
	whitespaceRe     = regexp.MustCompile(`\s+`)
	claudeAutoNameRe = regexp.MustCompile(`^[a-z0-9._-]+-[0-9a-f]{2}$`)
	mentionRe        = regexp.MustCompile(`^@([^\s@]{1,120}?)[:,]?\s+(\S[\s\S]*)$`)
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
	return client == "" || client == "claude" || client == "codex" || client == "antigravity"
}

// MentionName returns the chat @-autocomplete name for a session that supports prompt queuing,
// or "" for unsupported AI tools.
func MentionName(s MentionTarget) string {
	if !SupportsPromptQueue(s.Client) {
		return ""
	}
	slug := ""
	if s.Client == "" || s.Client == "claude" {
		registryName := MentionSlug(s.RegistryName)
		if registryName != "" {
			slug = registryName
			if claudeAutoNameRe.MatchString(strings.ToLower(strings.TrimSpace(s.RegistryName))) {
				slug = "claude-" + registryName
			}
		} else if title := MentionSlug(s.Title); title != "" {
			slug = title
		}
	}
	if slug == "" {
		agent := mentionAgentSlug(s.Client)
		folder := MentionSlug(s.Project)
		id := nativeMentionID(s)
		if agent == "" || folder == "" || len(id) < 2 {
			return ""
		}
		slug = agent + "-" + folder + "-" + strings.ToLower(id[:2])
	}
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

func mentionAgentSlug(client string) string {
	switch client {
	case "", "claude":
		return "claude"
	case "codex":
		return "codex"
	case "antigravity":
		return "agy"
	default:
		return ""
	}
}

func nativeMentionID(s MentionTarget) string {
	id := strings.TrimPrefix(s.ID, s.Origin+"/")
	for _, prefix := range []string{"antigravity:", "codex:", "claude:"} {
		id = strings.TrimPrefix(id, prefix)
	}
	return id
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
// 1. MentionName, RegistryName, or Title
// 2. Session ID prefix (>= 6 chars)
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
			mentionName := MentionName(*s)
			if s.Origin != "" {
				mentionName = strings.TrimPrefix(mentionName, MentionSlug(s.Origin)+"/")
			}
			return mentionName == target || mentionAliasMatches(*s, target)
		},
		func(s *MentionTarget) bool {
			if len(target) < minIDPrefix {
				return false
			}
			return strings.HasPrefix(strings.ToLower(nativeMentionID(*s)), target)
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

func mentionAliasMatches(s MentionTarget, target string) bool {
	registryName := strings.TrimSpace(s.RegistryName)
	autoClaudeName := (s.Client == "" || s.Client == "claude") && claudeAutoNameRe.MatchString(strings.ToLower(registryName))
	if registryName != "" && !autoClaudeName && MentionSlug(registryName) == target {
		return true
	}
	return strings.TrimSpace(s.Title) != "" && MentionSlug(s.Title) == target
}
