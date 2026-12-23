// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The production push helpers, read from run.sh so that the tests cannot drift
// onto a copy.
func releasePushFunctions(t *testing.T) string {
	t.Helper()
	return componentFunctions(t, "error_trap", "git_index_take_main") + generatedPushFunction(t)
}

func runGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

// The next run pulls main into the same checkout, so nothing the release leaves
// there may be missing on main.
func requireNextPullFastForwards(t *testing.T, repository string) {
	t.Helper()
	runGit(t, repository, "fetch", "--no-recurse-submodules", "origin", "main")
	runGit(t, repository, "merge-base", "--is-ancestor", "main", "origin/main")
}

func commitTestFile(t *testing.T, repository, name, contents, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repository, name), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repository, "add", name)
	runGit(
		t,
		repository,
		"-c", "user.name=Build Harness Test",
		"-c", "user.email=build-harness-test@example.invalid",
		"commit", "-m", message,
	)
	return runGit(t, repository, "rev-parse", "HEAD")
}

// The build repository's three pushes of a release, run from run.sh against a
// local bare origin, with android as its submodule as in production.
type buildRepositoryPushFixture struct {
	remote     string
	buildHome  string
	concurrent string
	release    string
	androids   map[string]string
	pushes     int
}

const buildPushTestVersion = "2026.12.22-1131497460"

func runGitWithFileSubmodules(t *testing.T, directory string, args ...string) string {
	t.Helper()
	return runGit(t, directory, append([]string{"-c", "protocol.file.allow=always"}, args...)...)
}

func newBuildRepositoryPushFixture(t *testing.T) *buildRepositoryPushFixture {
	t.Helper()
	dir := t.TempDir()
	androidRemote, androidSeed := filepath.Join(dir, "android.git"), filepath.Join(dir, "android-seed")
	fixture := &buildRepositoryPushFixture{
		remote:     filepath.Join(dir, "build.git"),
		buildHome:  filepath.Join(dir, "build"),
		concurrent: filepath.Join(dir, "concurrent"),
		androids:   map[string]string{},
	}
	runGit(t, dir, "init", "--bare", "-b", "main", androidRemote)
	runGit(t, dir, "init", "-b", "main", androidSeed)
	for _, name := range []string{"previous", "release", "ungoogle", "other"} {
		fixture.androids[name] = commitTestFile(t, androidSeed, "app", name+"\n", name)
	}
	runGit(t, androidSeed, "push", androidRemote, "main")

	runGit(t, dir, "init", "--bare", "-b", "main", fixture.remote)
	runGit(t, dir, "init", "-b", "main", fixture.buildHome)
	runGitWithFileSubmodules(t, fixture.buildHome, "submodule", "add", androidRemote, "android")
	runGit(t, filepath.Join(fixture.buildHome, "android"), "checkout", fixture.androids["previous"])
	runGit(t, fixture.buildHome, "add", "android")
	commitTestFile(t, fixture.buildHome, "script", "checked\n", "seed")
	runGit(t, fixture.buildHome, "remote", "add", "origin", fixture.remote)
	runGit(t, fixture.buildHome, "push", "-u", "origin", "main")
	runGit(t, dir, "clone", fixture.remote, fixture.concurrent)
	return fixture
}

// Another developer's push to build main: a script, or the android pin.
func (self *buildRepositoryPushFixture) pushConcurrently(t *testing.T, android string) string {
	t.Helper()
	runGit(t, self.concurrent, "fetch", "origin")
	runGit(t, self.concurrent, "merge", "--ff-only", "origin/main")
	if android != "" {
		runGit(t, self.concurrent, "update-index", "--cacheinfo", "160000,"+self.androids[android]+",android")
	}
	self.pushes++
	commit := commitTestFile(t, self.concurrent, "script", fmt.Sprintf("unchecked %d\n", self.pushes), "concurrent change")
	runGit(t, self.concurrent, "push")
	return commit
}

// Runs one push region of run.sh with android's checkout on the given commit.
func (self *buildRepositoryPushFixture) push(t *testing.T, start string, end string, android string, setup string) ([]byte, error) {
	t.Helper()
	runGit(t, filepath.Join(self.buildHome, "android"), "checkout", self.androids[android])
	command := exec.Command("zsh", "-f", "-c", `
builder_message() { print -r -- "message: $1"; }
release_transition() { :; }
git_tag() { print -r -- "tagged $(git rev-parse HEAD)"; }
eval "$1" || exit $?
eval "$2" || exit $?
eval "$3" || exit $?
print -r -- push-region-continued
`, "build-push-test", releasePushFunctions(t), setup, componentRegion(t, start, end))
	command.Env = environmentWith(
		"BUILD_HOME="+self.buildHome,
		"HOST=builder",
		"EXTERNAL_WARP_VERSION="+buildPushTestVersion,
		"RELEASE_STATE_VERSION="+self.release,
		"ANDROID_RELEASE_COMMIT="+self.androids["release"],
		"GIT_AUTHOR_NAME=Build Harness Test",
		"GIT_AUTHOR_EMAIL=build-harness-test@example.invalid",
		"GIT_COMMITTER_NAME=Build Harness Test",
		"GIT_COMMITTER_EMAIL=build-harness-test@example.invalid",
	)
	return command.CombinedOutput()
}

