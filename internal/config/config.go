package config

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	DefaultPort    = 3334
	DefaultUIPort  = 3333
	DefaultHost    = "127.0.0.1"
	ConfigFileName = "office.config.json"
)

// Version is overridden at release build time via -ldflags "-X github.com/alexpalyan/agent-office/internal/config.Version=...".
var Version = "1.3.0-go"

// Boss represents the boss character configuration.
type Boss struct {
	Name   string `json:"name"`
	Sprite string `json:"sprite"`
	Color  string `json:"color"`
	Emoji  string `json:"emoji"`
}

// DefaultBoss returns the default boss configuration.
func DefaultBoss() Boss {
	return Boss{
		Name:   "Boss",
		Sprite: "Me-1",
		Color:  "#ff4444",
		Emoji:  "👑",
	}
}

// Runtime holds resolved server configuration.
type Runtime struct {
	Host      string
	Port      int
	UIPort    int
	HomeDir   string
	ConfigDir string
}

// LoadRuntime reads environment variables with safe fallbacks.
func LoadRuntime() Runtime {
	home := os.Getenv("AGENT_OFFICE_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err == nil {
			home = filepath.Join(userHome, ".agent-office")
		}
	}

	cfgDir := os.Getenv("AGENT_OFFICE_CONFIG_DIR")
	if cfgDir == "" {
		cwd, err := os.Getwd()
		if err == nil {
			cfgDir = cwd
		}
	}

	return Runtime{
		Host:      readHost(os.Getenv("AGENT_OFFICE_HOST")),
		Port:      readPort("AGENT_OFFICE_PORT", DefaultPort),
		UIPort:    readPort("AGENT_OFFICE_UI_PORT", DefaultUIPort),
		HomeDir:   home,
		ConfigDir: cfgDir,
	}
}

func readPort(envName string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(envName))
	if raw == "" {
		return fallback
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		log.Printf("[config] %s=%q is not a port (1-65535); using %d", envName, raw, fallback)
		return fallback
	}
	return port
}

func readHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultHost
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]"))
	if host == "127.0.0.1" || host == "localhost" {
		return DefaultHost
	}
	log.Printf("[config] AGENT_OFFICE_HOST=%q refused: binding %s (loopback only)", raw, DefaultHost)
	return DefaultHost
}

type rawOfficeConfig struct {
	Boss map[string]any `json:"boss"`
}

// LoadOfficeConfig reads office.config.json from configDir, returning the boss and file path (or nil).
func LoadOfficeConfig(configDir string) (Boss, *string) {
	boss := DefaultBoss()
	if configDir == "" {
		return boss, nil
	}
	filePath := filepath.Join(configDir, ConfigFileName)
	data, err := os.ReadFile(filePath)
	if err != nil {
		return boss, nil
	}

	var parsed rawOfficeConfig
	if err := json.Unmarshal(data, &parsed); err != nil {
		log.Printf("[config] %s could not be parsed (%v); using default boss", filePath, err)
		return boss, nil
	}

	if parsed.Boss != nil {
		if v := textField(parsed.Boss["name"], 120); v != "" {
			boss.Name = v
		}
		if v := textField(parsed.Boss["sprite"], 120); v != "" {
			boss.Sprite = v
		}
		if v := textField(parsed.Boss["color"], 32); v != "" {
			boss.Color = v
		}
		if v := textField(parsed.Boss["emoji"], 16); v != "" {
			boss.Emoji = v
		}
	}

	absPath := filePath
	if p, err := filepath.Abs(filePath); err == nil {
		absPath = p
	}
	return boss, &absPath
}

func textField(val any, maxLen int) string {
	s, ok := val.(string)
	if !ok {
		return ""
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) > maxLen {
		return string(runes[:maxLen])
	}
	return fmt.Sprintf("%s", s)
}
