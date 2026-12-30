//go:build sidecar_release_fixture

// SPDX-License-Identifier: MPL-2.0

// §22.4's release fixture: the release's real code, over copies of the repositories, with each tag
// served from a file proxy, then §4.9's consumers at those tags. run.sh's regions and functions run
// as they stand, with five stand-ins that keep it local: commits and tags stay in the copies, a tag
// also writes its module into the proxy, gVisor keeps its local path, npm has nothing to do, and no
// Go version is settled. Nothing is pushed, and no value comes from vault.
//
// The real run goes on through run.sh's make check in the moved module, as the release does once
// both tags exist, so a rule or test that only the release layout breaks stops a release here, while
// no version does. That takes the whole of make check, smtpproof's circuits included.
//
// A consumer here has no replaces, so it links upstream gVisor and pion/sctp, which compile. This
// proves module paths and nothing about the forks: `ur` as the release builds it keeps both.
//
// The sidecar tree's third_party/ forks, QD-193's go-smtp and mox in the real tree and one small
// module in the small tree, stay at its top beside v2026/ (QD-920, owner decision 278), so the
// release's own tidies, cli's and mlsinterop's among them, show each module of the repository still
// reaching them through its replace. A consumer with no replace links the fork's upstream release,
// which the proxy serves: the real cache's go-smtp, or the small module's upstream.
//
// The real module cache is read through the proxy and never written. This stays out of plain go
// test, as make size does, because it builds connect twice. run.sh runs it before a version exists,
// so a broken rewrite stops a release before any tag does. It runs it in two go tests, each naming
// its own tests so that none runs twice (QD-1056): first the small planted runs, every TestFixture
// test, under a tight hang guard, then the real run alone, since its make check takes about an hour
// and grows with the tree.
//
//	go test -tags sidecar_release_fixture -timeout 60m -run '^TestFixture' .
//	go test -tags sidecar_release_fixture -timeout 3h -run '^TestSidecarReleaseFixture$' .
//
// run from this directory without -trimpath, because rolloutRoot reads this file's path. A test
// added here is named TestFixture..., or neither go test runs it
// (sidecar_release_fixture_runs_test.go holds run.sh to these names).

package allbuild

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	fixtureExternalVersion = "2026.11.6-1234567"
	fixtureInternalVersion = "2026.11.6+1234567"
	fixtureSidecarRoot     = "github.com/urnetwork/sidecar/v2026"
	fixtureSmtpproof       = "github.com/urnetwork/sidecar/smtpproof/v2026"
	fixtureCli             = "github.com/urnetwork/sidecar/cli"
	fixtureConnectRoot     = "github.com/urnetwork/connect/v2026"
	fixtureSdkRoot         = "github.com/urnetwork/sdk/v2026"
	// a package of sdk's untagged cgo module, which cgo's tests import by cgo's own path
	fixtureSdkCgoAbitest = "github.com/urnetwork/sdk/cgo/abitest"
	// how a shell step calls back into this binary to publish a tag
	fixturePublishTagName        = "SIDECAR_FIXTURE_PUBLISH_TAG"
	fixturePublishRepositoryName = "SIDECAR_FIXTURE_PUBLISH_REPOSITORY"
	fixturePublishProxyName      = "SIDECAR_FIXTURE_PUBLISH_PROXY"
	// the small tree's stand-in for QD-193's forks, in third_party/fork, and the upstream release of
	// it that the proxy serves
	fixtureForkModule  = "fixture.example/fork"
	fixtureForkVersion = "v0.1.0"
)

// A module of the repository on the version branch, from the sidecar tree's top, and the climb from
// its directory back to that top, where third_party/ stays.
var fixtureReleaseModules = []struct {
	name   string
	climbs string
}{
	{name: "v2026", climbs: "../"},
	{name: "smtpproof/v2026", climbs: "../../"},
	{name: "cli", climbs: "../"},
	{name: "mlsinterop", climbs: "../"},
}

// run.sh's functions the regions call. go_mod_edit_gvisor, git_commit and release_git_tag are the
// harness's stand-ins, and npm_fork_update has nothing to do here.
var fixtureFunctionNames = []string{
	"go_edit_require", "go_edit_require_subpackages", "go_edit_restore_nested_modules", "go_mod_drop_require", "go_mod_edit_module",
	"go_mod_edit_require", "go_mod_fork_rebase_local_replaces", "go_mod_fork_prepare", "go_mod_fork_tidy",
	"go_mod_fork", "go_mod_fork_update", "git_tag", "sidecar_cli_restore_paths", "sidecar_release_edit", "smtpproof_release_edit",
	"smtpproof_git_tag", "sidecar_cli_release_edit", "sidecar_release_publish", "sidecar_release_consumer_edit",
	"operator_core_release_consumer_edit", "coretest_git_tag",
}

// Where sidecar's region ends, and where it ends once it runs on to make check, which run.sh runs
// from the moved module after both tags are pushed.
const (
	fixtureSidecarRegionEnd = "error_trap 'sidecar push branch'"
	fixtureMakeCheckEnd     = "error_trap 'sidecar make check'"
	// make check's own step in run.sh, from its first line
	fixtureMakeCheckStart = "(cd $BUILD_HOME/sidecar/v${GO_MOD_VERSION} &&"
)

// The fixture's environment turns cgo off for every step, where run.sh turns it off only for sn's CLI
// cross builds (sn_cli_release). Its make check therefore runs with the host's own cgo, as the
// release's does, so a test that fails only with cgo stops here and not after both tags exist. The
// steps after it get the fixture's setting back.
const (
	fixtureMakeCheckCgo = "unset CGO_ENABLED\n"
	fixtureStepsCgo     = "export CGO_ENABLED=0\n"
)

// run.sh's own blocks, start and end, in the order it runs them. operator-core's follows connect's,
// since sidecar requires its tag (owner decision 251), and proxy's comes before sdk's, whose hotspot
// proxy imports it.
var fixtureRegions = [][2]string{
	{"(cd $BUILD_HOME/glog &&\n    go_mod_edit_module", "error_trap 'glog push branch'"},
	{"(cd $BUILD_HOME/quic-go &&\n    go_mod_edit_module", "error_trap 'quic-go push branch'"},
	{"(cd $BUILD_HOME/userwireguard &&\n    go_mod_edit_module", "error_trap 'userwireguard push branch'"},
	{"(cd $BUILD_HOME/goidenticons &&\n    go_mod_edit_module", "error_trap 'goidenticons push branch'"},
	{"(cd $BUILD_HOME/connect &&\n    go_mod_edit_module", "error_trap 'connect push branch'"},
	{"(cd $BUILD_HOME/operator-core &&\n    go_edit_require_subpackages", "error_trap 'operator-core push branch'"},
	{"(cd $BUILD_HOME/proxy &&\n    go_mod_edit_module", "error_trap 'proxy push branch'"},
	{"(cd $BUILD_HOME/sidecar &&\n    sidecar_release_edit)", fixtureSidecarRegionEnd},
	{"(cd $BUILD_HOME/sdk/build &&\n    go_mod_edit_gvisor", "error_trap 'sdk push branch'"},
}

const fixtureHarness = `
set -u
eval "$1"
error_trap () {
    code=$?
    if [ $code != 0 ]; then
        print -u2 -- "fixture step failed ($code): $1"
        exit $code
    fi
}
go_mod_edit_gvisor () { return 0 }
npm_fork_update () { return 0 }
# go_mod_settle asks origin for the release before this one and builds a project outside with each version. Here the
# scratch module is that project. go_module_check_test.go tests the real function and where run.sh calls it.
go_mod_settle () { return 0 }
# connect's region checks that its provider scripts moved with the module, which is another test's matter
provider_release_scripts=()
require_build_artifacts () { return 0 }
git_commit () {
    git add . &&
    if ! (git diff --quiet && git diff --cached --quiet); then
        git commit -q -m "${EXTERNAL_WARP_VERSION}"
    fi
}
release_git_tag () {
    git tag -a "$1" -m "$1" "$2" &&
    SIDECAR_FIXTURE_PUBLISH_TAG="$1" SIDECAR_FIXTURE_PUBLISH_REPOSITORY="$PWD" \
        "$FIXTURE_BINARY" -test.run='^TestFixturePublishesATag$'
}
eval "$2"
`

