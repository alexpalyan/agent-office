package install

import (
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const CompanionLaunchAgentLabel = "com.agent-office.companion"

// CompanionPlistPath returns ~/Library/LaunchAgents/com.agent-office.companion.plist under userHome.
func CompanionPlistPath(userHome string) string {
	return filepath.Join(userHome, "Library", "LaunchAgents", CompanionLaunchAgentLabel+".plist")
}

// RenderCompanionPlist returns the launchd plist XML with KeepAlive=true.
func RenderCompanionPlist(binPath, officeHome string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString(`<dict>` + "\n")
	b.WriteString(`  <key>Label</key>` + "\n")
	b.WriteString(`  <string>` + CompanionLaunchAgentLabel + `</string>` + "\n")
	b.WriteString(`  <key>ProgramArguments</key>` + "\n")
	b.WriteString(`  <array>` + "\n")
	b.WriteString(`    <string>` + html.EscapeString(binPath) + `</string>` + "\n")
	b.WriteString(`    <string>companion</string>` + "\n")
	b.WriteString(`  </array>` + "\n")
	if officeHome != "" {
		b.WriteString(`  <key>EnvironmentVariables</key>` + "\n")
		b.WriteString(`  <dict>` + "\n")
		b.WriteString(`    <key>AGENT_OFFICE_HOME</key>` + "\n")
		b.WriteString(`    <string>` + html.EscapeString(officeHome) + `</string>` + "\n")
		b.WriteString(`  </dict>` + "\n")
	}
	b.WriteString(`  <key>RunAtLoad</key>` + "\n")
	b.WriteString(`  <true/>` + "\n")
	b.WriteString(`  <key>KeepAlive</key>` + "\n")
	b.WriteString(`  <true/>` + "\n")
	b.WriteString(`</dict>` + "\n")
	b.WriteString(`</plist>` + "\n")
	return []byte(b.String())
}

// InstallCompanionLaunchAgent atomically writes the companion LaunchAgent plist and optionally loads it.
func InstallCompanionLaunchAgent(userHome, binPath, officeHome string, load bool) (string, error) {
	if runtime.GOOS != "darwin" && load {
		return "", errors.New("LaunchAgent is only supported on macOS")
	}
	if userHome == "" {
		return "", errors.New("empty user home")
	}
	if binPath == "" {
		return "", errors.New("empty binary path")
	}
	plistPath := CompanionPlistPath(userHome)
	data := RenderCompanionPlist(binPath, officeHome)
	if err := writeAtomicMode(plistPath, data, 0o644); err != nil {
		return plistPath, err
	}
	if load && runtime.GOOS == "darwin" {
		_ = exec.Command("launchctl", "unload", plistPath).Run()
		if out, err := exec.Command("launchctl", "load", "-w", plistPath).CombinedOutput(); err != nil {
			return plistPath, fmt.Errorf("launchctl load: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	return plistPath, nil
}

// UninstallCompanionLaunchAgent unloads (if requested) and removes the companion LaunchAgent plist.
func UninstallCompanionLaunchAgent(userHome string, unload bool) (bool, error) {
	if userHome == "" {
		return false, nil
	}
	plistPath := CompanionPlistPath(userHome)
	if _, err := os.Lstat(plistPath); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if unload && runtime.GOOS == "darwin" {
		_ = exec.Command("launchctl", "unload", "-w", plistPath).Run()
	}
	if err := os.Remove(plistPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}
