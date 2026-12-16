package hire

import "errors"

var errInvalidRoleArgs = errors.New("invalid-role-args")

// validateRoleArgs allows only explicit, low-risk interactive permission
// modes for the named agent. Arguments are always separate flag/value pairs.
func validateRoleArgs(agent string, args []string) error {
	if len(args) == 0 {
		return nil
	}
	allowed := map[string]map[string]map[string]bool{
		"gemini": {"--approval-mode": {"default": true, "auto_edit": true, "plan": true}},
		"claude": {"--permission-mode": {"default": true, "acceptEdits": true, "plan": true}},
		"codex":  {"--sandbox": {"read-only": true, "workspace-write": true}},
	}
	flags, ok := allowed[agent]
	if !ok || len(args)%2 != 0 {
		return errInvalidRoleArgs
	}
	seen := make(map[string]bool, len(args)/2)
	for i := 0; i < len(args); i += 2 {
		flag, value := args[i], args[i+1]
		values, validFlag := flags[flag]
		if !validFlag || seen[flag] || values[value] != true {
			return errInvalidRoleArgs
		}
		seen[flag] = true
	}
	return nil
}