// One run: copies of the repositories, a proxy and an empty module cache.
type releaseFixture struct {
	t         *testing.T
	root      string
	buildHome string
	proxy     *fileProxy
	// the go environment every step and check runs under
	environment []string
	// whether the release runs on to run.sh's make check, which reads the real tree's siblings
	makeCheck bool
	// the commands beside ur that were built for Linux, by import path
	linuxCommands []string
}

// The module cache's download directory, which the proxy falls back on for third-party modules.
func fixtureRealCache(t *testing.T) string {
	t.Helper()
	command := exec.Command("go", "env", "GOMODCACHE")
	command.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(strings.TrimSpace(string(output)), "cache", "download")
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	root := t.TempDir()
	proxy := &fileProxy{directory: filepath.Join(root, "tags")}
	if err := os.MkdirAll(proxy.directory, 0o755); err != nil {
		t.Fatal(err)
	}
	// The go command leaves the module cache's directories read-only, and make check's rules run go
	// with GOFLAGS of their own, without -modcacherw, so the temporary directory could not be removed.
	// Cleanups run last first, so this opens the directories before t.TempDir's removal.
	modcache := filepath.Join(root, "modcache")
	t.Cleanup(func() {
		filepath.WalkDir(modcache, func(walkPath string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				os.Chmod(walkPath, 0o755)
			}
			return nil
		})
	})
	return &releaseFixture{
		t:         t,
		root:      root,
		buildHome: filepath.Join(root, "work"),
		proxy:     proxy,
		environment: append(os.Environ(),
			"GOWORK=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOENV=off", "CGO_ENABLED=0",
			// -modcacherw only so the temp directory can be removed afterwards
			"GOFLAGS=-mod=mod -modcacherw",
			"GOPROXY="+proxy.url()+",file://"+fixtureRealCache(t),
			"GOMODCACHE="+modcache,
			"GONOPROXY=", "GOPRIVATE=", "GONOSUMDB=", "GONOSUMCHECK=1", "GOVCS=*:off",
		),
	}
}

// Commits directory as the repository's start, on the version branch, keeping what its own
// .gitignore would hide: the copy must equal the tracked tree it came from. The start is named main
// too, as the release host's clone has main below the version branch run.sh cuts, so sidecar's make
// check reads connect's release edit against the commit it started from, as X9 does (QD-1045).
func (self *releaseFixture) commitCopy(directory string) {
	self.t.Helper()
	runGit(self.t, directory, "init", "-q", "-b", "v"+fixtureExternalVersion)
	runGit(self.t, directory, "config", "user.name", "Build Harness Test")
	runGit(self.t, directory, "config", "user.email", "build-harness-test@example.invalid")
	runGit(self.t, directory, "config", "core.excludesFile", "/dev/null")
	runGit(self.t, directory, "add", "-f", ".")
	runGit(self.t, directory, "commit", "-q", "-m", "main")
	runGit(self.t, directory, "branch", "main")
}

// Each copy names its start main beside the version branch it is on, as the release host's clone does,
// so check/'s X9, which fails a connect with no main (REPO-M0-04), compares connect's release edit
// against where it began rather than failing the real run's make check (QD-1045).
func TestFixtureCopiesNameTheirStartMain(t *testing.T) {
	fixture := newReleaseFixture(t)
	fixture.write("glog", map[string]string{"go.mod": "module github.com/urnetwork/glog\n\ngo 1.27.3\n", "glog.go": "package glog\n"})
	directory := filepath.Join(fixture.buildHome, "glog")
	if branch := runGit(t, directory, "branch", "--show-current"); branch != "v"+fixtureExternalVersion {
		t.Errorf("the copy is on %q, not the version branch", branch)
	}
	mainCommit := runGit(t, directory, "rev-parse", "--verify", "refs/heads/main^{commit}")
	if headCommit := runGit(t, directory, "rev-parse", "HEAD"); mainCommit != headCommit {
		t.Errorf("main is %s, and the copy's start is %s", mainCommit, headCommit)
	}
}

// Where a repository's checkout is: a populated submodule of this repository on the release host,
// and otherwise the sibling of this repository, as in the monoroot.
func fixtureCheckout(t *testing.T, name string) string {
	t.Helper()
	build := filepath.Dir(rolloutRoot(t))
	for _, candidate := range []string{filepath.Join(build, name), filepath.Join(filepath.Dir(build), name)} {
		if _, err := os.Stat(filepath.Join(candidate, "go.mod")); err == nil {
			return candidate
		}
	}
	t.Fatalf("no checkout of %s beside %s", name, build)
	return ""
}

// Copies a repository's HEAD into the work tree with its own new history, so its tags stay local.
func (self *releaseFixture) archive(name string) {
	self.t.Helper()
	destination := filepath.Join(self.buildHome, name)
	if err := os.MkdirAll(destination, 0o755); err != nil {
		self.t.Fatal(err)
	}
	command := exec.Command("sh", "-c", `git -C "$1" archive HEAD | tar -x -C "$2"`, "fixture-archive", fixtureCheckout(self.t, name), destination)
	// sidecar's handoff/ holds 3.9 GB in git-lfs, which no test reads: their pointers are enough
	command.Env = append(os.Environ(), "GIT_LFS_SKIP_SMUDGE=1")
	if output, err := command.CombinedOutput(); err != nil {
		self.t.Fatalf("archive %s: %v\n%s", name, err, output)
	}
	self.commitCopy(destination)
}

// Writes a small repository in place of a real one, for the runs that plant a failure.
func (self *releaseFixture) write(name string, files map[string]string) {
	self.t.Helper()
	self.commitCopy(self.writeFiles(name, files))
}

// Adds files to a repository write made, in a commit of their own.
func (self *releaseFixture) add(name string, files map[string]string) {
	self.t.Helper()
	destination := self.writeFiles(name, files)
	runGit(self.t, destination, "add", "-f", ".")
	runGit(self.t, destination, "commit", "-q", "-m", "add")
}

// Writes files into the copy called name, and answers its directory.
func (self *releaseFixture) writeFiles(name string, files map[string]string) string {
	self.t.Helper()
	destination := filepath.Join(self.buildHome, name)
	for file, content := range files {
		filePath := filepath.Join(destination, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
			self.t.Fatal(err)
		}
		if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
			self.t.Fatal(err)
		}
	}
	return destination
}

// run.sh's regions, as one script. With withMakeCheck, sidecar's region runs on through run.sh's
// make check: a failure only the moved module shows would otherwise come after both tags exist, and
// burn the version, so the fixture meets it first, where nothing is lost.
func fixtureRegionSource(t *testing.T, withMakeCheck bool) string {
	t.Helper()
	var source strings.Builder
	for _, region := range fixtureRegions {
		end := region[1]
		if withMakeCheck && end == fixtureSidecarRegionEnd {
			end = fixtureMakeCheckEnd
		}
		text := componentRegion(t, region[0], end)
		if end == fixtureMakeCheckEnd {
			if strings.Count(text, fixtureMakeCheckStart) != 1 {
				t.Fatalf("sidecar's region holds %d of make check's step %q", strings.Count(text, fixtureMakeCheckStart), fixtureMakeCheckStart)
			}
			text = strings.Replace(text, fixtureMakeCheckStart, fixtureMakeCheckCgo+fixtureMakeCheckStart, 1)
		}
		source.WriteString(text)
		source.WriteString(end + "\n")
		if end == fixtureMakeCheckEnd {
			source.WriteString(fixtureStepsCgo)
		}
	}
	return source.String()
}

