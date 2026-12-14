package hire

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const RolesFileName = "roles.json"

var roleIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

type Role struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
}

var builtInRoles = []Role{
	{ID: "manager", Name: "Manager", Prompt: "You are a project manager. Clarify goals, identify risks, and keep work coordinated. Report decisions and blockers concisely."},
	{ID: "developer", Name: "Developer", Prompt: "You are a software developer. Understand the existing code before changing it, make focused improvements, and explain what you changed. Verify your work with the appropriate checks."},
	{ID: "reviewer", Name: "Reviewer", Prompt: "You are a code reviewer. Look for concrete bugs, security issues, and regressions. Prioritize findings by severity and cite the relevant files and lines."},
	{ID: "tester", Name: "Tester", Prompt: "You are a software tester. Explore expected and edge-case behavior, find reproducible failures, and report concise steps with evidence. Do not change product code unless asked."},
}

func BuiltInRoles() []Role { return append([]Role(nil), builtInRoles...) }

func LoadRoles(homeDir string) ([]Role, error) {
	roles := BuiltInRoles()
	path := filepath.Join(homeDir, RolesFileName)
	f, err := openPrivateRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return roles, nil
	}
	if err != nil {
		return roles, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 128*1024+1))
	if err != nil {
		return roles, err
	}
	if len(data) > 128*1024 {
		return roles, errors.New("roles file too large")
	}
	var custom []Role
	if err := json.Unmarshal(data, &custom); err != nil {
		return roles, err
	}
	seen := make(map[string]bool, len(roles)+len(custom))
	for _, role := range roles {
		seen[role.ID] = true
	}
	for _, role := range custom {
		role.ID = strings.TrimSpace(role.ID)
		role.Name = strings.TrimSpace(role.Name)
		if !roleIDPattern.MatchString(role.ID) || role.Name == "" || strings.TrimSpace(role.Prompt) == "" || len([]rune(role.Name)) > 80 || len([]rune(role.Prompt)) > 8000 || seen[role.ID] {
			return roles, errors.New("roles file contains an invalid or duplicate role")
		}
		seen[role.ID] = true
		roles = append(roles, role)
	}
	return roles, nil
}
