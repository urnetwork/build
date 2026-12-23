// SPDX-License-Identifier: MPL-2.0

// The step of run.sh that gives ur.io's browser module the release's sources,
// run together with the connect table update before it. The checkouts beside mmm,
// which the module is compiled from, and the release's own under build/ are
// clones of the same local remotes, as on the builder.
package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const siteModuleSourcesStart = `# refresh the generated connect IP tables`
const siteModuleSourcesEnd = `# Consume the committed ur.io changelog`

// connect with the two generators the step runs, each writing its table
var siteModuleTestFiles = map[string]map[string]string{
	"sdk": {
		"sdk.go": "package sdk\n",
		"js/go.mod": "module example.test/js\n\ngo 1.21\n\n" +
			"replace example.test/sdk => ..\n\n" +
			"replace example.test/connect => ../../connect\n\n" +
			"replace example.test/sctp => ../../connect/sctp\n\n" +
			"replace example.test/quicgo => ../../quic-go\n\n" +
			"replace example.test/other => example.test/fork v1.0.0\n",
	},
	"connect": {
		"go.mod":                    "module example.test/connect\n\ngo 1.21\n",
		"ip_security_cfaa_block.go": "package connect\n\n// last night's\n",
		"ip_blocker_block.go":       "package connect\n\n// last night's\n",
		"security/main.go":          siteModuleTestGenerator("ip_security_cfaa_block.go"),
		"blocker/main.go":           siteModuleTestGenerator("ip_blocker_block.go"),
	},
	"quic-go": {"quic.go": "package quic\n"},
}

func siteModuleTestGenerator(table string) string {
	return "package main\n\nimport \"os\"\n\nfunc main() {\n" +
		"\tif err := os.WriteFile(\"" + table + "\", []byte(\"package connect\\n\\n// tonight's\\n\"), 0o644); err != nil {\n\t\tpanic(err)\n\t}\n}\n"
}

type siteModuleFixture struct {
	warpHome string
	remotes  string
}

func newSiteModuleFixture(t *testing.T) *siteModuleFixture {
	t.Helper()
	fixture := &siteModuleFixture{warpHome: filepath.Join(t.TempDir(), "urnetwork"), remotes: t.TempDir()}
	for name, files := range siteModuleTestFiles {
		seed, remote := filepath.Join(fixture.remotes, name), filepath.Join(fixture.remotes, name+".git")
		runGit(t, fixture.remotes, "init", "-b", "main", seed)
		for file, contents := range files {
			path := filepath.Join(seed, file)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		runGit(t, seed, "add", ".")
		commitTestFile(t, seed, "README", name+"\n", "seed")
		runGit(t, fixture.remotes, "clone", "--bare", seed, remote)
		for _, checkout := range []string{fixture.site(name), fixture.release(name)} {
			runGit(t, fixture.remotes, "clone", remote, checkout)
		}
	}
	return fixture
}

// The checkout that ur.io's module is compiled from, and the release's.
func (self *siteModuleFixture) site(name string) string {
	return filepath.Join(self.warpHome, name)
}

func (self *siteModuleFixture) release(name string) string {
	return filepath.Join(self.warpHome, "build", name)
}

// Another developer's push to that repository's main.
func (self *siteModuleFixture) push(t *testing.T, name string) string {
	t.Helper()
	seed := filepath.Join(self.remotes, name)
	commit := commitTestFile(t, seed, "pushed", "during a release\n", "a push during a release")
	runGit(t, seed, "push", filepath.Join(self.remotes, name+".git"), "main")
	return commit
}

func (self *siteModuleFixture) run(t *testing.T, connectIpUpdate string) (string, bool) {
	t.Helper()
	region := componentRegion(t, siteModuleSourcesStart, siteModuleSourcesEnd)
	harness := `
builder_message() { print -r -- "$1"; }
eval "$1"
eval "$2"
print -r -- release-continued
`
	command := exec.Command("zsh", "-f", "-c", harness, "site-module-sources-test", componentFunctions(t, "error_trap"), region)
	command.Env = environmentWith(
		"WARP_HOME="+self.warpHome,
		"BUILD_HOME="+filepath.Join(self.warpHome, "build"),
		"CONNECT_IP_UPDATE="+connectIpUpdate,
		"GOWORK=off", "GOFLAGS=", "GOPROXY=off", "GOTOOLCHAIN=local",
		"GIT_AUTHOR_NAME=Build Harness Test",
		"GIT_AUTHOR_EMAIL=build-harness-test@example.invalid",
		"GIT_COMMITTER_NAME=Build Harness Test",
		"GIT_COMMITTER_EMAIL=build-harness-test@example.invalid",
	)
	output, err := command.CombinedOutput()
	continued := strings.Contains(string(output), "release-continued")
	if continued != (err == nil) {
		t.Fatalf("the step ended with %v:\n%s", err, output)
	}
	return string(output), continued
}

// What sync-sdk.mjs finds in the site's connect, and git's state of it, after the
// release has generated its tables.
func TestSiteModuleGetsTheReleasesTables(t *testing.T) {
	fixture := newSiteModuleFixture(t)
	site, release := fixture.site("connect"), fixture.release("connect")
	main := runGit(t, site, "rev-parse", "main")
	if output, continued := fixture.run(t, "1"); !continued {
		t.Fatalf("the step stopped the release:\n%s", output)
	}
	for _, table := range []string{"ip_security_cfaa_block.go", "ip_blocker_block.go"} {
		contents, err := os.ReadFile(filepath.Join(site, table))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(contents), "// tonight's") {
			t.Errorf("ur.io's module is compiled with an old %s:\n%s", table, contents)
		}
	}
	if status := runGit(t, site, "status", "--porcelain"); status != "" {
		t.Errorf("the site's connect is left with changes, which the next run has to stash: %s", status)
	}
	if parent := runGit(t, site, "rev-parse", "HEAD^"); parent != main || runGit(t, site, "rev-parse", "main") != main {
		t.Error("the generated tables are not one commit beside main")
	}
	// the push step after it still finds the release's own tables to commit
	if changed := runGit(t, release, "diff", "--name-only"); changed != "ip_blocker_block.go\nip_security_cfaa_block.go" {
		t.Errorf("changed in the release's connect after the step: %q, want its two tables", changed)
	}

	// the next night: builder/build.sh's git_main, after another push
	pushed := fixture.push(t, "connect")
	runGit(t, site, "stash", "-u")
	runGit(t, site, "checkout", "main")
	runGit(t, site, "pull")
	if head := runGit(t, site, "rev-parse", "HEAD"); head != pushed {
		t.Errorf("the next run's pull gave the site's connect %s, want %s", head, pushed)
	}
	if stashes := runGit(t, site, "stash", "list"); stashes != "" {
		t.Errorf("the next run stashed what this one left: %s", stashes)
	}
}