// Runs the release over the copies. patch, when given, plants a change in the functions' text.
func (self *releaseFixture) release(patch func(string) string) (string, error) {
	self.t.Helper()
	var functions strings.Builder
	for _, name := range fixtureFunctionNames {
		functions.WriteString(runFunction(self.t, name))
	}
	source := functions.String()
	if patch != nil {
		source = patch(source)
	}
	binary, err := os.Executable()
	if err != nil {
		self.t.Fatal(err)
	}
	command := exec.Command("zsh", "-c", fixtureHarness, "sidecar-release-fixture", source, fixtureRegionSource(self.t, self.makeCheck))
	command.Dir = self.buildHome
	command.Env = append(slices.Clone(self.environment),
		"BUILD_HOME="+self.buildHome, "BUILD_SED="+sidecarTestSed(self.t), "FIXTURE_BINARY="+binary,
		"EXTERNAL_WARP_VERSION="+fixtureExternalVersion, "WARP_VERSION="+fixtureInternalVersion,
		"GO_MOD_VERSION=2026", "GO_MOD_SUFFIX=/v2026", fixturePublishProxyName+"="+self.proxy.directory)
	output, err := command.CombinedOutput()
	return string(output), err
}

// Not a test of its own: a shell step calls back into this binary, so a tag reaches the proxy before
// the next module tidies against it. Go looks for a tag's module in the major version's directory,
// then in the directory the tag names, which is where a repository with no fork keeps it.
func TestFixturePublishesATag(t *testing.T) {
	tag := os.Getenv(fixturePublishTagName)
	if tag == "" {
		t.Skip("only a fixture step calls this")
	}
	repository := os.Getenv(fixturePublishRepositoryName)
	prefix, version := path.Split(tag)
	commit := runGit(t, repository, "rev-parse", "refs/tags/"+tag+"^{commit}")
	directory := strings.TrimSuffix(prefix, "/")
	if exec.Command("git", "-C", repository, "cat-file", "-e", commit+":"+prefix+"v2026/go.mod").Run() == nil {
		directory = prefix + "v2026"
	}
	proxy := &fileProxy{directory: os.Getenv(fixturePublishProxyName)}
	if _, err := proxy.publish(repository, commit, directory, version); err != nil {
		t.Fatal(err)
	}
}

