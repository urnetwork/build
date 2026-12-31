// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A clean release checkout has no warpctl binary. Gradle needs that exact
// sibling binary even when the license collector only requests dependencies.
func TestRunBootstrapsWarpctlBeforeLicenseGate(t *testing.T) {
	// Keep the actual bootstrap and license blocks; intervening site checks
	// have their own fatal-gate tests and now follow the early deploy preflight.
	source := componentRegion(t, "# Gradle and deployment guard planning", "# Build both sites") + componentRegion(t, "# license list gate:", "# android binding state gate:")
	setup := `
WARP_HOME="$BUILD_HOME/workspace"
mkdir -p "$BUILD_HOME/warp/warpctl"
release_early_preflight() { return 0; }
# The toolchain of Go apps is its own step in this region, before the licenses (go_apps_release_test.go).
go_apps_build() { return 0; }
mkdir -p "$WARP_HOME/mmm/ur.io/react"
node() {
    [[ "$PWD" == "$WARP_HOME/mmm/ur.io/react" && "$1" == scripts/stage-go-toolchain.mjs && "$#" == 2 ]] || return 57
}
timeout() {
    [[ "$1 $2" == '--kill-after=10 300' ]] || return 55
    shift 2
    "$@"
}
# The scanner itself has separate executable, two-architecture tests. This
# fixture owns the bootstrap/security/license ordering and fatal boundaries.
bash() {
    [[ "$1" == "$BUILD_HOME/all/check-bootstrap-go.sh" && "$#" == 1 ]] || return 56
    record_component_step bootstrap-security
}
python3() {
    [[ "$1" == "$BUILD_HOME/all/release-state.py" && "$2" == check-inputs && "$3" == "$WARP_HOME" ]] || return 54
}
make() {
    [[ "$PWD" == "$BUILD_HOME/warp/warpctl" ]] || return 51
    record_component_step bootstrap || return $?
    if [[ "$ARTIFACT_MODE" == complete ]]; then
        mkdir -p build/darwin/arm64
        printf '#!/bin/sh\nif [ "$*" = "ls docker-namespace" ]; then printf "bringyour\\n"; else printf "warp-version-code\\n" >> "$BUILD_HOME/events"; fi\n' > build/darwin/arm64/warpctl
        chmod +x build/darwin/arm64/warpctl
    fi
}
go() {
    [[ "$PWD" == "$BUILD_HOME/sdk" && "$#" == 6 && "$1 $2 $3" == 'run ./licenses -check' ]] || return 52
    [[ "$5" == -mmm-dir && "$6" == "$WARP_HOME/mmm" ]] || return 53
    record_component_step "license-$4" || return $?
    if [[ "$4" == android ]]; then
        "$BUILD_HOME/warp/warpctl/build/darwin/arm64/warpctl" ls version-code || return $?
    fi
}
`
	steps := []string{"bootstrap", "bootstrap-security", "license-sdk", "license-android", "warp-version-code", "license-apple", "license-web", "license-extension", "license-ur", "release-continued"}
	for _, test := range []struct {
		name, fail, artifacts string
		wantExit, stepCount   int
	}{
		{"clean checkout", "", "complete", 0, len(steps)},
		{"bootstrap failure", "bootstrap", "complete", 37, 1},
		{"bootstrap security failure", "bootstrap-security", "complete", 37, 2},
		{"bootstrap lacks binary", "", "missing", 1, 2},
		{"SDK license failure", "license-sdk", "complete", 37, 3},
		{"Android license failure", "license-android", "complete", 37, 4},
		{"Apple license failure", "license-apple", "complete", 37, 6},
		{"web license failure", "license-web", "complete", 37, 7},
		{"extension license failure", "license-extension", "complete", 37, 8},
		{"ur license failure", "license-ur", "complete", 37, 9},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := runComponent(t, source, setup, "FAIL_STEP="+test.fail, "ARTIFACT_MODE="+test.artifacts)
			if result.exitCode != test.wantExit {
				t.Fatalf("exit = %d, want %d: %+v", result.exitCode, test.wantExit, result)
			}
			events := strings.ReplaceAll(result.events, "message\n", "")
			want := strings.Join(steps[:test.stepCount], "\n") + "\n"
			if events != want {
				t.Fatalf("gate events = %q, want %q; output=%s", events, want, result.output)
			}
		})
	}
}

func TestRunAllocatesReleaseVersionAfterLicenseAndTestGates(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	last := -1
	for _, stage := range []string{
		"error_trap 'build bootstrap warpctl'",
		"error_trap 'license list check'",
		"error_trap 'android binding state scan'",
		`error_trap "local routes copy check: ${(j:, :)local_routes_copy_failed}"`,
		`builder_message "Build all test candidate passed. A version number can now be assigned."`,
		`warpctl stage version next release --message="$HOST build all"`,
		"error_trap 'build warpctl'",
	} {
		if strings.Count(source, stage) != 1 {
			t.Fatalf("expected exactly one %s", stage)
		}
		at := strings.Index(source, stage)
		if at <= last {
			t.Fatalf("release stage %s is out of order", stage)
		}
		last = at
	}
}