// A push that one of the two pulls got and the other did not, on either side.
func TestReleaseStopsWhenTheSitesModuleHasOtherSources(t *testing.T) {
	for _, name := range []string{"sdk", "connect", "quic-go"} {
		for side, checkout := range map[string]func(*siteModuleFixture, string) string{
			"release": (*siteModuleFixture).release,
			"site":    (*siteModuleFixture).site,
		} {
			t.Run(name+" newer in the "+side, func(t *testing.T) {
				fixture := newSiteModuleFixture(t)
				fixture.push(t, name)
				runGit(t, checkout(fixture, name), "pull", "--ff-only")
				siteCommit := runGit(t, fixture.site(name), "rev-parse", "HEAD")
				releaseCommit := runGit(t, fixture.release(name), "rev-parse", "HEAD")
				output, continued := fixture.run(t, "1")
				if continued {
					t.Fatalf("the release went on with %s %s, and ur.io's module with %s", name, releaseCommit[:9], siteCommit[:9])
				}
				want := name + " is at " + siteCommit[:9] + " beside mmm and at " + releaseCommit[:9] + " in build."
				if !strings.Contains(output, want) || !strings.Contains(output, "Start the release again") {
					t.Fatalf("the stop does not say what differs, want %q:\n%s", want, output)
				}
				if status := runGit(t, fixture.site("connect"), "status", "--porcelain", "--branch"); status != "## main...origin/main" {
					t.Fatalf("the stopped run changed the site's connect: %s", status)
				}
			})
		}
	}
}

func TestSiteModuleKeepsMainWithoutNewTables(t *testing.T) {
	fixture := newSiteModuleFixture(t)
	if output, continued := fixture.run(t, ""); !continued {
		t.Fatalf("the step stopped the release:\n%s", output)
	}
	for name := range siteModuleTestFiles {
		if branch := runGit(t, fixture.site(name), "symbolic-ref", "--short", "HEAD"); branch != "main" {
			t.Errorf("the site's %s is on %q, want main", name, branch)
		}
	}
}

// The step belongs to a full run's source preparation, which a resume skips, and
// comes before the site is built for the first time.
func TestSiteModuleSourcesAreGivenOnceBeforeTheSiteIsBuilt(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	last := -1
	for _, line := range []string{
		"\nif [[ -z \"${BUILD_RESUME:-}\" ]]; then\n(cd $WARP_HOME/config && git_main)\n",
		"\ngive_site_module_release_sources\nerror_trap ",
		"\n(cd \"$WARP_HOME/mmm/mmm\" && URNETWORK_ROOT=\"$BUILD_HOME\" make check)\n",
		"\nfi # full-run source preparation; resume never replays transformations\n",
	} {
		if count := strings.Count(source, line); count != 1 {
			t.Fatalf("%q is %d times in run.sh, want once", line, count)
		}
		index := strings.Index(source, line)
		if index < last {
			t.Fatalf("%q comes too early in run.sh", line)
		}
		last = index
	}
}
