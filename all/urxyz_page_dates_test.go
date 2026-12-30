// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	urxyzPageDatesFile      = "ur.xyz/astro/page-dates.json"
	urxyzGroupPageDatesFile = "ur.xyz/astro/page-dates/docs.json"
	urxyzPageSource         = "ur.xyz/docs/guide.md"
)

// A web checkout on main, as git_main leaves it, with a local bare origin.
func urxyzPageDatesFixture(t *testing.T) (buildHome, repository, remote string) {
	t.Helper()
	temp := t.TempDir()
	buildHome = filepath.Join(temp, "build")
	repository = filepath.Join(buildHome, "web")
	remote = filepath.Join(temp, "web.git")
	runGit(t, temp, "init", "--bare", "-b", "main", remote)
	runGit(t, temp, "init", "-b", "main", repository)
	for _, name := range []string{urxyzPageDatesFile, urxyzGroupPageDatesFile, urxyzPageSource, "web/Makefile"} {
		writeUrioTestFile(t, repository, name, "before\n")
	}
	runGit(t, repository, "config", "user.name", "Build Harness Test")
	runGit(t, repository, "config", "user.email", "build-harness-test@example.invalid")
	runGit(t, repository, "add", ".")
	runGit(t, repository, "commit", "-m", "seed")
	runGit(t, repository, "remote", "add", "origin", remote)
	runGit(t, repository, "push", "-u", "origin", "main")
	return
}

func runUrxyzRegion(t *testing.T, buildHome, script string, regions []string, variables ...string) (string, error) {
	t.Helper()
	arguments := append([]string{"-f", "-c", script, "urxyz-page-dates-test", componentFunctions(t, "error_trap")}, regions...)
	command := exec.Command("zsh", arguments...)
	command.Env = environmentWith(append([]string{
		"BUILD_HOME=" + buildHome,
		"WARP_HOME=" + buildHome,
	}, variables...)...)
	output, err := command.CombinedOutput()
	return string(output), err
}

// Runs the production check stage. ur.xyz's build writes the record the content
// calls for, and its check refuses a record that is not committed.
func runUrxyzChecks(t *testing.T, buildHome, record string) (string, error) {
	t.Helper()
	// the step before it is the Go apps' toolchain (go_apps_release_test.go)
	region := componentRegion(t, "error_trap 'ur.io: the toolchain of Go apps'", "# license list gate:")
	script := `
builder_message() { print -r -- "$1"; }
python3() { return 0; }
git() {
    [[ "$*" == "-C $WARP_HOME/mmm rev-parse HEAD" ]] && return 0
    command git "$@"
}
make() {
    [[ "$PWD" == "$BUILD_HOME/web/web" ]] || return 0
    print -r -- "$RECORD" > ../ur.xyz/astro/page-dates.json
    print -r -- "$RECORD" > ../ur.xyz/astro/page-dates/docs.json
    [[ "$*" == check ]] || return 0
    [[ -z "$(command git -C .. status --porcelain -- ur.xyz)" ]] || return 37
}
mkdir -p "$WARP_HOME/mmm/mmm"
eval "$1" || exit $?
eval "$2" || exit $?
print -r -- checks-passed
`
	return runUrxyzRegion(t, buildHome, script, []string{region}, "RECORD="+record)
}

// A push of page text alone leaves the record behind. The release commits it
// before the checks, off main, so that it does not stop on it.
func TestRunCommitsUrxyzPageDatesBeforeTheWebChecks(t *testing.T) {
	buildHome, repository, _ := urxyzPageDatesFixture(t)
	source := runGit(t, repository, "rev-parse", "HEAD")
	output, err := runUrxyzChecks(t, buildHome, "after")
	if err != nil || !strings.Contains(output, "checks-passed") {
		t.Fatalf("a stale page-date record stopped the release: %v\n%s", err, output)
	}
	if parent := runGit(t, repository, "rev-parse", "HEAD^"); parent != source {
		t.Fatalf("page-date commit parent = %s, want %s", parent, source)
	}
	if changed := runGit(t, repository, "diff", "--name-only", source, "HEAD"); changed != urxyzPageDatesFile+"\n"+urxyzGroupPageDatesFile {
		t.Fatalf("page-date commit changed %q", changed)
	}
	if main := runGit(t, repository, "rev-parse", "main"); main != source {
		t.Fatal("an unchecked commit moved local main")
	}
}

func TestRunKeepsWebOnMainWithCurrentUrxyzPageDates(t *testing.T) {
	buildHome, repository, _ := urxyzPageDatesFixture(t)
	source := runGit(t, repository, "rev-parse", "HEAD")
	output, err := runUrxyzChecks(t, buildHome, "before")
	if err != nil || !strings.Contains(output, "checks-passed") {
		t.Fatalf("current page dates stopped the release: %v\n%s", err, output)
	}
	if head := runGit(t, repository, "rev-parse", "HEAD"); head != source {
		t.Fatal("current page dates made a commit")
	}
	if branch := runGit(t, repository, "symbolic-ref", "--short", "HEAD"); branch != "main" {
		t.Fatalf("web checkout left main for %s", branch)
	}
}

// The record reaches web main, so the next release does not date the same
// content again. A main that advanced keeps the checked commit; any other push
// failure stops.
func TestRunPushesUrxyzPageDatesToWebMain(t *testing.T) {
	for _, mode := range []string{"pushed", "advanced", "rejected"} {
		t.Run(mode, func(t *testing.T) {
			buildHome, repository, remote := urxyzPageDatesFixture(t)
			source := runGit(t, repository, "rev-parse", "HEAD")
			runGit(t, repository, "checkout", "--detach")
			record := commitTestFile(t, repository, urxyzPageDatesFile, "after\n", "ur.xyz page dates update")
			remoteHead := source
			switch mode {
			case "advanced":
				concurrent := filepath.Join(t.TempDir(), "concurrent")
				runGit(t, buildHome, "clone", "-b", "main", remote, concurrent)
				remoteHead = commitTestFile(t, concurrent, urxyzPageSource, "newer\n", "newer page text")
				runGit(t, concurrent, "push")
			case "rejected":
				if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			region := componentRegion(t, "builder_message \"Build all \\`", "# push the connect IP table update")
			script := `
builder_message() { print -r -- "$1"; }
eval "$1" || exit $?
eval "$2" || exit $?
print -r -- push-region-continued
`
			output, err := runUrxyzRegion(t, buildHome, script, []string{region},
				"WEB_SOURCE_HEAD="+source, "EXTERNAL_WARP_VERSION="+urioTestReleaseVersion)
			if mode == "rejected" {
				if err == nil || strings.Contains(output, "push-region-continued") {
					t.Fatalf("a rejected push did not stop the release: %v\n%s", err, output)
				}
				remoteHead = source
			} else if err != nil || !strings.Contains(output, "push-region-continued") {
				t.Fatalf("release did not continue: %v\n%s", err, output)
			}
			if mode == "pushed" {
				remoteHead = record
				if branch := runGit(t, repository, "symbolic-ref", "--short", "HEAD"); branch != "main" {
					t.Fatalf("publication left web on %s", branch)
				}
			}
			if head := runGit(t, remote, "rev-parse", "main"); head != remoteHead {
				t.Fatalf("remote main = %s, want %s", head, remoteHead)
			}
			if head := runGit(t, repository, "rev-parse", "HEAD"); head != record {
				t.Fatal("the release lost the checked commit")
			}
		})
	}
}
