// Scheduled IP database refresh (ARINDB review 2026-11-28): the release runs
// its ip-databases stage before the app builds, and an IP-database-only run
// refreshes on its own. Before, the stage ran after every app build, so a
// release that stopped earlier, or none at all, left the served database to
// age (9 of 24 releases from 11-13 to 11-27 stopped first; none ran from 11-22
// to 11-27).
package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readRunScript(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The one index of text in run.sh.
func uniqueIndex(t *testing.T, script string, text string) int {
	t.Helper()
	if count := strings.Count(script, text); count != 1 {
		t.Fatalf("run.sh has %d of %q, want 1", count, text)
	}
	return strings.Index(script, text)
}

// The stage follows the sealed release's preflight, so its Server source is
// the pinned versioned checkout, and precedes the draft release and every app
// build, so none of them can stop it.
func TestReleaseRunsIpDatabasesBeforeTheAppBuilds(t *testing.T) {
	script := readRunScript(t)
	source := uniqueIndex(t, script, "source \"$BUILD_HOME/all/ip-databases.zsh\"\n")
	preflight := uniqueIndex(t, script, "release_early_preflight \"$BUILD_HOME/server${GO_MOD_SUFFIX}/bringyourctl\" future\n")
	stage := uniqueIndex(t, script, "if release_build ip-databases ")
	draft := uniqueIndex(t, script, "\ngithub_create_draft_release\n")
	firstApp := uniqueIndex(t, script, "if release_build sdk ")
	if !(source < preflight && preflight < stage && stage < draft && draft < firstApp) {
		t.Fatalf("stage order: source %d, preflight %d, ip-databases %d, draft %d, sdk %d", source, preflight, stage, draft, firstApp)
	}
	if strings.Contains(script, "refresh_ip_databases () {") {
		t.Fatal("run.sh defines refresh_ip_databases; ip-databases.zsh owns it")
	}
}

// The IP-database-only dispatch runs once every checkout is pulled and before
// a version is staged or a draft created.
func TestIpDatabasesOnlyRunStopsAfterThePulls(t *testing.T) {
	script := readRunScript(t)
	pulled := uniqueIndex(t, script, "error_trap 'pull mmm'\n")
	dispatch := uniqueIndex(t, script, "if [[ \"${BUILD_IP_DATABASES_ONLY:-}\" = 1 ]]; then\n    ip_databases_only\n    error_trap 'IP-database-only refresh'\n    exit 0\nfi\n")
	staged := uniqueIndex(t, script, "warpctl stage version next release")
	draft := uniqueIndex(t, script, "\ngithub_create_draft_release\n")
	if !(pulled < dispatch && dispatch < staged && staged < draft) {
		t.Fatalf("dispatch order: pulls %d, dispatch %d, version %d, draft %d", pulled, dispatch, staged, draft)
	}
}

func ipDatabasesOnlyHarness(t *testing.T, version string) (string, string, []byte, error) {
	t.Helper()
	buildHome := filepath.Join(t.TempDir(), "build tree")
	outputs := filepath.Join(buildHome, "out-ip-databases", "ip-databases")
	if err := os.MkdirAll(outputs, 0o700); err != nil {
		t.Fatal(err)
	}
	// six earlier entries, oldest first
	base := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for i, name := range []string{"refresh.a", "release-1", "refresh.b", "release-2", "refresh.c", "release-3"} {
		path := filepath.Join(outputs, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	events := filepath.Join(t.TempDir(), "events")
	harness := `
set -eu
warpctl() {
    [[ "$1 $2" = "ls version" ]] || return 9
    print -r -- "$IP_ONLY_TEST_VERSION"
}
date() { print -r -- 1795831409 }
builder_message() { print -r -- "message:$*" >> "$IP_ONLY_TEST_EVENTS" }
refresh_ip_databases() { print -r -- "refresh:$WARP_VERSION|$EXTERNAL_WARP_VERSION|$WARP_VERSION_CODE|[$GO_MOD_SUFFIX]|$BUILD_OUT" >> "$IP_ONLY_TEST_EVENTS" }
eval "$1"
GO_MOD_SUFFIX=/v2026
ip_databases_only
`
	command := exec.Command("zsh", "-f", "-c", harness, "ip-only-test", runFunction(t, "ip_databases_only"))
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "BUILD_HOME=" + buildHome, "IP_ONLY_TEST_EVENTS=" + events, "IP_ONLY_TEST_VERSION=" + version}
	output, err := command.CombinedOutput()
	eventLog, _ := os.ReadFile(events)
	return buildHome, string(eventLog), output, err
}

// The run takes a release version with flavor 1, builds from the unversioned
// main checkout, keeps its outputs apart from the release's synced BUILD_OUT
// and prunes them to the newest four entries before refreshing.
func TestIpDatabasesOnlyRunPublishesUnderItsOwnVersion(t *testing.T) {
	buildHome, events, output, err := ipDatabasesOnlyHarness(t, "2026.11.27")
	if err != nil {
		t.Fatalf("IP-only run: %v\n%s", err, output)
	}
	// (1795831409 - 1684800000) * 10 + 1: the 2026-11-28 02:30:09Z code, flavor 1
	want := "refresh:2026.11.27+1110314091|2026.11.27-1110314091|1110314091|[]|" + filepath.Join(buildHome, "out-ip-databases") + "\n"
	if !strings.Contains(events, want) {
		t.Fatalf("refresh environment: %q, want %q", events, want)
	}
	if !strings.Contains(events, "message:IP-database-only run `2026.11.27-1110314091`") {
		t.Fatalf("no release message: %q", events)
	}
	entries, err := os.ReadDir(filepath.Join(buildHome, "out-ip-databases", "ip-databases"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if strings.Join(names, ",") != "refresh.b,refresh.c,release-2,release-3" {
		t.Fatalf("kept entries %v, want the newest four", names)
	}
}

func TestIpDatabasesOnlyRunRefusesAnUnexpectedVersion(t *testing.T) {
	_, events, output, err := ipDatabasesOnlyHarness(t, "2026.11.27+1110314090")
	if err == nil || strings.Contains(events, "refresh:") {
		t.Fatalf("an unexpected version was accepted: %v %q\n%s", err, events, output)
	}
}