const (
	buildStampPushStart    = "(cd $BUILD_HOME &&\n    git add . &&\n    git commit -m \"${EXTERNAL_WARP_VERSION}\" &&"
	buildStampPushEnd      = "# version code variants for the github flavor"
	buildUngooglePushStart = "(cd $BUILD_HOME &&\n    git add . &&\n    git commit -m \"$HOST build ungoogle\" &&"
	buildUngooglePushEnd   = "(cd $BUILD_HOME && \n    git tag -a"
	buildRestorePushStart  = "if [ \"$ANDROID_RELEASE_COMMIT\" ]; then"
	buildRestorePushEnd    = "# Upload releases to testing channels"
)

// A push to build main before one of the release's own pushes, or before every
// one, of another file or of the same android pin. None stops the release or
// changes its checkout, none is lost, and a pin someone else set stays theirs
// on main.
func TestRunBuildRepositoryPushesIntegrateConcurrentMainCommits(t *testing.T) {
	for _, change := range []struct{ name, android string }{{"other-file", ""}, {"same-pin", "other"}} {
		for _, before := range []string{"version", "ungoogle", "restore", "every"} {
			t.Run(change.name+"/"+before, func(t *testing.T) {
				testBuildRepositoryPushes(t, change.android, before)
			})
		}
	}
}

func testBuildRepositoryPushes(t *testing.T, android string, before string) {
	fixture := newBuildRepositoryPushFixture(t)
	var concurrent []string
	head := runGit(t, fixture.buildHome, "rev-parse", "HEAD")
	for _, stage := range []struct{ name, start, end, android, pushed string }{
		{"version", buildStampPushStart, buildStampPushEnd, "release", "release"},
		{"ungoogle", buildUngooglePushStart, buildUngooglePushEnd, "ungoogle", "ungoogle"},
		{"restore", buildRestorePushStart, buildRestorePushEnd, "ungoogle", "release"},
	} {
		if before == stage.name || before == "every" {
			concurrent = append(concurrent, fixture.pushConcurrently(t, android))
		}
		// main stays ahead of the checkout from the first concurrent push on
		mainMoved := len(concurrent) > 0
		output, err := fixture.push(t, stage.start, stage.end, stage.android, "")
		if err != nil || !strings.Contains(string(output), "push-region-continued") {
			t.Fatalf("%s: a concurrent push to main stopped the release: %v\n%s", stage.name, err, output)
		}
		if strings.Contains(string(output), "[rejected]") != mainMoved {
			t.Fatalf("%s: first push rejected = %t, want %t: %s", stage.name, !mainMoved, mainMoved, output)
		}

		parent, previous := runGit(t, fixture.buildHome, "rev-parse", "HEAD^"), head
		head = runGit(t, fixture.buildHome, "rev-parse", "HEAD")
		if parent != previous {
			t.Fatalf("%s: the release checkout took in a commit it never checked: %s on %s, want on %s", stage.name, head, parent, previous)
		}
		if script, err := os.ReadFile(filepath.Join(fixture.buildHome, "script")); err != nil || string(script) != "checked\n" {
			t.Fatalf("%s: the release checkout's script changed: %q, %v", stage.name, script, err)
		}
		if pin := runGit(t, fixture.buildHome, "rev-parse", "HEAD:android"); pin != fixture.androids[stage.pushed] {
			t.Fatalf("%s: release pin = %s, want %s", stage.name, pin, stage.pushed)
		}
		if stage.name == "version" && !strings.Contains(string(output), "tagged "+head) {
			t.Fatalf("the release tag is not on the checked commit %s: %s", head, output)
		}
		for _, commit := range append(concurrent, head) {
			runGit(t, fixture.remote, "merge-base", "--is-ancestor", commit, "main")
		}
		wantScript, wantPin := "checked", stage.pushed
		if mainMoved {
			wantScript = fmt.Sprintf("unchecked %d", len(concurrent))
		}
		if mainMoved && android != "" {
			wantPin = android
			if !strings.Contains(string(output), "message: note: `build` main changed android") {
				t.Fatalf("%s: no message about the pin that main keeps: %s", stage.name, output)
			}
		}
		if script := runGit(t, fixture.remote, "show", "main:script"); script != wantScript {
			t.Fatalf("%s: main's script = %q, want %q", stage.name, script, wantScript)
		}
		if pin := runGit(t, fixture.remote, "rev-parse", "main:android"); pin != fixture.androids[wantPin] {
			t.Fatalf("%s: main's android pin = %s, want %s", stage.name, pin, wantPin)
		}
		// from the seal on
		fixture.release = buildPushTestVersion
	}
	requireNextPullFastForwards(t, fixture.buildHome)
}

