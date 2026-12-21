// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"strings"
	"testing"
)

// The local routes copy gate runs the sdk's tools/localroutescopy over each
// app's checkout, every app before a difference stops the release, and the
// release stops before any build (the version allocation follows it:
// TestRunAllocatesReleaseVersionAfterLicenseAndTestGates).
func TestRunStopsOnALocalRoutesCopyDifference(t *testing.T) {
	source := componentRegion(t, "# local routes copy gate:", "# Dependency vulnerability gate.")
	// the stand-in tool fails for the apps FAIL_APPS names
	setup := `
go() {
    [[ "$#" == 6 && "$1 $2 $3 $4" == "-C $BUILD_HOME/sdk run ./tools/localroutescopy" ]] || return 52
    [[ "$6" == "$BUILD_HOME/$5" ]] || return 53
    record_component_step "local-routes-copy-$5"
    [[ " $FAIL_APPS " != *" $5 "* ]]
}
builder_message() { printf 'message\n' >> "$event_log"; print -r -- "$1"; }
`
	checks := "local-routes-copy-android\nlocal-routes-copy-apple\nlocal-routes-copy-windows\nlocal-routes-copy-linux\n"
	for _, c := range []struct {
		failApps string
		want     string
		wantExit int
		// in the build log when the release stops
		message string
	}{
		{failApps: "", want: checks + "release-continued\n", wantExit: 0},
		{failApps: "android", want: checks, wantExit: 1, message: "error(1): local routes copy check: android\n"},
		{failApps: "apple", want: checks, wantExit: 1, message: "error(1): local routes copy check: apple\n"},
		{failApps: "windows", want: checks, wantExit: 1, message: "error(1): local routes copy check: windows\n"},
		{failApps: "linux", want: checks, wantExit: 1, message: "error(1): local routes copy check: linux\n"},
		{failApps: "apple linux", want: checks, wantExit: 1, message: "error(1): local routes copy check: apple, linux\n"},
	} {
		result := runComponent(t, source, setup, "FAIL_APPS="+c.failApps)
		if result.exitCode != c.wantExit || strings.ReplaceAll(result.events, "message\n", "") != c.want {
			t.Errorf("failing %q: local routes copy gate = %+v, want exit %d and events %q", c.failApps, result, c.wantExit, c.want)
		}
		if c.message != "" && !strings.Contains(result.output, c.message) {
			t.Errorf("failing %q: output %q, want it to say %q", c.failApps, result.output, c.message)
		}
	}
}
