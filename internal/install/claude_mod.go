package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	MinClaudeCodeVersion = "2.1.332"
	ClaudePluginID       = "agent-office@agent-office"
	ClaudeMarketplace    = "agent-office"
	ClaudePluginDirName  = "claude-plugin"
)

// CommandRunner executes a command and returns combined output.
type CommandRunner func(name string, args ...string) ([]byte, error)

var versionPattern = regexp.MustCompile(`(?:^|\s)v?(\d+)\.(\d+)\.(\d+)(?:[-+][0-9A-Za-z.-]+)?(?:\s|$)`)

// CheckClaudeVersion enforces the minimum mod API version before Claude settings
// or plugin files are changed.
func CheckClaudeVersion(claudePath string, run CommandRunner) (string, error) {
	if strings.TrimSpace(claudePath) == "" {
		return "", fmt.Errorf("Claude Code was not found; install Claude Code %s or newer, or install Agent Office v0.1.0", MinClaudeCodeVersion)
	}
	if run == nil {
		return "", errors.New("Claude Code command runner is not configured")
	}
	out, err := run(claudePath, "--version")
	if err != nil {
		return "", fmt.Errorf("failed to run %q --version: %w: %s", claudePath, err, strings.TrimSpace(string(out)))
	}
	version, err := ExtractClaudeVersion(string(out))
	if err != nil {
		return "", fmt.Errorf("could not read Claude Code version from %q", strings.TrimSpace(string(out)))
	}
	cmp, _ := CompareVersions(version, MinClaudeCodeVersion)
	if cmp < 0 {
		return version, fmt.Errorf("Claude Code %s is too old; update to %s or newer, or install Agent Office v0.1.0", version, MinClaudeCodeVersion)
	}
	return version, nil
}

// ExtractClaudeVersion accepts output such as "2.1.332 (Claude Code)".
func ExtractClaudeVersion(output string) (string, error) {
	match := versionPattern.FindStringSubmatch(strings.TrimSpace(output))
	if len(match) != 4 {
		return "", errors.New("version not found")
	}
	return match[1] + "." + match[2] + "." + match[3], nil
}

// CompareVersions compares numeric major.minor.patch versions.
func CompareVersions(a, b string) (int, error) {
	av, err := parseVersionParts(a)
	if err != nil {
		return 0, err
	}
	bv, err := parseVersionParts(b)
	if err != nil {
		return 0, err
	}
	for i := range av {
		if av[i] < bv[i] {
			return -1, nil
		}
		if av[i] > bv[i] {
			return 1, nil
		}
	}
	return 0, nil
}

func parseVersionParts(version string) ([3]int, error) {
	var parts [3]int
	match := versionPattern.FindStringSubmatch(strings.TrimSpace(version))
	if len(match) != 4 {
		return parts, fmt.Errorf("invalid version %q", version)
	}
	for i := range parts {
		var n int
		if _, err := fmt.Sscanf(match[i+1], "%d", &n); err != nil {
			return parts, fmt.Errorf("invalid version %q", version)
		}
		parts[i] = n
	}
	return parts, nil
}

// InstallClaudeMod materializes the embedded plugin marketplace and installs or
// updates its plugin with the binary path stored as plugin userConfig.
func InstallClaudeMod(officeHome, settingsPath, claudePath, binPath, version string, assets fs.FS, dryRun bool, run CommandRunner) ([]string, error) {
	pluginDir := filepath.Join(officeHome, ClaudePluginDirName)
	marketplacePath, err := filepath.Abs(pluginDir)
	if err != nil {
		return nil, err
	}
	if dryRun {
		return []string{"install Claude Code mod from " + marketplacePath}, nil
	}
	if assets == nil {
		return nil, errors.New("embedded Claude Code mod assets are unavailable")
	}
	filesChanged, err := writeClaudeModFiles(assets, pluginDir, version)
	if err != nil {
		return nil, fmt.Errorf("write Claude Code mod: %w", err)
	}
	if run == nil {
		return nil, errors.New("Claude Code command runner is not configured")
	}
	settingsBefore, err := os.ReadFile(settingsPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read Claude settings before plugin install: %w", err)
	}
	installArgs := []string{"plugin", "install", "agent-office", "--marketplace", marketplacePath,
		"--config", "binPath=" + binPath, "--scope", "user", "--json", "-y"}
	installOut, err := runClaudeCommand(run, claudePath, installArgs)
	if err != nil {
		return nil, err
	}
	updateArgs := []string{"plugin", "update", ClaudePluginID, "--scope", "user", "--json", "-y"}
	updateOut, err := runClaudeCommand(run, claudePath, updateArgs)
	if err != nil {
		return nil, err
	}
	settingsAfter, err := os.ReadFile(settingsPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read Claude settings after plugin install: %w", err)
	}
	installResult := decodePluginCommandResult(installOut)
	updateResult := decodePluginCommandResult(updateOut)
	settingsChanged := !bytes.Equal(settingsBefore, settingsAfter)
	if filesChanged || settingsChanged || strings.Contains(installResult.Message, "Successfully installed plugin") || updateResult.UpdateOutcome == "updated" {
		return []string{"installed or updated Claude Code mod (binPath configured)"}, nil
	}
	return nil, nil
}