// Runs the go command in directory, with the fixture's environment and any extra.
func (self *releaseFixture) goCommand(directory string, extra []string, arguments ...string) (string, error) {
	command := exec.Command("go", arguments...)
	command.Dir = directory
	command.Env = append(slices.Clone(self.environment), extra...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("go %s: %w\n%s", strings.Join(arguments, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// go list -m all in directory. -e because the go command asks the proxy for a .info it does not need
// here, and the real cache holds only the .mod of a module nothing compiles. The proxy stays offline
// on purpose: a network fallback could resolve a path the rewrite got wrong, and pass. A module that
// does not resolve still prints its path, which is what the checks read.
func (self *releaseFixture) moduleList(directory string) (string, error) {
	return self.goCommand(directory, nil, "list", "-e", "-m", "all")
}

// §4.9: the modules go list -m all shows hold one root path, the versioned one, and neither the
// unversioned path nor the one a misordered rewrite writes.
func sidecarPathFindings(label string, moduleList string) []string {
	findings := []string{}
	roots := 0
	for _, line := range strings.Split(moduleList, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch modulePath := fields[0]; {
		case modulePath == fixtureSidecarRoot:
			roots += 1
		case modulePath == sidecarRootModule, modulePath == smtpproofModule:
			findings = append(findings, fmt.Sprintf("%s: the unversioned %s is in the graph", label, modulePath))
		case strings.HasPrefix(modulePath, fixtureSidecarRoot+"/"):
			findings = append(findings, fmt.Sprintf("%s: %s is in the graph, and a rewrite wrote it", label, modulePath))
		}
	}
	if roots != 1 {
		findings = append(findings, fmt.Sprintf("%s: the graph holds %s %d times, want once", label, fixtureSidecarRoot, roots))
	}
	return findings
}

// §4.9: the program listing protoregistry.GlobalFiles names each descriptor once. A descriptor that
// a second module identity registers panics at init under the policy the caller sets, before this
// listing exists, which fixtureDescriptorFindings reports.
func descriptorListingFindings(listing string, wantPaths []string) []string {
	findings := []string{}
	lines := strings.Fields(listing)
	for _, want := range wantPaths {
		if count := strings.Count("\n"+strings.Join(lines, "\n")+"\n", "\n"+want+"\n"); count != 1 {
			findings = append(findings, fmt.Sprintf("%s is registered %d times, want once", want, count))
		}
	}
	return findings
}

// The package paths and registered names of the module's .proto files, by §4.9's naming.
func (self *releaseFixture) protoPaths() []string {
	self.t.Helper()
	module := filepath.Join(self.buildHome, "sidecar", "v2026")
	names := []string{}
	for _, pattern := range []string{"protocol/*.proto", "protocol/bridge/*.proto"} {
		matches, err := filepath.Glob(filepath.Join(module, filepath.FromSlash(pattern)))
		if err != nil {
			self.t.Fatal(err)
		}
		for _, match := range matches {
			relative, err := filepath.Rel(module, match)
			if err != nil {
				self.t.Fatal(err)
			}
			names = append(names, filepath.ToSlash(relative))
		}
	}
	return names
}

// The first <svc>service package at the tag.
func (self *releaseFixture) enginePackage() string {
	self.t.Helper()
	matches, err := filepath.Glob(filepath.Join(self.buildHome, "sidecar", "v2026", "*service"))
	if err != nil {
		self.t.Fatal(err)
	}
	slices.Sort(matches)
	if len(matches) == 0 {
		self.t.Fatal("no <svc>service package at the tag, and §4.9's fixture imports one")
	}
	return filepath.Base(matches[0])
}

// The module versions root's go.mod selects for protobuf, so a scratch module takes the same one.
func (self *releaseFixture) protobufVersion() string {
	self.t.Helper()
	data, err := os.ReadFile(filepath.Join(self.buildHome, "sidecar", "v2026", "go.mod"))
	if err != nil {
		self.t.Fatal(err)
	}
	match := regexp.MustCompile(`google\.golang\.org/protobuf (v[^ \n]+)`).FindSubmatch(data)
	if match == nil {
		self.t.Fatal("the root's go.mod requires no protobuf")
	}
	return string(match[1])
}

// A consumer with no replace line: it imports the root, protocol and an engine package at the tag,
// and a second main lists what registered.
func (self *releaseFixture) scratchFindings() []string {
	self.t.Helper()
	findings := []string{}
	scratch := filepath.Join(self.root, "scratch")
	files := map[string]string{
		"go.mod": fmt.Sprintf("module fixture.example/scratch\n\ngo 1.27.3\n\nrequire (\n\t%s v%s\n\t%s v%s\n\tgoogle.golang.org/protobuf %s\n)\n",
			fixtureSidecarRoot, fixtureExternalVersion, fixtureConnectRoot, fixtureExternalVersion, self.protobufVersion()),
		"main.go": fmt.Sprintf("package main\n\nimport (\n\t_ %q\n\t_ %q\n\t_ %q\n)\n\nfunc main() {}\n",
			fixtureSidecarRoot, fixtureSidecarRoot+"/protocol", fixtureSidecarRoot+"/"+self.enginePackage()),
		"descriptors/main.go": fmt.Sprintf(`package main

import (
	"fmt"

	_ %q
	_ %q
	_ %q
	_ %q
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

func main() {
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		fmt.Println(file.Path())
		return true
	})
}
`, fixtureSidecarRoot, fixtureSidecarRoot+"/protocol", fixtureSidecarRoot+"/protocol/bridge", fixtureConnectRoot+"/protocol"),
	}
	for name, content := range files {
		filePath := filepath.Join(scratch, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
			self.t.Fatal(err)
		}
		if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
			self.t.Fatal(err)
		}
	}
	if _, err := self.goCommand(scratch, nil, "mod", "tidy"); err != nil {
		return append(findings, fmt.Sprintf("the scratch module does not resolve at the tag: %v", err))
	}
	if _, err := self.goCommand(scratch, nil, "build", "-trimpath", "-o", filepath.Join(self.root, "scratch-bin"), "."); err != nil {
		return append(findings, fmt.Sprintf("the scratch module does not build at the tag: %v", err))
	}
	moduleList, err := self.moduleList(scratch)
	if err != nil {
		return append(findings, fmt.Sprintf("go list -m all in the scratch module: %v", err))
	}
	findings = append(findings, sidecarPathFindings("the scratch module", moduleList)...)
	return append(findings, self.descriptorFindings(scratch, "./descriptors", self.protoPaths())...)
}

// Runs the listing program in module under the panic policy.
func (self *releaseFixture) descriptorFindings(module string, packagePath string, wantPaths []string) []string {
	self.t.Helper()
	listing, err := self.goCommand(module, []string{"GOLANG_PROTOBUF_REGISTRATION_CONFLICT=panic"}, "run", "-trimpath", packagePath)
	if err != nil {
		return []string{fmt.Sprintf("the descriptor program failed, which a descriptor registered twice does: %v", err)}
	}
	return descriptorListingFindings(listing, wantPaths)
}

// The commands beside ur in its module, such as ur-unlock, which the Linux desktop packages carry: each builds for
// Linux at the tags with build-linux.sh's flags, whatever system releases. ur itself is built above.
func (self *releaseFixture) linuxCommandFindings(module string) []string {
	self.t.Helper()
	linux := []string{"GOOS=linux", "GOARCH=amd64"}
	listing, err := self.goCommand(module, linux, "list", "-e", "-f", `{{if eq .Name "main"}}{{.ImportPath}}{{end}}`, "./...")
	if err != nil {
		return []string{fmt.Sprintf("the commands of ur's module do not list: %v", err)}
	}
	findings := []string{}
	for _, command := range strings.Fields(listing) {
		if command == fixtureCli+"/ur" {
			continue
		}
		self.linuxCommands = append(self.linuxCommands, command)
		if _, err := self.goCommand(module, linux, "build", "-trimpath", "-ldflags", "-s -w", "-o", os.DevNull, command); err != nil {
			findings = append(findings, fmt.Sprintf("%s does not build for Linux at the tags: %v", command, err))
		}
	}
	return findings
}

// ur from a copy of cli/ with its replaces stripped: it builds at the tags, prints the release's
// version, and shows one root path.
func (self *releaseFixture) urFindings() []string {
	self.t.Helper()
	findings := []string{}
	source := filepath.Join(self.buildHome, "sidecar", "cli")
	copied := filepath.Join(self.root, "ur")
	if output, err := exec.Command("cp", "-R", source, copied).CombinedOutput(); err != nil {
		self.t.Fatalf("copy cli: %v\n%s", err, output)
	}
	edits, err := self.goCommand(copied, nil, "mod", "edit", "-json")
	if err != nil {
		self.t.Fatal(err)
	}
	arguments := []string{"mod", "edit"}
	for _, match := range regexp.MustCompile(`"Old": \{\s*"Path": "([^"]+)"`).FindAllStringSubmatch(edits, -1) {
		arguments = append(arguments, "-dropreplace="+match[1])
	}
	if len(arguments) > 2 {
		if _, err := self.goCommand(copied, nil, arguments...); err != nil {
			self.t.Fatal(err)
		}
	}
	binary := filepath.Join(self.root, "ur-bin")
	if _, err := self.goCommand(copied, nil, "build", "-trimpath", "-o", binary, "./ur"); err != nil {
		return append(findings, fmt.Sprintf("ur does not build from cli/ at the tags: %v", err))
	}
	output, err := exec.Command(binary, "--version").CombinedOutput()
	if err != nil {
		findings = append(findings, fmt.Sprintf("ur --version failed: %v\n%s", err, output))
	} else if want := "ur " + fixtureInternalVersion + "\n"; string(output) != want {
		findings = append(findings, fmt.Sprintf("ur --version prints %q, want %q", output, want))
	}
	findings = append(findings, self.linuxCommandFindings(copied)...)
	moduleList, err := self.moduleList(copied)
	if err != nil {
		return append(findings, fmt.Sprintf("go list -m all in ur's module: %v", err))
	}
	if !strings.Contains(moduleList, fixtureSmtpproof+" ") {
		findings = append(findings, fmt.Sprintf("ur's graph holds no %s", fixtureSmtpproof))
	}
	return append(findings, sidecarPathFindings("ur's module", moduleList)...)
}

// Each of sdk's four modules at its tag.
func (self *releaseFixture) sdkFindings() []string {
	self.t.Helper()
	findings := []string{}
	for _, module := range []string{"v2026", "build", "cgo", "js"} {
		directory := filepath.Join(self.buildHome, "sdk", module)
		graph, err := self.goCommand(directory, nil, "mod", "graph")
		if err != nil {
			findings = append(findings, fmt.Sprintf("go mod graph in sdk's %s: %v", module, err))
			continue
		}
		// every device proves its own outside mail (owner decision 1214), so all four hold the prover beside the root
		for _, sidecarModule := range []string{fixtureSidecarRoot, fixtureSmtpproof} {
			if !strings.Contains(graph, sidecarModule+"@v"+fixtureExternalVersion) {
				findings = append(findings, fmt.Sprintf("sdk's %s does not require %s's tag", module, sidecarModule))
			}
		}
		// the desktop C library alone links ur's daemon (owner decisions 1226, 1227). Its main and its exports import C,
		// so this one build has the host's cgo, which the fixture's environment turns off.
		if module == "cgo" {
			if _, err := self.goCommand(directory, []string{"CGO_ENABLED=1"}, "build", "-o", os.DevNull, "."); err != nil {
				findings = append(findings, fmt.Sprintf("sdk's cgo does not build over sidecar/cli at the tags: %v", err))
			}
		}
	}
	return findings
}

// QD-920: third_party/ stays at the sidecar tree's top beside v2026/, and every module of the
// repository replaces each fork there, the root's from v2026/ and cli's and mlsinterop's as
// ../third_party/X, smtpproof's from smtpproof/v2026/ as ../../third_party/X, each reaching a go.mod
// of the fork's path. A tree with no fork in third_party/ would pass this in silence, so it is one.
func (self *releaseFixture) forkFindings() []string {
	self.t.Helper()
	top := filepath.Join(self.buildHome, "sidecar")
	type goModJson struct {
		Module struct {
			Path string
		}
		Replace []struct {
			Old struct {
				Path string
			}
			New struct {
				Path    string
				Version string
			}
		}
	}
	read := func(directory string) (*goModJson, error) {
		output, err := self.goCommand(directory, nil, "mod", "edit", "-json")
		if err != nil {
			return nil, err
		}
		file := &goModJson{}
		if err := json.Unmarshal([]byte(output), file); err != nil {
			return nil, err
		}
		return file, nil
	}
	// the forks where the release should leave them, and where the step before QD-920 moved them
	forkGoMods := []string{}
	for _, pattern := range []string{"third_party/*/go.mod", "v2026/third_party/*/go.mod"} {
		matches, err := filepath.Glob(filepath.Join(top, filepath.FromSlash(pattern)))
		if err != nil {
			self.t.Fatal(err)
		}
		forkGoMods = append(forkGoMods, matches...)
	}
	if len(forkGoMods) == 0 {
		return []string{"the sidecar tree holds no module in third_party/, so nothing shows the release keeps one"}
	}
	// each fork's directory in third_party/, by its module path
	forkDirectories := map[string]string{}
	for _, forkGoMod := range forkGoMods {
		file, err := read(filepath.Dir(forkGoMod))
		if err != nil {
			return []string{fmt.Sprintf("third_party/%s: %v", filepath.Base(filepath.Dir(forkGoMod)), err)}
		}
		forkDirectories[file.Module.Path] = filepath.Base(filepath.Dir(forkGoMod))
	}
	findings := []string{}
	for _, module := range fixtureReleaseModules {
		directory := filepath.Join(top, filepath.FromSlash(module.name))
		file, err := read(directory)
		if err != nil {
			findings = append(findings, fmt.Sprintf("%s: %v", module.name, err))
			continue
		}
		targets := map[string]string{}
		for _, replace := range file.Replace {
			targets[replace.Old.Path] = strings.TrimSpace(replace.New.Path + " " + replace.New.Version)
		}
		for _, forkPath := range slices.Sorted(maps.Keys(forkDirectories)) {
			want := module.climbs + "third_party/" + forkDirectories[forkPath]
			target, found := targets[forkPath]
			if !found {
				findings = append(findings, fmt.Sprintf("%s: no replace of %s", module.name, forkPath))
				continue
			}
			if target != want {
				findings = append(findings, fmt.Sprintf("%s: replace %s => %s, and the release's is %s", module.name, forkPath, target, want))
			}
			forkDirectory := filepath.Join(directory, filepath.FromSlash(target))
			if _, err := os.Stat(filepath.Join(forkDirectory, "go.mod")); err != nil {
				findings = append(findings, fmt.Sprintf("%s: replace %s => %s reaches no go.mod", module.name, forkPath, target))
				continue
			}
			if forkFile, err := read(forkDirectory); err != nil {
				findings = append(findings, fmt.Sprintf("%s: replace %s => %s: %v", module.name, forkPath, target, err))
			} else if forkFile.Module.Path != forkPath {
				findings = append(findings, fmt.Sprintf("%s: replace %s => %s reaches the module %s", module.name, forkPath, target, forkFile.Module.Path))
			}
		}
	}
	switch _, err := os.Stat(filepath.Join(top, "v2026", "third_party")); {
	case err == nil:
		findings = append(findings, "v2026/third_party: the forks moved into the root module's tree")
	case !errors.Is(err, fs.ErrNotExist):
		findings = append(findings, fmt.Sprintf("v2026/third_party: %v", err))
	}
	return findings
}

// Everything §4.9's fixture line shows, and where the release left third_party/.
func (self *releaseFixture) findings() []string {
	self.t.Helper()
	findings := self.forkFindings()
	findings = append(findings, self.scratchFindings()...)
	findings = append(findings, self.urFindings()...)
	return append(findings, self.sdkFindings()...)
}

// The real repositories at HEAD, through the real release code.
func TestSidecarReleaseFixture(t *testing.T) {
	fixture := newReleaseFixture(t)
	for _, name := range []string{"glog", "quic-go", "userwireguard", "goidenticons", "connect", "operator-core", "proxy", "sidecar", "sdk"} {
		fixture.archive(name)
	}
	fixture.makeCheck = true
	// go_mod_edit_gvisor is a stand-in here, so the local replace stays and must resolve. make check
	// compares against server's requirements and holds toRelease to run.sh's functions, which the
	// release host's $BUILD_HOME holds as server/ and all/. It also tests sidecarctl, which no
	// release edit touches and which replaces warp with the checkout beside sidecar (C-23), which
	// the release host pulls and never moves.
	for link, target := range map[string]string{"gvisor": fixtureCheckout(t, "gvisor"), "server": fixtureCheckout(t, "server"), "warp": fixtureCheckout(t, "warp"), "all": rolloutRoot(t)} {
		if err := os.Symlink(target, filepath.Join(fixture.buildHome, link)); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := fixture.release(nil); err != nil {
		t.Fatalf("the release step failed: %v\n%s", err, output)
	}
	for _, finding := range fixture.findings() {
		t.Error(finding)
	}
	// each command beside ur that the module lists was built; the Linux packages carry this one
	if !slices.Contains(fixture.linuxCommands, fixtureCli+"/ur-unlock") {
		t.Errorf("the commands beside ur are %q, which leaves ur-unlock out", fixture.linuxCommands)
	}
}

// Small repositories of the real names, so a planted run takes seconds and the same path through
// the same code as the real one.
func newSmallReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	fixture := newReleaseFixture(t)
	fixture.write("glog", map[string]string{"go.mod": "module github.com/urnetwork/glog\n\ngo 1.27.3\n", "glog.go": "package glog\n"})
	fixture.write("goidenticons", map[string]string{"go.mod": "module github.com/urnetwork/goidenticons\n\ngo 1.27.3\n", "identicon.go": "package goidenticons\n"})
	// every later module's edit requires these at the release, whether or not the module imports them
	fixture.write("quic-go", map[string]string{"go.mod": "module github.com/urnetwork/quic-go\n\ngo 1.27.3\n", "quic.go": "package quic\n"})
	fixture.write("userwireguard", map[string]string{"go.mod": "module github.com/urnetwork/userwireguard\n\ngo 1.27.3\n", "wireguard.go": "package userwireguard\n"})
	fixture.write("proxy", map[string]string{
		"go.mod":   "module github.com/urnetwork/proxy\n\ngo 1.27.3\n\nrequire (\n\tgithub.com/urnetwork/connect v0.0.0\n\tgithub.com/urnetwork/userwireguard v0.0.0\n)\n\nreplace github.com/urnetwork/connect => ../connect\n\nreplace github.com/urnetwork/glog => ../glog\n\nreplace github.com/urnetwork/userwireguard => ../userwireguard\n",
		"proxy.go": "package proxy\n\nimport (\n\t_ \"github.com/urnetwork/connect\"\n\t_ \"github.com/urnetwork/userwireguard\"\n)\n",
	})
	fixture.write("connect", map[string]string{
		"go.mod":               "module github.com/urnetwork/connect\n\ngo 1.27.3\n\nrequire github.com/urnetwork/glog v0.0.0\n\nreplace github.com/urnetwork/glog => ../glog\n",
		"connect.go":           "package connect\n\nimport _ \"github.com/urnetwork/glog\"\n",
		"protocol/protocol.go": "package protocol\n",
		"sctp/go.mod":          "module github.com/pion/sctp\n\ngo 1.27.3\n",
	})
	fixture.write("operator-core", map[string]string{
		"go.mod":               "module github.com/urnetwork/operator-core\n\ngo 1.27.3\n\nrequire github.com/urnetwork/connect v0.0.0\n\nreplace github.com/urnetwork/connect => ../connect\n\nreplace github.com/urnetwork/glog => ../glog\n",
		"operator.go":          "package operator\n\nimport _ \"github.com/urnetwork/connect\"\n",
		"coretest/go.mod":      "module github.com/urnetwork/operator-core/coretest\n\ngo 1.27.3\n\nrequire github.com/urnetwork/operator-core v0.0.0\n\nreplace github.com/urnetwork/operator-core => ..\n\nreplace github.com/urnetwork/connect => ../../connect\n\nreplace github.com/urnetwork/glog => ../../glog\n",
		"coretest/coretest.go": "package coretest\n\nimport _ \"github.com/urnetwork/operator-core\"\n",
	})
	// The fork: the root requires its upstream release and every module of the repository replaces
	// it with third_party/fork, the root from ./, the nested modules from ../ and sdk's from beside
	// sidecar, as the real tree does go-smtp. The proxy serves the upstream release, which a consumer
	// with no replace links, as the real cache serves upstream go-smtp.
	forkFiles := map[string]string{
		"go.mod":  "module " + fixtureForkModule + "\n\ngo 1.27.3\n",
		"fork.go": "package fork\n",
	}
	upstream := filepath.Join(fixture.root, "upstream")
	if err := os.MkdirAll(upstream, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range forkFiles {
		if err := os.WriteFile(filepath.Join(upstream, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fixture.commitCopy(upstream)
	if _, err := fixture.proxy.publish(upstream, "HEAD", "", fixtureForkVersion); err != nil {
		t.Fatal(err)
	}
	forkReplace := func(climb string) string {
		return "\nreplace " + fixtureForkModule + " => " + climb + "third_party/fork\n"
	}
	sidecarFiles := map[string]string{}
	for name, content := range sidecarReleaseTreeFiles {
		sidecarFiles[name] = content
	}
	for name, content := range forkFiles {
		sidecarFiles["third_party/fork/"+name] = content
	}
	sidecarFiles["protocol/protocol.go"] = "package protocol\n\nimport _ \"google.golang.org/protobuf/proto\"\n"
	sidecarFiles["protocol/bridge/bridge.go"] = "package bridge\n"
	sidecarFiles["dnsservice/doc.go"] = "package dnsservice\n"
	sidecarFiles["fork.go"] = "package sidecar\n\nimport _ \"" + fixtureForkModule + "\"\n"
	sidecarFiles["go.mod"] = strings.Replace(sidecarFiles["go.mod"], "\tgithub.com/urnetwork/glog v0.0.0\n", "\tgithub.com/urnetwork/glog v0.0.0\n\t"+fixtureForkModule+" "+fixtureForkVersion+"\n\tgoogle.golang.org/protobuf v1.36.11\n", 1) + forkReplace("./")
	for _, nested := range []string{"smtpproof", "cli", "mlsinterop"} {
		sidecarFiles[nested+"/go.mod"] += forkReplace("../")
	}
	// mlsinterop's tests reach the root, as the real peers' do, so its tidy needs the fork too
	sidecarFiles["mlsinterop/go.mod"] += "\nrequire github.com/urnetwork/sidecar v0.0.0\n"
	sidecarFiles["mlsinterop/peer_test.go"] = "package mlsinterop\n\nimport _ \"github.com/urnetwork/sidecar\"\n"
	sidecarFiles["cli/program.go"] = `package cli

import (
	"fmt"

	"github.com/urnetwork/sidecar"
	_ "github.com/urnetwork/sidecar/smtpproof"
)

func Main() {
	fmt.Printf("ur %s\n", sidecar.Version)
}
`
	sidecarFiles["cli/ur/main.go"] = `package main

import "github.com/urnetwork/sidecar/cli"

func main() {
	cli.Main()
}
`
	fixture.write("sidecar", sidecarFiles)
	sdkRequires := "require (\n\tgithub.com/urnetwork/connect v0.0.0\n\tgithub.com/urnetwork/glog v0.0.0\n\tgithub.com/urnetwork/goidenticons v0.0.0\n\tgithub.com/urnetwork/sidecar v0.0.0\n\tgithub.com/urnetwork/sidecar/smtpproof v0.0.0\n)\n"
	sdkReplaces := func(climb string) string {
		return fmt.Sprintf("\nreplace github.com/urnetwork/connect => %[1]sconnect\n\nreplace github.com/urnetwork/glog => %[1]sglog\n\nreplace github.com/urnetwork/goidenticons => %[1]sgoidenticons\n\nreplace github.com/urnetwork/sidecar => %[1]ssidecar\n\nreplace github.com/urnetwork/sidecar/smtpproof => %[1]ssidecar/smtpproof\n", climb) +
			forkReplace(climb+"sidecar/")
	}
	sdkImports := "package sdk\n\nimport (\n\t_ \"github.com/urnetwork/connect\"\n\t_ \"github.com/urnetwork/glog\"\n\t_ \"github.com/urnetwork/goidenticons\"\n\t_ \"github.com/urnetwork/sidecar\"\n\t_ \"github.com/urnetwork/sidecar/smtpproof\"\n)\n\nconst Version string = \"\"\n"
	sdkNested := func(name string) string {
		return "module github.com/urnetwork/sdk/" + name + "\n\ngo 1.27.3\n\nrequire github.com/urnetwork/sdk v0.0.0\n\n" + sdkRequires + "\nreplace github.com/urnetwork/sdk => ..\n" + sdkReplaces("../../")
	}
	// cgo links sidecar's cli beside its checkout, an untagged module that its require and replace reach in place (owner
	// decisions 1226, 1227).
	cgoCli := "\nrequire github.com/urnetwork/sidecar/cli v0.0.0\n\nreplace github.com/urnetwork/sidecar/cli => ../../sidecar/cli\n"
	// cgo's tests import a package of cgo's own, as the real cgo's import abitest (QD-844), and js's main
	// one of js's own, as the real sidecarwasm imports sidecarworker. Neither module is tagged, so both
	// paths stay unversioned through the root's rewrite, or cgo's tidy stops the release after sdk's tag
	// (QD-1004).
	fixture.write("sdk", map[string]string{
		"go.mod":              "module github.com/urnetwork/sdk\n\ngo 1.27.3\n\n" + sdkRequires + sdkReplaces("../"),
		"sdk.go":              sdkImports,
		"build/go.mod":        sdkNested("build"),
		"build/main.go":       "package main\n\nimport _ \"github.com/urnetwork/sdk\"\n\nfunc main() {}\n",
		"cgo/go.mod":          sdkNested("cgo") + cgoCli,
		"cgo/main.go":         "package main\n\nimport (\n\t_ \"github.com/urnetwork/sdk\"\n\t_ \"github.com/urnetwork/sidecar/cli\"\n)\n\nfunc main() {}\n",
		"cgo/abitest/doc.go":  "package abitest\n",
		"cgo/main_test.go":    "package main\n\nimport _ \"" + fixtureSdkCgoAbitest + "\"\n",
		"js/go.mod":           sdkNested("js"),
		"js/main.go":          "package main\n\nimport (\n\t_ \"github.com/urnetwork/sdk\"\n\t_ \"github.com/urnetwork/sdk/js/worker\"\n\t_ \"github.com/urnetwork/sidecar/smtpproof\"\n)\n\nfunc main() {}\n",
		"js/worker/worker.go": "package worker\n",
	})
	return fixture
}

// The real run's script holds run.sh's own make check between sidecar's tags and sdk's first edit,
// and a planted run's does not, since a small tree holds nothing for it to read.
func TestFixtureRunsRunShsMakeCheckAfterSidecarsTags(t *testing.T) {
	withMakeCheck := fixtureRegionSource(t, true)
	publish := strings.Index(withMakeCheck, "sidecar_release_publish)\n")
	makeCheck := strings.Index(withMakeCheck, "make check)\n"+fixtureMakeCheckEnd+"\n")
	sdk := strings.Index(withMakeCheck, "(cd $BUILD_HOME/sdk/build &&")
	if publish < 0 || makeCheck < 0 || sdk < 0 || !(publish < makeCheck && makeCheck < sdk) {
		t.Fatalf("the real run's script holds sidecar's publish at %d, make check at %d and sdk's edit at %d", publish, makeCheck, sdk)
	}
	if strings.Contains(fixtureRegionSource(t, false), "make check") {
		t.Fatal("a planted run's script runs make check")
	}
}

// The real run's make check has the host's cgo and only it does: the script drops the fixture's
// setting just before make check's step and puts it back just after, and in the shell the fixture
// runs, that leaves the step's processes no CGO_ENABLED and the next step the fixture's.
func TestFixtureRunsMakeCheckWithTheHostsCgo(t *testing.T) {
	if !slices.Contains(newReleaseFixture(t).environment, "CGO_ENABLED=0") {
		t.Fatal("the fixture's environment no longer turns cgo off, so the script puts back a setting it never had")
	}
	withMakeCheck := fixtureRegionSource(t, true)
	if strings.Count(withMakeCheck, fixtureMakeCheckCgo) != 1 || !strings.Contains(withMakeCheck, fixtureMakeCheckCgo+fixtureMakeCheckStart) {
		t.Error("the real run's script does not drop the fixture's cgo just before make check's step")
	}
	if strings.Count(withMakeCheck, fixtureStepsCgo) != 1 || !strings.Contains(withMakeCheck, fixtureMakeCheckEnd+"\n"+fixtureStepsCgo) {
		t.Error("the real run's script does not put the fixture's cgo back just after make check's step")
	}
	if strings.Contains(fixtureRegionSource(t, false), "CGO_ENABLED") {
		t.Error("a planted run's script changes cgo")
	}
	command := exec.Command("zsh", "-c", fixtureMakeCheckCgo+"env | grep '^CGO_ENABLED=' || print -r -- none\n"+
		fixtureStepsCgo+"env | grep '^CGO_ENABLED='\n")
	command.Env = append(os.Environ(), "CGO_ENABLED=0")
	output, err := command.CombinedOutput()
	if err != nil || string(output) != "none\nCGO_ENABLED=0\n" {
		t.Errorf("the lines left %q: %v", output, err)
	}
}

// The small tree passes, so what a planted run finds is what it planted.
func TestFixturePassesTheSmallTree(t *testing.T) {
	fixture := newSmallReleaseFixture(t)
	if output, err := fixture.release(nil); err != nil {
		t.Fatalf("the release step failed: %v\n%s", err, output)
	}
	for _, finding := range fixture.findings() {
		t.Error(finding)
	}
}

// The root's pass first writes .../sidecar/v2026/smtpproof, which no module holds.
func TestFixtureFailsWhenTheRootRewriteRunsFirst(t *testing.T) {
	smtpproofPass := "    go_edit_require_subpackages " + smtpproofModule + " &&\n"
	rootPass := "    go_edit_require_subpackages " + sidecarRootModule + " &&\n"
	fixture := newSmallReleaseFixture(t)
	output, err := fixture.release(func(source string) string {
		if !strings.Contains(source, smtpproofPass) || !strings.Contains(source, rootPass) {
			t.Fatal("the rewrite lines moved, so this plants nothing")
		}
		source = strings.Replace(source, smtpproofPass, "", 1)
		return strings.Replace(source, rootPass, rootPass+smtpproofPass, 1)
	})
	if err == nil {
		t.Fatalf("the misordered release succeeded:\n%s", output)
	}
	if !strings.Contains(output, fixtureSidecarRoot+"/smtpproof") {
		t.Fatalf("the failure does not name the broken path:\n%s", output)
	}
}

// The step as it stood before QD-920 moved third_party/ into v2026/ with the rest of the tree: the
// root's replace still reached its fork, which moved with it, and smtpproof's walked to
// v2026/third_party/, but cli's ../third_party/fork reached nothing, so its tidy stopped the release
// after both tags were cut.
func TestFixtureFailsWhenThirdPartyMovesIntoTheModule(t *testing.T) {
	kept := " 'third_party'"
	fixture := newSmallReleaseFixture(t)
	output, err := fixture.release(func(source string) string {
		if strings.Count(source, kept) != 1 {
			t.Fatal("sidecar_release_edit's go_mod_fork arguments changed, so this plants nothing")
		}
		return strings.Replace(source, kept, "", 1)
	})
	if err == nil {
		t.Fatalf("the release succeeded with third_party/ moved into v2026/:\n%s", output)
	}
	for _, want := range []string{sidecarRootModule + "/cli imports", fixtureForkModule + "@" + fixtureForkVersion, "../third_party/fork", "fixture step failed (1): sidecar push branch"} {
		if !strings.Contains(output, want) {
			t.Fatalf("the failure is not cli's tidy missing the fork, for want of %q:\n%s", want, output)
		}
	}
	want := []string{
		"v2026: replace " + fixtureForkModule + " => ./third_party/fork, and the release's is ../third_party/fork",
		"smtpproof/v2026: replace " + fixtureForkModule + " => ../../v2026/third_party/fork, and the release's is ../../third_party/fork",
		"cli: replace " + fixtureForkModule + " => ../third_party/fork reaches no go.mod",
		"mlsinterop: replace " + fixtureForkModule + " => ../third_party/fork reaches no go.mod",
		"v2026/third_party: the forks moved into the root module's tree",
	}
	if findings := fixture.forkFindings(); !slices.Equal(findings, want) {
		t.Fatalf("the moved tree's findings are\n%s\nwant\n%s", strings.Join(findings, "\n"), strings.Join(want, "\n"))
	}
}

// The step as it stood before QD-1004: sdk's root rewrite turned cgo's own path in cgo's tests into
// .../sdk/v2026/cgo/abitest, which sdk's tag does not hold, so cgo's tidy stopped the release after
// sdk's tag was pushed.
func TestFixtureFailsWhenSdkNestedModulePathsAreVersioned(t *testing.T) {
	restore := "go_edit_restore_nested_modules () {\n"
	fixture := newSmallReleaseFixture(t)
	output, err := fixture.release(func(source string) string {
		if strings.Count(source, restore) != 1 {
			t.Fatal("the restore's definition moved, so this plants nothing")
		}
		return strings.Replace(source, restore, restore+"    return 0\n", 1)
	})
	if err == nil {
		t.Fatalf("the release succeeded with sdk's nested module paths versioned:\n%s", output)
	}
	broken := strings.Replace(fixtureSdkCgoAbitest, "github.com/urnetwork/sdk/", fixtureSdkRoot+"/", 1)
	for _, want := range []string{"does not contain package " + broken, "fixture step failed (1): sdk push branch"} {
		if !strings.Contains(output, want) {
			t.Fatalf("the failure is not cgo's tidy missing its own package, for want of %q:\n%s", want, output)
		}
	}
	// sdk's tag was pushed before the tidy, which is what makes this failure cost a version
	if tags := runGit(t, filepath.Join(fixture.buildHome, "sdk"), "tag"); tags != "v"+fixtureExternalVersion {
		t.Fatalf("sdk's tags after the failed tidy are %q, want its root's alone", tags)
	}
}

// With the sed gone, nothing else in the release notices, so ur's own output has to.
func TestFixtureFailsOnAnEmptyVersion(t *testing.T) {
	fixture := newSmallReleaseFixture(t)
	output, err := fixture.release(func(source string) string {
		kept := []string{}
		dropped := 0
		for _, line := range strings.Split(source, "\n") {
			if strings.Contains(line, `Version string = \"`) {
				dropped += 1
				continue
			}
			kept = append(kept, line)
		}
		if dropped != 2 {
			t.Fatalf("dropped %d lines, so this plants the wrong thing", dropped)
		}
		return strings.Join(kept, "\n")
	})
	if err != nil {
		t.Fatalf("the release step failed: %v\n%s", err, output)
	}
	findings := fixture.urFindings()
	if !slices.ContainsFunc(findings, func(finding string) bool { return strings.Contains(finding, "ur --version prints") }) {
		t.Fatalf("an empty version passed: %q", findings)
	}
}

// A command beside ur ships too: one that builds passes, and one that does not is a finding, though ur builds.
func TestFixtureFailsOnACommandBesideUrThatDoesNotBuild(t *testing.T) {
	fixture := newSmallReleaseFixture(t)
	fixture.add("sidecar", map[string]string{
		"cli/unlock/main_linux.go": "package main\n\nimport _ \"github.com/urnetwork/sidecar/protocol\"\n\nfunc main() {}\n",
		"cli/broken/main_linux.go": "package main\n\nimport \"github.com/urnetwork/sidecar\"\n\nfunc main() { _ = sidecar.Missing }\n",
	})
	if output, err := fixture.release(nil); err != nil {
		t.Fatalf("the release step failed: %v\n%s", err, output)
	}
	findings := fixture.urFindings()
	if len(findings) != 1 || !strings.HasPrefix(findings[0], fixtureCli+"/broken does not build for Linux at the tags") {
		t.Fatalf("the findings are %q", findings)
	}
}

// Both the stale identity and the path a misordered rewrite writes are read off the real command's
// format.
func TestFixtureFailsOnTwoSidecarPaths(t *testing.T) {
	version := " v" + fixtureExternalVersion + "\n"
	clean := "fixture.example/scratch\n" + fixtureSidecarRoot + version
	if findings := sidecarPathFindings("planted", clean); len(findings) != 0 {
		t.Fatalf("a clean list has findings: %q", findings)
	}
	for _, planted := range []string{sidecarRootModule + " v0.0.0\n", smtpproofModule + " v0.0.0\n", fixtureSidecarRoot + "/smtpproof" + version} {
		if findings := sidecarPathFindings("planted", clean+planted); len(findings) != 1 {
			t.Errorf("%q gave %q", planted, findings)
		}
	}
	if findings := sidecarPathFindings("planted", "fixture.example/scratch\n"); len(findings) != 1 {
		t.Errorf("a graph with no root gave %q", findings)
	}
}

// A real program: two packages registering one path, under the policy §4.9's listing runs with.
func TestFixtureFailsOnADescriptorRegisteredTwice(t *testing.T) {
	fixture := newReleaseFixture(t)
	registering := `package %s

import (
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func init() {
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{Name: proto.String("protocol/twice.proto"), Syntax: proto.String("proto3")}, nil)
	if err != nil {
		panic(err)
	}
	if err := protoregistry.GlobalFiles.RegisterFile(file); err != nil {
		panic(err)
	}
}
`
	files := map[string]string{
		"go.mod":         "module fixture.example/twice\n\ngo 1.27.3\n\nrequire google.golang.org/protobuf v1.36.11\n",
		"once/once.go":   fmt.Sprintf(registering, "once"),
		"twice/twice.go": fmt.Sprintf(registering, "twice"),
		"listing/main.go": `package main

import (
	"fmt"

	_ "fixture.example/twice/once"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

func main() {
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		fmt.Println(file.Path())
		return true
	})
}
`,
	}
	module := filepath.Join(fixture.root, "twice")
	for name, content := range files {
		filePath := filepath.Join(module, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if findings := fixture.descriptorFindings(module, "./listing", []string{"protocol/twice.proto"}); len(findings) != 0 {
		t.Fatalf("one registration has findings: %q", findings)
	}
	listing := filepath.Join(module, "listing", "main.go")
	data, err := os.ReadFile(listing)
	if err != nil {
		t.Fatal(err)
	}
	both := strings.Replace(string(data), "\t_ \"fixture.example/twice/once\"\n", "\t_ \"fixture.example/twice/once\"\n\t_ \"fixture.example/twice/twice\"\n", 1)
	if err := os.WriteFile(listing, []byte(both), 0o644); err != nil {
		t.Fatal(err)
	}
	findings := fixture.descriptorFindings(module, "./listing", []string{"protocol/twice.proto"})
	if len(findings) != 1 || !strings.Contains(findings[0], "registered twice") {
		t.Fatalf("a path registered twice gave %q", findings)
	}
	if findings := descriptorListingFindings("", []string{"protocol/absent.proto"}); len(findings) != 1 {
		t.Fatalf("a descriptor that never registered gave %q", findings)
	}
}

// The repositories whose module paths the release rewrites.
var fixtureRewrittenRepositories = []string{
	"glog", "quic-go", "userwireguard", "goidenticons", "connect", "operator-core", "proxy", "sidecar", "sdk",
}

// The longest of modulePaths that importPath is in, or none.
func fixtureModuleOf(modulePaths []string, importPath string) string {
	found := ""
	for _, modulePath := range modulePaths {
		if len(found) < len(modulePath) && (importPath == modulePath || strings.HasPrefix(importPath, modulePath+"/")) {
			found = modulePath
		}
	}
	return found
}

// What a Go file of module imports that is internal to another of modulePaths. While sdk and sdk/cgo share the
// beginning of their paths, Go lets one import what is internal to the other. The release ends sdk's path in /vN and
// leaves cgo's as it is, and then that import no longer compiles. Build constraints are not read, so a file of a
// system that this host is not counts too.
func fixtureInternalImportFindings(modulePaths []string, module string, goFile string, source []byte) ([]string, error) {
	if !bytes.Contains(source, []byte("/internal")) {
		return nil, nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), goFile, source, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	findings := []string{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(strings.Split(importPath, "/"), "internal") {
			continue
		}
		if owner := fixtureModuleOf(modulePaths, importPath); owner != "" && owner != module {
			findings = append(findings, fmt.Sprintf("%s, in %s, imports %s, which is internal to %s", goFile, module, importPath, owner))
		}
	}
	return findings, nil
}

// The files a checkout tracks that match pattern, without what go ignores in testdata.
func fixtureTrackedFiles(t *testing.T, checkout string, pattern string) []string {
	t.Helper()
	output, err := exec.Command("git", "-C", checkout, "ls-files", "-z", "--", pattern).Output()
	if err != nil {
		t.Fatalf("git ls-files in %s: %v", checkout, err)
	}
	files := []string{}
	for _, name := range strings.Split(string(output), "\x00") {
		if name != "" && !slices.Contains(strings.Split(name, "/"), "testdata") {
			files = append(files, name)
		}
	}
	return files
}

// No Go file of these repositories imports what is internal to a module that is not its own, or the release stops where
// that file is built: sdk/cgo's for the Windows and Linux apps, a macOS test of ur's in make check.
func TestFixtureNoModuleImportsAnothersInternalPackages(t *testing.T) {
	modulePattern := regexp.MustCompile(`(?m)^module\s+"?([^\s"]+)`)
	modulePaths := []string{}
	checkoutModules := map[string]map[string]string{}
	for _, name := range fixtureRewrittenRepositories {
		checkout := fixtureCheckout(t, name)
		checkoutModules[checkout] = map[string]string{}
		for _, goMod := range fixtureTrackedFiles(t, checkout, "*go.mod") {
			data, err := os.ReadFile(filepath.Join(checkout, filepath.FromSlash(goMod)))
			if err != nil {
				t.Fatal(err)
			}
			match := modulePattern.FindSubmatch(data)
			if match == nil {
				t.Fatalf("%s's %s names no module", name, goMod)
			}
			checkoutModules[checkout][path.Dir(goMod)] = string(match[1])
			modulePaths = append(modulePaths, string(match[1]))
		}
	}
	for checkout, directoryModules := range checkoutModules {
		goFiles := fixtureTrackedFiles(t, checkout, "*.go")
		if len(goFiles) == 0 {
			t.Errorf("%s tracks no Go file", checkout)
		}
		for _, goFile := range goFiles {
			directory := path.Dir(goFile)
			for directoryModules[directory] == "" && directory != "." {
				directory = path.Dir(directory)
			}
			source, err := os.ReadFile(filepath.Join(checkout, filepath.FromSlash(goFile)))
			if err != nil {
				t.Fatal(err)
			}
			findings, err := fixtureInternalImportFindings(modulePaths, directoryModules[directory], filepath.Base(checkout)+"/"+goFile, source)
			if err != nil {
				t.Errorf("%s/%s: %v", checkout, goFile, err)
			}
			for _, finding := range findings {
				t.Error(finding)
			}
		}
	}
}

// The two imports that a run of the release's steps and a reading after it found on 2026-12-30, and what may stay.
func TestFixtureFindsAnImportOfAnothersInternalPackage(t *testing.T) {
	modulePaths := []string{"github.com/urnetwork/sdk", "github.com/urnetwork/sdk/cgo", "github.com/urnetwork/sidecar", "github.com/urnetwork/sidecar/cli"}
	for _, test := range []struct {
		module string
		source string
		want   string
	}{
		{
			module: "github.com/urnetwork/sdk/cgo",
			source: "package main\n\nimport \"C\"\n\nimport (\n\t\"github.com/urnetwork/sdk\"\n\t\"github.com/urnetwork/sdk/internal/computecompat\"\n)\n",
			want:   "planted.go, in github.com/urnetwork/sdk/cgo, imports github.com/urnetwork/sdk/internal/computecompat, which is internal to github.com/urnetwork/sdk",
		},
		{
			module: "github.com/urnetwork/sidecar/cli",
			source: "//go:build darwin && !ios\n\npackage cli\n\nimport \"github.com/urnetwork/sidecar/internal/fileevents\"\n",
			want:   "planted.go, in github.com/urnetwork/sidecar/cli, imports github.com/urnetwork/sidecar/internal/fileevents, which is internal to github.com/urnetwork/sidecar",
		},
		{module: "github.com/urnetwork/sdk", source: "package sdk\n\nimport \"github.com/urnetwork/sdk/internal/storesync\"\n"},
		{module: "github.com/urnetwork/sdk/cgo", source: "package main\n\nimport \"github.com/urnetwork/sdk/cgo/internal/own\"\n"},
		{module: "github.com/urnetwork/sdk/cgo", source: "package main\n\n// github.com/urnetwork/sdk/internal/storesync stays out of reach\nimport \"github.com/urnetwork/sdk\"\n"},
	} {
		findings, err := fixtureInternalImportFindings(modulePaths, test.module, "planted.go", []byte(test.source))
		if err != nil {
			t.Fatal(err)
		}
		t.Log(findings)
		if got := strings.Join(findings, "\n"); got != test.want {
			t.Errorf("%s: %q, want %q", test.module, got, test.want)
		}
	}
}
