package state

import "encoding/json"

// RedactForReadOnly mirrors redactForReadOnly in server/index.js:
// strips sensitive prompt, reply, command, and error details from a broadcast
// event before sending it to an untrusted WebSocket client.
func RedactForReadOnly(payload any) any {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	typ, _ := m["type"].(string)
	delete(m, "officeHired")
	switch typ {
	case "worklanes":
		return nil
	case "session_worklane":
		delete(m, "worklaneId")
	case "session_prompt", "session_thought", "session_turn_end":
		delete(m, "text")
		delete(m, "messageId")
		redactMainMap(m)
	case "chat_message":
		if msgType, _ := m["msg_type"].(string); msgType == "prompt" || msgType == "reply" || msgType == "thought" {
			return nil
		}
		redactMainMap(m)
	case "permission_request":
		if perm, ok := m["permission"].(map[string]any); ok {
			delete(perm, "detail")
			delete(perm, "suggestions")
			delete(perm, "callKey")
		}
		redactMainMap(m)
	case "signal":
		delete(m, "command")
		delete(m, "error")
		delete(m, "detail")
		redactMainMap(m)
	case "session_error":
		delete(m, "detail")
		redactMainMap(m)
	case "snapshot":
		delete(m, "uiToken")
		delete(m, "worklanes")
		if sessions, ok := m["sessions"].([]any); ok {
			for _, item := range sessions {
				if session, ok := item.(map[string]any); ok {
					delete(session, "officeHired")
					delete(session, "worklaneId")
				}
			}
		}
		redactMainMap(m)
	default:
		redactMainMap(m)
	}
	delete(m, "worklaneId")
	return m
}

func redactMainMap(m map[string]any) {
	mainMap, ok := m["main"].(map[string]any)
	if !ok {
		return
	}
	delete(mainMap, "lastPrompt")
	delete(mainMap, "lastReply")
	if errMap, ok := mainMap["error"].(map[string]any); ok {
		delete(errMap, "detail")
	}
}
