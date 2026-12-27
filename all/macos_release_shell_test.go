// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// The shell tests that read run.sh's macOS part. Nothing ran them, and they
// stayed red from the day the App Store upload moved to release-checkpoints.zsh.
func TestRunMacOSReleaseShellTests(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the profile checks need macOS")
	}
	for _, name := range []string{"macos-direct-release.test.sh", "macos-release-asset.test.sh"} {
		t.Run(name, func(t *testing.T) {
			if out, err := exec.Command("bash", filepath.Join(rolloutRoot(t), name)).CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}