// UninstallClaudeMod removes the plugin, its private marketplace, and embedded
// files. Existing installations are detected so repeated uninstall is harmless.
func UninstallClaudeMod(officeHome, claudePath string, dryRun bool, run CommandRunner) ([]string, error) {
	if dryRun {
		return []string{"remove Claude Code mod and its private marketplace"}, nil
	}
	var changes []string
	var failures []error
	if strings.TrimSpace(claudePath) != "" {
		if run == nil {
			failures = append(failures, errors.New("Claude Code command runner is not configured"))
		} else {
			pluginsOut, err := run(claudePath, "plugin", "list", "--json")
			if err != nil {
				failures = append(failures, fmt.Errorf("command %q failed: %w: %s", commandText(claudePath, []string{"plugin", "list", "--json"}), err, strings.TrimSpace(string(pluginsOut))))
			} else {
				var plugins []struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(pluginsOut, &plugins); err != nil {
					failures = append(failures, fmt.Errorf("parse Claude Code plugin list: %w", err))
				} else {
					for _, plugin := range plugins {
						if plugin.ID == ClaudePluginID {
							args := []string{"plugin", "uninstall", ClaudePluginID, "--scope", "user", "--json", "-y"}
							if _, err := runClaudeCommand(run, claudePath, args); err != nil {
								failures = append(failures, err)
							} else {
								changes = append(changes, "uninstalled Claude Code mod")
							}
							break
						}
					}
				}
			}
			marketPath, _ := filepath.Abs(filepath.Join(officeHome, ClaudePluginDirName))
			marketOut, err := run(claudePath, "plugin", "marketplace", "list", "--json")
			if err != nil {
				failures = append(failures, fmt.Errorf("command %q failed: %w: %s", commandText(claudePath, []string{"plugin", "marketplace", "list", "--json"}), err, strings.TrimSpace(string(marketOut))))
			} else {
				var marketplaces []struct {
					Name string `json:"name"`
					Path string `json:"path"`
				}
				if err := json.Unmarshal(marketOut, &marketplaces); err != nil {
					failures = append(failures, fmt.Errorf("parse Claude Code marketplace list: %w", err))
				} else {
					for _, marketplace := range marketplaces {
						configuredPath, _ := filepath.Abs(marketplace.Path)
						if marketplace.Name == ClaudeMarketplace && filepath.Clean(configuredPath) == filepath.Clean(marketPath) {
							args := []string{"plugin", "marketplace", "remove", ClaudeMarketplace, "--scope", "user", "--json"}
							if _, err := runClaudeCommand(run, claudePath, args); err != nil {
								failures = append(failures, err)
							} else {
								changes = append(changes, "removed private Claude Code marketplace")
							}
							break
						}
					}
				}
			}
		}
	}
	pluginDir := filepath.Join(officeHome, ClaudePluginDirName)
	_, statErr := os.Lstat(pluginDir)
	pluginDirExisted := statErr == nil
	if statErr != nil && !os.IsNotExist(statErr) {
		failures = append(failures, fmt.Errorf("inspect Claude Code mod files: %w", statErr))
	}
	if err := removeClaudeModFiles(officeHome); err != nil {
		failures = append(failures, fmt.Errorf("remove Claude Code mod files: %w", err))
	} else if pluginDirExisted {
		changes = append(changes, "removed local Claude Code mod files")
	}
	return changes, errors.Join(failures...)
}

func writeClaudeModFiles(assets fs.FS, targetDir, version string) (bool, error) {
	if err := assertNotSymlink(targetDir); err != nil {
		return false, err
	}
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		return false, err
	}
	changed := false
	for _, name := range []string{
		".claude-plugin/plugin.json",
		".claude-plugin/marketplace.json",
		"hooks/hooks.json",
		"hooks/register.ts",
	} {
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			return false, fmt.Errorf("read embedded file %s: %w", name, err)
		}
		if strings.HasSuffix(name, ".json") {
			data, err = setModVersion(data, name, version)
			if err != nil {
				return false, err
			}
		}
		dest := filepath.Join(targetDir, filepath.FromSlash(name))
		if err := assertNotSymlink(dest); err != nil {
			return false, err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return false, err
		}
		if previous, readErr := os.ReadFile(dest); readErr == nil && bytes.Equal(previous, data) {
			continue
		} else if readErr != nil && !os.IsNotExist(readErr) {
			return false, readErr
		}
		if err := writeAtomicMode(dest, data, 0o600); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

type pluginCommandResult struct {
	Message       string `json:"message"`
	UpdateOutcome string `json:"updateOutcome"`
}

func decodePluginCommandResult(data []byte) pluginCommandResult {
	var result pluginCommandResult
	_ = json.Unmarshal(data, &result)
	return result
}

func setModVersion(data []byte, name, version string) ([]byte, error) {
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse embedded %s: %w", name, err)
	}
	if name == ".claude-plugin/plugin.json" {
		document["version"] = version
	} else {
		metadata, _ := document["metadata"].(map[string]any)
		if metadata != nil {
			metadata["version"] = version
		}
		plugins, _ := document["plugins"].([]any)
		for _, item := range plugins {
			plugin, _ := item.(map[string]any)
			if plugin != nil && plugin["name"] == "agent-office" {
				plugin["version"] = version
			}
		}
	}
	updated, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", name, err)
	}
	return append(updated, '\n'), nil
}

func removeClaudeModFiles(officeHome string) error {
	pluginDir := filepath.Join(officeHome, ClaudePluginDirName)
	if err := assertNotSymlink(pluginDir); err != nil {
		return err
	}
	if err := os.RemoveAll(pluginDir); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func runClaudeCommand(run CommandRunner, claudePath string, args []string) ([]byte, error) {
	out, err := run(claudePath, args...)
	if err != nil {
		return out, fmt.Errorf("command %q failed: %w: %s", commandText(claudePath, args), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func commandText(name string, args []string) string {
	return strings.Join(append([]string{name}, args...), " ")
}
