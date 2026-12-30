// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The early preflight compiles bringyourctl before it asks the hosts. With an
// empty Go cache that compiles the server and all its modules, which can take
// longer than the five minutes the questions have, so the compile's limit is
// only for a hang. The questions keep their five minutes: they follow the
// compile and do not share its limit.
func TestEarlyPreflightGivesItsCompileTimeForAnEmptyCache(t *testing.T) {
	command := exec.Command("zsh", "-f", "-c", `
source "$1/release-preflight.zsh"
unset WARP_SKIP_DEPLOY
BUILD_HOME=/build WARP_HOME="$2"
mkdir -p "$WARP_HOME/.release-checkpoints" "$WARP_HOME/server"
builder_message() { :; }
timeout() { print -r -- "timeout $*"; }
release_early_preflight "$WARP_HOME/server" future
`, "preflight-limit-test", rolloutRoot(t), t.TempDir())
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	limits := regexp.MustCompile(`(?m)^timeout --kill-after=10 (\d+) (go build|python3 -B) `).FindAllStringSubmatch(string(output), -1)
	if len(limits) != 2 || limits[0][2] != "go build" || limits[1][2] != "python3 -B" {
		t.Fatalf("want the compile, then the questions, each with a limit:\n%s", output)
	}
	if seconds, _ := strconv.Atoi(limits[0][1]); seconds < 1800 {
		t.Errorf("the compile has %d seconds, want at least 1800", seconds)
	}
	if limits[1][1] != "300" {
		t.Errorf("the questions have %s seconds, want 300", limits[1][1])
	}
	if !strings.Contains(string(output), filepath.Join("/build", "all/release-preflight.py")) {
		t.Errorf("the questions do not run release-preflight.py:\n%s", output)
	}
}
