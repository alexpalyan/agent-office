package hire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRoomCaptionUsesWorklaneTitleThenFocusedPaneTitle(t *testing.T) {
	if got := roomCaption("Розподіл ролей", 4, "✳ інша панель", "/home/project/office"); got != "Розподіл ролей · office" {
		t.Fatalf("renamed worklane caption = %q", got)
	}
	if got := roomCaption("", 4, "✳ Розподіл ролей у Worklane", "/home/project/office"); got != "Розподіл ролей у Worklane · office" {
		t.Fatalf("focused pane caption = %q", got)
	}
}

func TestRoomCaptionFallsBackToWorklaneOrderAndTruncatesPaneTitle(t *testing.T) {
	if got := roomCaption("", 7, "✳ ", "/home/project"); got != "Worklane 7 · project" {
		t.Fatalf("order fallback caption = %q", got)
	}
	caption := roomCaption("", 0, "✳ "+strings.Repeat("x", 70), "/home/project")
	name := strings.SplitN(caption, " · ", 2)[0]
	if len([]rune(name)) != 60 || !strings.HasSuffix(name, "…") {
		t.Fatalf("truncated title = %q (%d runes)", name, len([]rune(name)))
	}
}

func TestWorklaneListTitleTakesPrecedence(t *testing.T) {
	var worklane worklaneEntry
	if err := json.Unmarshal([]byte(`{"id":"wl_01234567-89ab-cdef-0123-456789abcdef","title":"Renamed room","order":4}`), &worklane); err != nil {
		t.Fatal(err)
	}
	if got := roomCaption(worklane.Title, worklane.Order, "✳ Pane title", "/tmp/office"); got != "Renamed room · office" {
		t.Fatalf("renamed room = %q", got)
	}
}
