package allbuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Checks the descriptions and tags consumed by the package builders and saved in the channel fixtures.
func TestUrPackageMetadataNamesSidecar(t *testing.T) {
	const description = "Command-line client and git remote helper for the URnetwork sidecar"
	brewCopy := []string{"  desc \"" + description + "\""}
	wingetCopy := []string{
		"ShortDescription: " + description + ".",
		"Tags:\n  - git\n  - sidecar\nManifestType: defaultLocale",
	}
	linuxCopy := []string{`description: |
  ur, the URnetwork sidecar
  The command line for the URnetwork sidecar includes its daemon, its MCP
  server for agent harnesses, and git-remote-ur for ur:// remotes.`}

	root := rolloutRoot(t)
	goldens := channelGoldenDir(t)
	files := []struct {
		path    string
		entries []string
	}{
		{path: filepath.Join(root, "ur/homebrew/ur.cask.rb.tmpl"), entries: brewCopy},
		{path: filepath.Join(root, "ur/homebrew/ur.formula.rb.tmpl"), entries: brewCopy},
		{path: filepath.Join(root, "ur/winget/ur.locale.yaml.tmpl"), entries: wingetCopy},
		{path: filepath.Join(root, "ur/nfpm.yaml"), entries: linuxCopy},
		{path: filepath.Join(goldens, filepath.FromSlash(channelPath("cask"))), entries: brewCopy},
		{path: filepath.Join(goldens, filepath.FromSlash(channelPath("formula"))), entries: brewCopy},
		{path: filepath.Join(goldens, filepath.FromSlash(channelPath("locale"))), entries: wingetCopy},
	}
	for _, file := range files {
		data, err := os.ReadFile(file.path)
		if err != nil {
			t.Error(err)
			continue
		}
		metadata := "\n" + string(data)
		for _, entry := range file.entries {
			if !strings.Contains(metadata, "\n"+entry+"\n") {
				t.Errorf("%s is missing the expected metadata %q", file.path, entry)
			}
		}
	}
}
