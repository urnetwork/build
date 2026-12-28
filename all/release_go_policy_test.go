// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// A release cannot silently select an older compiler for Windows or for the
// controller's nested modules while the host and F-Droid require Go 1.27.5.
//
// The Windows image's pin, held at 1.27.4 until the sdk needed 1.27.5 too, is
// the host's again: the image's provisioning receipt covers provision.ps1, so
// an image made with the old pin needs windows/setup.sh --ensure on the builder
// first, and a stale receipt stops the release at its Windows preflight.
func TestReleaseGoPolicyConsistentAcrossPlatforms(t *testing.T) {
	const hostGo = "1.27.5"
	root := rolloutRoot(t)
	for _, contract := range []struct {
		path    string
		pattern string
		version string
	}{
		{"run.sh", `"\$\(go version\)" != "go version go([0-9.]+) "\*`, hostGo},
		{"windows/packer/scripts/provision.ps1", `(?m)^\$goVersion = "([0-9.]+)"$`, hostGo},
		{"go.mod", `(?m)^go ([0-9.]+)$`, hostGo},
		{"windows/go.mod", `(?m)^go ([0-9.]+)$`, hostGo},
		{"acceptance/go.mod", `(?m)^go ([0-9.]+)$`, hostGo},
	} {
		t.Run(contract.path, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(root, contract.path))
			if err != nil {
				t.Fatal(err)
			}
			matches := regexp.MustCompile(contract.pattern).FindAllSubmatch(data, -1)
			if len(matches) != 1 || string(matches[0][1]) != contract.version {
				t.Fatalf("release Go contract = %q, want exactly one Go %s pin", matches, contract.version)
			}
		})
	}
}
