package chat

import "testing"

func TestParseMention(t *testing.T) {
	p := ParseMention("@My-App: fix the test")
	if p == nil || p.Name != "my-app" || p.Body != "fix the test" {
		t.Fatalf("unexpected ParseMention: %+v", p)
	}
	if ParseMention("@onlyname") != nil || ParseMention("plain message") != nil {
		t.Fatalf("expected nil for non-mention")
	}
}

func TestMentionNameByClient(t *testing.T) {
	tests := []struct {
		name string
		in   MentionTarget
		want string
	}{
		{name: "Claude automatic registry name", in: MentionTarget{ID: "claude:session-1", RegistryName: "office-67"}, want: "claude-office-67"},
		{name: "Claude explicit client", in: MentionTarget{ID: "claude:session-1", Client: "claude", RegistryName: "team-ops-0a"}, want: "claude-team-ops-0a"},
		{name: "Claude custom registry name", in: MentionTarget{ID: "claude:session-1", RegistryName: "My Team"}, want: "my-team"},
		{name: "Claude spaced suffix is still custom", in: MentionTarget{ID: "claude:session-1", RegistryName: "office 67"}, want: "office-67"},
		{name: "Claude title stays custom", in: MentionTarget{ID: "claude:session-1", Title: "Office 67"}, want: "office-67"},
		{name: "Claude generated name", in: MentionTarget{ID: "claude:ABCDEF", Project: "Agent Office"}, want: "claude-agent-office-ab"},
		{name: "Codex native id prefix removed", in: MentionTarget{ID: "codex:AbCDef-1", Client: "codex", Project: "Agent Office"}, want: "codex-agent-office-ab"},
		{name: "agy native id prefix removed", in: MentionTarget{ID: "antigravity:A1B2C3", Client: "antigravity", Project: "Office"}, want: "agy-office-a1"},
		{name: "unsupported client", in: MentionTarget{ID: "gemini:abcdef", Client: "gemini", Project: "Office"}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MentionName(tt.in); got != tt.want {
				t.Fatalf("MentionName(%+v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestMentionNameKeepsOriginPrefix(t *testing.T) {
	target := MentionTarget{ID: "work/codex:AbCDef-1", Client: "codex", Origin: "work", Project: "Agent Office"}
	if got := MentionName(target); got != "work/codex-agent-office-ab" {
		t.Fatalf("remote mention name = %q, want work/codex-agent-office-ab", got)
	}
}

func TestResolveMentionUsesNewNameAndAliasesButNotProject(t *testing.T) {
	sessions := []MentionTarget{
		{ID: "codex:ABCDEF-1", State: "active", Client: "codex", Project: "agent-office"},
		{ID: "claude:123456", State: "active", RegistryName: "My Office"},
		{ID: "claude:654321", State: "active", RegistryName: "office-67"},
		{ID: "antigravity:abcdef", State: "active", Client: "antigravity", Project: "office"},
		{ID: "work/codex:987654", State: "active", Client: "codex", Origin: "work", Project: "agent-office"},
		{ID: "ended:abcdef", State: "ended", Client: "codex", Project: "old-office"},
	}

	for _, tc := range []struct {
		name string
		want string
	}{
		{name: "codex-agent-office-ab", want: "codex:ABCDEF-1"},
		{name: "my-office", want: "claude:123456"},
		{name: "agy-office-ab", want: "antigravity:abcdef"},
		{name: "work/codex-agent-office-98", want: "work/codex:987654"},
		{name: "claude-office-67", want: "claude:654321"},
	} {
		res := ResolveMention(sessions, tc.name)
		if res == nil || res.Session == nil || res.Session.ID != tc.want {
			t.Errorf("ResolveMention(%q) = %+v, want %s", tc.name, res, tc.want)
		}
	}
	if res := ResolveMention(sessions, "agent-office"); res != nil {
		t.Fatalf("old folder mention resolved: %+v", res)
	}
	if res := ResolveMention(sessions, "office-67"); res != nil {
		t.Fatalf("old short auto Claude name resolved: %+v", res)
	}
	if res := ResolveMention(sessions, "abcdef-"); res == nil || res.Session == nil || res.Session.ID != "codex:ABCDEF-1" {
		t.Fatalf("native ID prefix did not resolve: %+v", res)
	}
	if res := ResolveMention(sessions, "old-office"); res != nil {
		t.Fatalf("ended session resolved: %+v", res)
	}
}

func TestResolveMentionKeepsAmbiguityForDuplicateNames(t *testing.T) {
	sessions := []MentionTarget{
		{ID: "codex:abcdef-1", State: "active", Client: "codex", Project: "same", RegistryName: "custom"},
		{ID: "codex:abcdef-2", State: "active", Client: "codex", Project: "same"},
	}
	res := ResolveMention(sessions, "custom")
	if res == nil || res.Session == nil || res.Session.ID != "codex:abcdef-1" {
		t.Fatalf("custom alias did not resolve: %+v", res)
	}
	if res := ResolveMention(sessions, "codex-same-ab"); res == nil || len(res.Ambiguous) != 2 {
		t.Fatalf("duplicate generated mention should remain ambiguous: %+v", res)
	}
}
