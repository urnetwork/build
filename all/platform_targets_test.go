// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"strings"
	"testing"
)

// Stands in for go test in each repository's guard: it accepts only the
// guard's own command with the opt-in set, records the repository, and
// reports two targets, or a failed target when FAIL_STEP names the
// repository, or nothing when SILENT_REPO does.
const platformTargetsSetup = `
BUILD_TEST=
mkdir -p "$BUILD_HOME/connect" "$BUILD_HOME/sdk" "$BUILD_HOME/server"
builder_message() { echo -n "message: $1\n"; }
go() {
    local repo=${PWD:t}
    if [[ "$URNETWORK_TEST_PLATFORM_TARGETS" != 1 || "$*" != "test -count=1 -timeout 0 -v -run ^TestPlatformTestPackagesCompile\$ ./internal/platformtargets" ]]; then
        record_component_step "unexpected-go:$repo"
        return 41
    fi
    record_component_step "guard:$repo"
    if [[ "$FAIL_STEP" == "guard:$repo" ]]; then
        print -r -- "    platform_test_packages_test.go:9: linux/arm64: go vet -buildtag ./... in .: exit status 1"
        print -r -- "    platform_test_packages_test.go:9: platform target linux/arm64: failed in 2s (.)"
        print -r -- "--- FAIL: TestPlatformTestPackagesCompile (2.00s)"
        return 1
    fi
    if [[ "$SILENT_REPO" == "$repo" ]]; then
        print -r -- "--- SKIP: TestPlatformTestPackagesCompile (0.00s)"
        return 0
    fi
    print -r -- "    platform_test_packages_test.go:9: platform target linux/amd64: ok in 1s (5 modules)"
    print -r -- "    platform_test_packages_test.go:9: platform target darwin/arm64: ok in 1s (5 modules)"
}
`

func platformTargetsSource(t *testing.T) string {
	t.Helper()
	return componentRegion(t, "# Cross-platform build guards", `if [ "$BUILD_TEST" ]; then`)
}

// The nightly leaves BUILD_TEST empty, and the guards still run, in all three
// repositories, with the opt-in and -count=1, and each target is reported.
func TestPlatformTargetGuardsRunWithoutBuildTestAndReportEachTarget(t *testing.T) {
	result := runComponent(t, platformTargetsSource(t), platformTargetsSetup, "SILENT_REPO=")
	want := "guard:connect\nguard:sdk\nguard:server\nrelease-continued\n"
	if result.exitCode != 0 || result.events != want {
		t.Fatalf("guards result = %+v, want exit 0 and events %q", result, want)
	}
	for _, repo := range []string{"connect", "sdk", "server"} {
		report := "message: " + repo + " builds for every platform target:\n" +
			"platform target linux/amd64: ok in 1s (5 modules)\n" +
			"platform target darwin/arm64: ok in 1s (5 modules)\n"
		if !strings.Contains(result.output, report) {
			t.Errorf("output does not report %s's targets as %q:\n%s", repo, report, result.output)
		}
	}
}

// A failed or silent guard stops the release, after every repository has
// reported, and the message names the repository and the failed target.
func TestPlatformTargetGuardFailureStopsTheReleaseAfterEveryRepository(t *testing.T) {
	cases := []struct {
		failStep   string
		silentRepo string
		repo       string
		report     string
	}{
		{failStep: "guard:connect", repo: "connect", report: "(exit 1):\nplatform target linux/arm64: failed in 2s (.)\n"},
		{failStep: "guard:sdk", repo: "sdk", report: "(exit 1):\nplatform target linux/arm64: failed in 2s (.)\n"},
		{failStep: "guard:server", repo: "server", report: "(exit 1):\nplatform target linux/arm64: failed in 2s (.)\n"},
		{silentRepo: "sdk", repo: "sdk", report: "(exit 0):\nno target reported; see the build log\n"},
	}
	for _, c := range cases {
		result := runComponent(t, platformTargetsSource(t), platformTargetsSetup, "FAIL_STEP="+c.failStep, "SILENT_REPO="+c.silentRepo)
		want := "guard:connect\nguard:sdk\nguard:server\n"
		if result.exitCode != 1 || result.events != want {
			t.Errorf("%s%s: guards result = %+v, want exit 1 and events %q", c.failStep, c.silentRepo, result, want)
			continue
		}
		message := "message: error: " + c.repo + " does not build for every platform target " + c.report
		if !strings.Contains(result.output, message) {
			t.Errorf("%s%s: output does not hold %q:\n%s", c.failStep, c.silentRepo, message, result.output)
		}
		if !strings.Contains(result.output, "message: error(1): platform target guards: "+c.repo+"\n") {
			t.Errorf("%s%s: output does not stop on %s:\n%s", c.failStep, c.silentRepo, c.repo, result.output)
		}
	}
}
