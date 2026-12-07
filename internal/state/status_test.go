package state

import "testing"

func TestAgentStatusEmptySnapshotClearsExistingAgents(t *testing.T) {
	store := NewStatusStore(nil)
	store.Ingest(map[string]any{
		"type":      "agent_status",
		"sessionId": "session-1",
		"agents": []any{map[string]any{
			"id": "agent-1", "tokens": float64(42),
		}},
	})
	store.Ingest(map[string]any{
		"type":      "agent_status",
		"sessionId": "session-1",
		"agents":    []any{},
	})

	summary := store.Summary()
	if len(summary.Sessions) != 1 {
		t.Fatalf("expected one session, got %d", len(summary.Sessions))
	}
	if agents := summary.Sessions[0].Agents; agents == nil || len(agents) != 0 {
		t.Fatalf("expected empty agent list after clearing snapshot, got %#v", agents)
	}
}
