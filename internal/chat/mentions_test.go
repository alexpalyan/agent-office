package chat

import "testing"

func TestParseAndResolveMention(t *testing.T) {
	p := ParseMention("@My-App: fix the test")
	if p == nil || p.Name != "my-app" || p.Body != "fix the test" {
		t.Fatalf("unexpected ParseMention: %+v", p)
	}
	if ParseMention("@onlyname") != nil || ParseMention("plain message") != nil {
		t.Fatalf("expected nil for non-mention")
	}

	sessions := []MentionTarget{
		{ID: "111111aa-0000", State: "active", Hooked: true, RegistryName: "alpha-1", Project: "shared-proj"},
		{ID: "222222bb-0000", State: "active", Hooked: true, Title: "beta-title", Project: "shared-proj"},
		{ID: "333333cc-0000", State: "active", Hooked: true, Project: "unique-proj"},
		{ID: "444444dd-0000", State: "active", Hooked: true, Client: "codex", Project: "codex-proj"},
		{ID: "555555ee-0000", State: "ended", Hooked: true, Project: "ended-proj"},
		{ID: "666666ff-0000", State: "active", Hooked: true, Client: "gemini", Project: "gemini-proj"},
	}

	// Tier 1: registryName / title
	if r := ResolveMention(sessions, "alpha-1"); r == nil || r.Session == nil || r.Session.ID != "111111aa-0000" {
		t.Fatalf("expected alpha-1 match, got %+v", r)
	}
	if r := ResolveMention(sessions, "beta-title"); r == nil || r.Session == nil || r.Session.ID != "222222bb-0000" {
		t.Fatalf("expected beta-title match, got %+v", r)
	}

	// Tier 2: project (unique vs ambiguous)
	if r := ResolveMention(sessions, "unique-proj"); r == nil || r.Session == nil || r.Session.ID != "333333cc-0000" {
		t.Fatalf("expected unique-proj match, got %+v", r)
	}
	if r := ResolveMention(sessions, "shared-proj"); r == nil || len(r.Ambiguous) != 2 {
		t.Fatalf("expected ambiguous match for shared-proj, got %+v", r)
	}

	// Tier 3: ID prefix >= 6 chars
	if r := ResolveMention(sessions, "333333"); r == nil || r.Session == nil || r.Session.ID != "333333cc-0000" {
		t.Fatalf("expected 6-char id prefix match, got %+v", r)
	}
	if r := ResolveMention(sessions, "33333"); r != nil {
		t.Fatalf("expected 5-char id prefix to not match, got %+v", r)
	}

	// Codex sessions are supported; other AI tools (e.g. gemini) and ended sessions are excluded.
	if r := ResolveMention(sessions, "codex-proj"); r == nil || r.Session == nil || r.Session.ID != "444444dd-0000" {
		t.Fatalf("expected codex session match, got %+v", r)
	}
	if MentionName(sessions[3]) != "codex-proj" {
		t.Fatalf("expected MentionName for codex session, got %q", MentionName(sessions[3]))
	}
	if r := ResolveMention(sessions, "gemini-proj"); r != nil {
		t.Fatalf("expected gemini session to be excluded, got %+v", r)
	}
	if r := ResolveMention(sessions, "ended-proj"); r != nil {
		t.Fatalf("expected ended session to be excluded, got %+v", r)
	}
	if MentionName(sessions[5]) != "" {
		t.Fatalf("expected empty MentionName for unsupported client")
	}

	// Same project name on main user vs "work" client: @proj -> main only, @work/proj -> client only.
	sameProj := []MentionTarget{
		{ID: "main-111", State: "active", Hooked: true, Project: "shared-app"},
		{ID: "work/cli-222", State: "active", Origin: "work", Hooked: true, Project: "shared-app"},
	}
	if got := MentionName(sameProj[0]); got != "shared-app" {
		t.Fatalf("main MentionName = %q, want shared-app", got)
	}
	if got := MentionName(sameProj[1]); got != "work/shared-app" {
		t.Fatalf("client MentionName = %q, want work/shared-app", got)
	}
	if r := ResolveMention(sameProj, "shared-app"); r == nil || r.Session == nil || r.Session.ID != "main-111" {
		t.Fatalf("ResolveMention(shared-app) = %+v, want main-111", r)
	}
	if r := ResolveMention(sameProj, "work/shared-app"); r == nil || r.Session == nil || r.Session.ID != "work/cli-222" {
		t.Fatalf("ResolveMention(work/shared-app) = %+v, want work/cli-222", r)
	}
}
