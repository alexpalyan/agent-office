package claudeplugin

import "testing"

func TestFilesContainsPluginRuntimeAssets(t *testing.T) {
	for _, name := range []string{
		".claude-plugin/plugin.json",
		".claude-plugin/marketplace.json",
		"hooks/hooks.json",
		"hooks/register.ts",
	} {
		if _, err := Files.ReadFile(name); err != nil {
			t.Errorf("embedded mod file %q: %v", name, err)
		}
	}
}
