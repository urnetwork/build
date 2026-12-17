// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// ur.xyz's checks run in web and ur.io's in the mmm service; either failing
// stops the release before any app or service work.
func TestRunWebAndMmmChecksFailBeforeReleaseWork(t *testing.T) {
	source := componentRegion(t, `builder_message "checking web builds`, "# license list gate:")
	setup := `
mkdir -p "$BUILD_HOME/web/web" "$WARP_HOME/mmm/mmm"
python3() { return 0; } # Gate evidence storage is covered by real entrypoint fixtures.
git() {
    [[ "$*" == "-C $WARP_HOME/mmm rev-parse HEAD" ]] || return 54
    print -r -- checked-mmm-commit
}
make() {
    [[ "$*" == check && "$URNETWORK_ROOT" == "$BUILD_HOME" ]] || return 52
    case "$PWD" in
        "$BUILD_HOME/web/web") record_component_step web-checks ;;
        "$WARP_HOME/mmm/mmm") record_component_step mmm-checks ;;
        *) return 51 ;;
    esac
}
`
	for _, testCase := range []struct {
		failure  string
		want     string
		wantExit int
	}{
		{"", "web-checks\nmmm-checks\nrelease-continued\n", 0},
		{"web-checks", "web-checks\n", 37},
		{"mmm-checks", "web-checks\nmmm-checks\n", 37},
	} {
		t.Run("failure="+testCase.failure, func(t *testing.T) {
			result := runComponent(t, source, setup, "FAIL_STEP="+testCase.failure)
			if result.exitCode != testCase.wantExit || strings.ReplaceAll(result.events, "message\n", "") != testCase.want {
				t.Fatalf("site preflight result = %+v, want exit %d and events %q", result, testCase.wantExit, testCase.want)
			}
		})
	}
}

// Web and MMM skip the checks that already ran. Both, along with Manager,
// compile in the same workspace with this release's Warp and replacements.
func TestRunDisablesSiteChecksOnlyForFinalWebAndMmmBuilds(t *testing.T) {
	source := componentRegion(t, `nginx_image_work=$(nginx_release_workspace)`, "# The manager source directory")
	setup := `
WEB_BUILD_CHECKS=caller-value
URNETWORK_ROOT=caller-root
UR_PRESERVE_NETWORK_STATS=caller-value
BUILD_ENV=main
unset GOWORK
mkdir -p "$WARP_HOME/mmm/mmm" "$BUILD_HOME/web"
printf 'module github.com/urnetwork/web\n\ngo 1.25.0\n' > "$BUILD_HOME/web/go.mod"
printf 'module github.com/urnetwork/mmm/mmm\n\ngo 1.25.0\n\nrequire github.com/urnetwork/warp v0.0.0\n' > "$WARP_HOME/mmm/mmm/go.mod"
UR_BROWSER_RELEASES="$WARP_HOME/.release-checkpoints"
make() {
    [[ "$PWD" == "$WARP_HOME/mmm/mmm" && "$1" == fetch-promoted-sidecar ]] || return 59
    record_component_step promoted-browser
}
` + runFunction(t, "nginx_release_workspace") + `
go() { "$TEST_REAL_GO" "$@"; }
warpctl() {
    local workspace="$(<"$GOWORK")"
    [[ "$workspace" == *"github.com/urnetwork/warp => $BUILD_HOME/warp"* &&
       "$workspace" == *"github.com/pion/sctp => $BUILD_HOME/connect/sctp"* &&
       "$workspace" == *"gvisor.dev/gvisor => $BUILD_HOME/gvisor"* ]] || return 55
    case "$*" in
        'build main web/web/Makefile')
            [[ "$WEB_BUILD_CHECKS" == 0 && "$URNETWORK_ROOT" == "$BUILD_HOME" &&
               "$UR_PRESERVE_NETWORK_STATS" == caller-value ]] || return 57
            print -r -- "$GOWORK" > "$BUILD_HOME/gowork-path"
            record_component_step web-image
            ;;
        "build main $WARP_HOME/mmm/mmm/Makefile")
            [[ "$WEB_BUILD_CHECKS" == 0 && "$URNETWORK_ROOT" == "$BUILD_HOME" &&
               "$UR_PRESERVE_NETWORK_STATS" == 1 && "$GOWORK" == "$(<"$BUILD_HOME/gowork-path")" ]] || return 58
            record_component_step mmm-image
            ;;
        'build main web/manager/Makefile')
            [[ "$WEB_BUILD_CHECKS" == caller-value && "$URNETWORK_ROOT" == caller-root &&
               "$UR_PRESERVE_NETWORK_STATS" == caller-value && "$GOWORK" == "$(<"$BUILD_HOME/gowork-path")" ]] || return 59
            record_component_step manager-image
            ;;
        *)
            return 51
            ;;
    esac
}
`
	source += `
[[ "$WEB_BUILD_CHECKS" == caller-value && "$URNETWORK_ROOT" == caller-root && "$UR_PRESERVE_NETWORK_STATS" == caller-value && -z "${GOWORK:-}" ]] || exit 53
[[ ! -e "$(<"$BUILD_HOME/gowork-path")" ]] || exit 56
`
	result := runComponent(t, source, setup, "TEST_REAL_GO="+filepath.Join(runtime.GOROOT(), "bin", "go"))
	if result.exitCode != 0 || strings.ReplaceAll(result.events, "message\n", "") != "web-image\npromoted-browser\nmmm-image\nmanager-image\nrelease-continued\n" {
		t.Fatalf("final site build settings are wrong or leaked outside their build commands: %+v", result)
	}
}

func TestRunSiteChecksFollowLocalizationAndPrecedeReleaseAllocation(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	previous := -1
	for _, step := range []string{
		"error_trap 'ur.io content dates update'",
		"error_trap 'localizations codegen'",
		"error_trap 'onboarding email templates before release preparation'",
		"error_trap 'Brevo generator state contracts before release preparation'",
		"error_trap 'linux auth/session and UI preflight'",
		"error_trap 'build bootstrap warpctl'",
		"error_trap 'early read-only deployment preflight'",
		"error_trap 'web build checks'",
		"error_trap 'mmm build checks'",
		`warpctl stage version next release --message="$HOST build all"`,
		`URNETWORK_ROOT="$BUILD_HOME" WEB_BUILD_CHECKS=0 warpctl build $BUILD_ENV web/web/Makefile`,
		`URNETWORK_ROOT="$BUILD_HOME" WEB_BUILD_CHECKS=0 UR_PRESERVE_NETWORK_STATS=1 warpctl build $BUILD_ENV "$WARP_HOME/mmm/mmm/Makefile"`,
		`source "$BUILD_HOME/all/deploy-rollout.zsh"`,
	} {
		at := strings.Index(source, step)
		if at <= previous || strings.Count(source, step) != 1 {
			t.Fatalf("release step %q is missing, repeated or out of order", step)
		}
		previous = at
	}
}
