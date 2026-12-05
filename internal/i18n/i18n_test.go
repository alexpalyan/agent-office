package i18n

import (
	"testing"

	"github.com/alexpalyan/agent-office/web"
)

func TestLoadEmbeddedLocales(t *testing.T) {
	store := NewStore(web.Locales, "locales")
	langs := store.Languages()
	if len(langs) < 2 {
		t.Fatalf("expected at least 2 locales, got %d", len(langs))
	}
	if langs[0].Code != "en" || langs[0].Completeness != 100 {
		t.Fatalf("expected English first with 100%% completeness, got %+v", langs[0])
	}
	if !store.HasLanguage("uk") {
		t.Fatalf("expected Ukrainian locale to be loaded")
	}

	store.SetLanguage("uk")
	if store.Language() != "uk" {
		t.Fatalf("expected language uk, got %q", store.Language())
	}
	got := store.T("ui.settings.language.complete", map[string]any{"percent": 95})
	if got == "ui.settings.language.complete" || got == "" {
		t.Fatalf("unexpected translation: %q", got)
	}
}
