// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"strings"
	"testing"
)

// The android binding state gate runs the sdk's tools/androidstatescan over
// the android checkout and its allowlist, and a finding stops the release
// before any build (the version allocation follows it:
// TestRunAllocatesReleaseVersionAfterLicenseAndTestGates).
func TestRunStopsOnAnAndroidBindingStateFinding(t *testing.T) {
	source := componentRegion(t, "# android binding state gate:", "# Dependency vulnerability gate.")
	setup := `
go() {
    [[ "$PWD" == "$BUILD_HOME/sdk" && "$#" == 4 && "$1 $2" == 'run ./tools/androidstatescan' ]] || return 52
    [[ "$3" == "$BUILD_HOME/android/app/app/src" && "$4" == "$BUILD_HOME/android/binding-state-allowed.txt" ]] || return 53
    record_component_step android-state-scan
}
`
	for _, c := range []struct {
		failure  string
		want     string
		wantExit int
	}{
		{"", "android-state-scan\nrelease-continued\n", 0},
		{"android-state-scan", "android-state-scan\n", 37},
	} {
		result := runComponent(t, source, setup, "FAIL_STEP="+c.failure)
		if result.exitCode != c.wantExit || strings.ReplaceAll(result.events, "message\n", "") != c.want {
			t.Errorf("failure %q: android binding state gate = %+v, want exit %d and events %q", c.failure, result, c.wantExit, c.want)
		}
	}
}
