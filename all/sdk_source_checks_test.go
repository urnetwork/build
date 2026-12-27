// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"strings"
	"testing"
)

// Stands in for go in the sdk checkout: it accepts only the three checks' own
// commands, with GOWORK off and no GOFLAGS, and records each. STALE names the
// checks that find a fault, SILENT those that run no test, and BROKEN those
// that do not compile.
const sdkSourceChecksSetup = `
mkdir -p "$BUILD_HOME/sdk"
export GOWORK=/elsewhere/go.work GOFLAGS=-mod=mod
builder_message() { echo -n "message: $1\n"; }
go() {
    local check pass stale
    case "$*" in
        "-C cgo test -count=1 -timeout 10m -v -run ^TestGeneratedArtifactsMatchCurrentSDKSurface\$ ./gen")
            check=c
            pass='--- PASS: TestGeneratedArtifactsMatchCurrentSDKSurface (2.00s)'
            stale='    currentness_test.go:57: coverage_report.txt is stale: tracked sha256 1, freshly generated sha256 2' ;;
        "-C packaging run . check-generated")
            check=bindings
            stale='SDK packaging: generated bindings stale or unreadable: python/_raw.py, rust/raw.rs' ;;
        "-C build test -count=1 -timeout 10m -v -run ^TestMobileApiAvoidsAliasesGobindMishandles\$ ./cmd/mobileexports")
            check=mobile
            pass='--- PASS: TestMobileApiAvoidsAliasesGobindMishandles (2.00s)'
            stale='device_stats.go:134: field Stats.Bytes has alias type ByteCount, whose Java equals would compare a primitive with null; declare it int64' ;;
        "-C build list -deps -tags sdk_mobile_bind github.com/urnetwork/sdk" | "-C build list -deps -tags sdk_mobile_bind,ios_extension github.com/urnetwork/sdk")
            check="modules:$GOOS/$GOARCH:$CGO_ENABLED:$6" ;;
        *) record_component_step "unexpected-go:$*"; return 41 ;;
    esac
    if [[ "$PWD" != "$BUILD_HOME/sdk" || "$GOWORK" != off || -n "$GOFLAGS" ]]; then
        record_component_step "unexpected-environment:$check"
        return 41
    fi
    record_component_step "$check"
    if [[ " $STALE " == *" $check "* ]]; then print -r -- "$stale"; return 1; fi
    if [[ " $BROKEN " == *" $check "* ]]; then print -r -- "a.go:1: undefined: x"; return 2; fi
    if [[ " $SILENT " == *" $check "* ]]; then print -r -- "testing: warning: no tests to run"; return 0; fi
    if [[ -n "$pass" ]]; then print -r -- "$pass"; fi
}
`

// The mobile API test loads the sdk with GOPROXY=off, so the modules of its
// three views come first.
const sdkSourceChecksEvents = "c\nbindings\n" +
	"modules:android/arm64:0:sdk_mobile_bind\n" +
	"modules:ios/arm64:0:sdk_mobile_bind\n" +
	"modules:ios/arm64:0:sdk_mobile_bind,ios_extension\n" +
	"mobile\n"

func sdkSourceChecksSource(t *testing.T) string {
	t.Helper()
	return componentRegion(t, "# The sdk's generated files and mobile API", "# Gradle and deployment guard")
}

// Current files and a mobile API that gobind can bind let the release go on,
// with one message.
func TestSDKSourceChecksPass(t *testing.T) {
	result := runComponent(t, sdkSourceChecksSource(t), sdkSourceChecksSetup)
	if result.exitCode != 0 || result.events != sdkSourceChecksEvents+"release-continued\n" {
		t.Fatalf("%+v", result)
	}
	if strings.Count(result.output, "message: ") != 1 ||
		!strings.Contains(result.output, "message: sdk source checks passed: C interface ") {
		t.Fatalf("output:\n%s", result.output)
	}
}

// A C interface older than the sdk, an alias type in the mobile API, a check that
// does not compile and a test that no longer runs each stop the release, after
// all three have reported, with the file or declaration and its repair.
func TestSDKSourceCheckFailureStopsTheReleaseAfterAllThree(t *testing.T) {
	const (
		cRepair      = "message: error: sdk C interface: older than the sdk. In the sdk run `make -C cgo generate`, then `go -C packaging run . generate`, and commit both.\n    currentness_test.go:57: coverage_report.txt is stale: "
		mobileRepair = "message: error: sdk mobile API: gobind does not handle an alias type here. Declare the basic type in the sdk instead.\ndevice_stats.go:134: field Stats.Bytes has alias type ByteCount, "
	)
	for _, test := range []struct {
		environment string
		messages    []string
		failed      string
	}{
		{"STALE=c", []string{cRepair}, "C interface"},
		{"STALE=mobile", []string{mobileRepair}, "mobile API"},
		{"STALE=c bindings mobile", []string{cRepair, sdkBindingsWarning, mobileRepair}, "C interface, mobile API"},
		{"SILENT=c", []string{"message: error: sdk C interface: the check failed or did not run (exit 0); see the build log\n"}, "C interface"},
		{"SILENT=mobile", []string{"message: error: sdk mobile API: the check failed or did not run (exit 0); see the build log\n"}, "mobile API"},
		{"BROKEN=mobile", []string{"message: error: sdk mobile API: the check failed or did not run (exit 2); see the build log\n"}, "mobile API"},
	} {
		result := runComponent(t, sdkSourceChecksSource(t), sdkSourceChecksSetup, test.environment)
		if result.exitCode != 1 || result.events != sdkSourceChecksEvents {
			t.Errorf("%s: %+v", test.environment, result)
		}
		for _, message := range append(test.messages, "message: error(1): sdk source checks: "+test.failed+"\n") {
			if !strings.Contains(result.output, message) {
				t.Errorf("%s: output does not have %q:\n%s", test.environment, message, result.output)
			}
		}
	}
}

const sdkBindingsWarning = "message: warning: sdk package bindings: older than the C header. The build goes on without this release's Python, Java, C#, Rust and Ruby packages. In the sdk run `go -C packaging run . generate` and commit the files.\nSDK packaging: generated bindings stale or unreadable: python/_raw.py, rust/raw.rs\n"

// Stale package bindings cost a release the packages of five languages, which can
// be made later. They are a warning with the files and the repair, and the
// release goes on. So does one whose bindings could not be checked.
func TestSDKSourceCheckWarnsOfStaleBindings(t *testing.T) {
	for environment, warning := range map[string]string{
		"STALE=bindings":  sdkBindingsWarning,
		"BROKEN=bindings": "message: warning: sdk package bindings: the check failed or did not run (exit 2); see the build log\n",
	} {
		result := runComponent(t, sdkSourceChecksSource(t), sdkSourceChecksSetup, environment)
		if result.exitCode != 0 || result.events != sdkSourceChecksEvents+"release-continued\n" {
			t.Errorf("%s: %+v", environment, result)
		}
		if strings.Count(result.output, "message: ") != 2 || !strings.Contains(result.output, warning) ||
			!strings.Contains(result.output, "message: sdk source checks passed: C interface ") || strings.Contains(result.output, "s, package bindings ") {
			t.Errorf("%s: output:\n%s", environment, result.output)
		}
	}
}

// The checks come before the sites, the apps and the version.
func TestSDKSourceChecksRunBeforeExpensiveWork(t *testing.T) {
	componentRegion(t, "error_trap \"sdk source checks: ", "\n# Build both sites")
	componentRegion(t, "error_trap \"sdk source checks: ", "\nwarpctl stage version next release")
}
