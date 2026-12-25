// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"strings"
	"testing"
)

// Stands in for go test in each repository's guard and for xcrun and go vet
// and go build in the ios checks. go accepts only the guard's own command with
// the opt-in set, or vet of ./... and build of the root package (.) with the
// ios environment xcrun's
// answers give, and records each call. The guard reports two targets, or a
// failed target when FAIL_STEP names the repository, or nothing when
// SILENT_REPO does; an ios call fails when FAIL_STEP names it, and xcrun when
// FAIL_STEP is xcrun.
const platformTargetsSetup = `
BUILD_TEST=
mkdir -p "$BUILD_HOME/connect" "$BUILD_HOME/sdk" "$BUILD_HOME/server"
builder_message() { echo -n "message: $1\n"; }
xcrun() {
    if [[ "$FAIL_STEP" == xcrun ]]; then
        return 1
    fi
    case "$*" in
        "--sdk iphoneos --show-sdk-path") print -r -- /Xcode/iPhoneOS.sdk ;;
        "--sdk iphoneos --find clang") print -r -- /Xcode/bin/clang ;;
        *) record_component_step "unexpected-xcrun:$*"; return 41 ;;
    esac
}
go() {
    local repo=${PWD:t}
    if [[ "$1" == vet || "$1" == build ]]; then
        local flags="-isysroot /Xcode/iPhoneOS.sdk -miphoneos-version-min=16.0 -arch arm64" tags=
        if [[ "$2" == -tags ]]; then
            tags=$3
        fi
        if [[ "$GOOS/$GOARCH" != ios/arm64 || "$CGO_ENABLED" != 1 || "$CC" != /Xcode/bin/clang || "$CXX" != /Xcode/bin/clang++ ||
            "$CGO_CFLAGS" != "$flags" || "$CGO_CXXFLAGS" != "$flags" || "$CGO_LDFLAGS" != "$flags" ||
            ( "$1" == vet && "${@[-1]}" != ./... ) || ( "$1" == build && "${@[-1]}" != . ) ]]; then
            record_component_step "unexpected-go:$repo:$*"
            return 41
        fi
        record_component_step "ios-$1:$repo:$tags" || return 1
        return 0
    fi
    if [[ "$URNETWORK_TEST_PLATFORM_TARGETS" != 1 ||
        "$*" != "test -count=1 -timeout 0 -v -run ^TestPlatformTestPackagesCompile\$ ./internal/platformtargets" ]]; then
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

const platformTargetsGuardEvents = "guard:connect\nguard:sdk\nguard:server\n"

const platformTargetsIosEvents = "ios-vet:connect:\nios-build:connect:\n" +
	"ios-vet:sdk:sdk_mobile_bind\nios-build:sdk:sdk_mobile_bind\n" +
	"ios-vet:sdk:sdk_mobile_bind,ios_extension\nios-build:sdk:sdk_mobile_bind,ios_extension\n"

func platformTargetsSource(t *testing.T) string {
	t.Helper()
	return componentRegion(t, "# Cross-platform build guards", `if [ "$BUILD_TEST" ]; then`)
}

// The nightly leaves BUILD_TEST empty, and the guards still run, in all three
// repositories, with the opt-in and -count=1, then the ios checks, and each
// target is reported.
func TestPlatformTargetGuardsRunWithoutBuildTestAndReportEachTarget(t *testing.T) {
	result := runComponent(t, platformTargetsSource(t), platformTargetsSetup, "SILENT_REPO=")
	want := platformTargetsGuardEvents + platformTargetsIosEvents + "release-continued\n"
	if result.exitCode != 0 || result.events != want {
		t.Fatalf("guards result = %+v, want exit 0 and events %q", result, want)
	}
	reports := []string{
		"message: connect builds for every platform target:\n" +
			"platform target linux/amd64: ok in 1s (5 modules)\n" +
			"platform target darwin/arm64: ok in 1s (5 modules)\n",
		"message: sdk builds for every platform target:\n" +
			"platform target linux/amd64: ok in 1s (5 modules)\n" +
			"platform target darwin/arm64: ok in 1s (5 modules)\n",
		"message: server builds for every platform target:\n" +
			"platform target linux/amd64: ok in 1s (5 modules)\n" +
			"platform target darwin/arm64: ok in 1s (5 modules)\n",
		"message: connect builds for ios/arm64:\nplatform target ios/arm64: ok in ",
		"message: sdk builds for ios/arm64 tags sdk_mobile_bind:\nplatform target ios/arm64 tags sdk_mobile_bind: ok in ",
		"message: sdk builds for ios/arm64 tags sdk_mobile_bind,ios_extension:\nplatform target ios/arm64 tags sdk_mobile_bind,ios_extension: ok in ",
	}
	for _, report := range reports {
		if !strings.Contains(result.output, report) {
			t.Errorf("output does not report %q:\n%s", report, result.output)
		}
	}
}

// A failed or silent guard, a failed ios vet or build, or no iphoneos SDK
// stops the release after every check has reported, and the messages name the
// repository and the failed target.
func TestPlatformTargetGuardFailureStopsTheReleaseAfterEveryRepository(t *testing.T) {
	cases := []struct {
		failStep   string
		silentRepo string
		events     string
		message    string
		failed     string
	}{
		{
			failStep: "guard:connect",
			events:   platformTargetsGuardEvents + platformTargetsIosEvents,
			message:  "error: connect does not build for every platform target (exit 1):\nplatform target linux/arm64: failed in 2s (.)\n",
			failed:   "connect",
		},
		{
			failStep: "guard:sdk",
			events:   platformTargetsGuardEvents + platformTargetsIosEvents,
			message:  "error: sdk does not build for every platform target (exit 1):\nplatform target linux/arm64: failed in 2s (.)\n",
			failed:   "sdk",
		},
		{
			failStep: "guard:server",
			events:   platformTargetsGuardEvents + platformTargetsIosEvents,
			message:  "error: server does not build for every platform target (exit 1):\nplatform target linux/arm64: failed in 2s (.)\n",
			failed:   "server",
		},
		{
			silentRepo: "sdk",
			events:     platformTargetsGuardEvents + platformTargetsIosEvents,
			message:    "error: sdk does not build for every platform target (exit 0):\nno target reported; see the build log\n",
			failed:     "sdk",
		},
		{
			failStep: "ios-build:connect:",
			events:   platformTargetsGuardEvents + platformTargetsIosEvents,
			message:  "error: connect does not build for ios/arm64 (exit 1):\nplatform target ios/arm64: failed in ",
			failed:   "connect ios/arm64",
		},
		{
			failStep: "ios-vet:sdk:sdk_mobile_bind",
			events: platformTargetsGuardEvents + "ios-vet:connect:\nios-build:connect:\n" +
				"ios-vet:sdk:sdk_mobile_bind\n" +
				"ios-vet:sdk:sdk_mobile_bind,ios_extension\nios-build:sdk:sdk_mobile_bind,ios_extension\n",
			message: "error: sdk does not build for ios/arm64 tags sdk_mobile_bind (exit 1):\nplatform target ios/arm64 tags sdk_mobile_bind: failed in ",
			failed:  "sdk ios/arm64 tags sdk_mobile_bind",
		},
		{
			failStep: "ios-build:sdk:sdk_mobile_bind,ios_extension",
			events:   platformTargetsGuardEvents + platformTargetsIosEvents,
			message:  "error: sdk does not build for ios/arm64 tags sdk_mobile_bind,ios_extension (exit 1):\nplatform target ios/arm64 tags sdk_mobile_bind,ios_extension: failed in ",
			failed:   "sdk ios/arm64 tags sdk_mobile_bind,ios_extension",
		},
		{
			failStep: "xcrun",
			events:   platformTargetsGuardEvents,
			message:  "error: xcrun gives no iphoneos SDK or clang, so connect and sdk are not built for ios/arm64\n",
			failed:   "ios/arm64",
		},
	}
	for _, c := range cases {
		result := runComponent(t, platformTargetsSource(t), platformTargetsSetup, "FAIL_STEP="+c.failStep, "SILENT_REPO="+c.silentRepo)
		if result.exitCode != 1 || result.events != c.events {
			t.Errorf("%s%s: result = %+v, want exit 1 and events %q", c.failStep, c.silentRepo, result, c.events)
			continue
		}
		if !strings.Contains(result.output, "message: "+c.message) {
			t.Errorf("%s%s: output does not hold %q:\n%s", c.failStep, c.silentRepo, c.message, result.output)
		}
		if !strings.Contains(result.output, "message: error(1): platform target guards: "+c.failed+"\n") {
			t.Errorf("%s%s: output does not stop on %s:\n%s", c.failStep, c.silentRepo, c.failed, result.output)
		}
	}
}

// Two failed checks are both named when the release stops.
func TestPlatformTargetGuardFailuresAreAllNamed(t *testing.T) {
	result := runComponent(t, platformTargetsSource(t), platformTargetsSetup, "FAIL_STEP=guard:server", "SILENT_REPO=connect")
	if result.exitCode != 1 || !strings.Contains(result.output, "message: error(1): platform target guards: connect, server\n") {
		t.Fatalf("result = %+v, want exit 1 naming connect and server", result)
	}
}