// A commit that an earlier run made and never pushed reaches main with the next
// release, also when main has moved meanwhile.
func TestRunBuildRepositoryPushCarriesAnEarlierRunsCommit(t *testing.T) {
	fixture := newBuildRepositoryPushFixture(t)
	stray := commitTestFile(t, fixture.buildHome, "stamp", "earlier\n", "2026.12.21-1130000000")
	concurrent := fixture.pushConcurrently(t, "")
	output, err := fixture.push(t, buildStampPushStart, buildStampPushEnd, "release", "")
	if err != nil {
		t.Fatalf("version push: %v\n%s", err, output)
	}
	for _, commit := range []string{stray, concurrent, runGit(t, fixture.buildHome, "rev-parse", "HEAD")} {
		runGit(t, fixture.remote, "merge-base", "--is-ancestor", commit, "main")
	}
	if stamp := runGit(t, fixture.remote, "show", "main:stamp"); stamp != "earlier" {
		t.Fatalf("main's stamp = %q", stamp)
	}
}

// Main moves again between the fetch and each push. The release pushes up to
// five more times, then fails instead of trying forever, and never rewrites main.
func TestRunBuildRepositoryPushTriesAgainWhenMainKeepsMoving(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		moves int
		fails bool
	}{{"four-times", 4, false}, {"always", 100, true}} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newBuildRepositoryPushFixture(t)
			setup := fmt.Sprintf(`
moves=%d
git() {
    if [[ "$1" = push && ! -e "$BUILD_HOME.moves.$moves" ]]; then
        local n=1
        while [[ -e "$BUILD_HOME.moves.$n" ]]; do (( n++ )); done
        : > "$BUILD_HOME.moves.$n"
        ( cd %q && print -r -- "$n" > other && command git add other &&
            command git commit -q -m "move $n" && command git push -q origin main ) || return 97
    fi
    command git "$@"
}`, scenario.moves, fixture.concurrent)
			output, err := fixture.push(t, buildStampPushStart, buildStampPushEnd, "release", setup)
			if (err != nil) != scenario.fails {
				t.Fatalf("err=%v\n%s", err, output)
			}
			moved := 0
			for n := 1; n <= 10; n++ {
				if _, err := os.Stat(fmt.Sprintf("%s.moves.%d", fixture.buildHome, n)); err == nil {
					moved = n
				}
			}
			wantMoved := scenario.moves
			if scenario.fails {
				wantMoved = 6
			}
			if moved != wantMoved {
				t.Fatalf("main moved %d times, want %d: the first push and five more\n%s", moved, wantMoved, output)
			}
			if last := runGit(t, fixture.remote, "show", "main:other"); last != fmt.Sprint(moved) {
				t.Fatalf("main lost a concurrent push: %q, want %d", last, moved)
			}
			head := runGit(t, fixture.buildHome, "rev-parse", "HEAD")
			landed := exec.Command("git", "--git-dir", fixture.remote, "merge-base", "--is-ancestor", head, "main").Run() == nil
			if landed == scenario.fails {
				t.Fatalf("release commit on main = %t, want %t", landed, !scenario.fails)
			}
		})
	}
}

// Every commit the release makes on a main goes through the helper that leaves
// the checkout alone; the only rebase left is the build repository's own pull
// before a run begins.
func TestRunNeverTakesMainIntoAReleaseCheckout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	var code []string
	for _, line := range strings.Split(string(runData), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			code = append(code, line)
		}
	}
	source := strings.Join(code, "\n")
	if count := strings.Count(source, "git pull --rebase"); count != 1 {
		t.Errorf("run.sh rebases %d times, want only the build repository's pull before a run", count)
	}
	if bare := regexp.MustCompile(`(?m)\bgit push( *$| *[&|;)])`).FindAllString(source, -1); len(bare) != 0 {
		t.Errorf("run.sh pushes a branch without the helper: %q", bare)
	}
	if count := strings.Count(source, "git_push_generated_paths --main-wins "); count != 8 {
		t.Errorf("run.sh has %d pushes where main keeps a concurrent change, want 8", count)
	}
}
