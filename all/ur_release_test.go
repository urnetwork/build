// SPDX-License-Identifier: MPL-2.0

// ur's release step (REPO-M1-01): build-ur.sh over a synthetic build home, with recording stubs for
// make and go and for the three platform scripts, which their own tests take apart; and run.sh's ur
// region in component_required_test.go's harness. The real six-target build on this host is
// ur_release_host_test.go's, under its own tag, since it compiles ur six times.

package allbuild

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const urTestVersion = "2026.11.6-1234567"

// The sidecar commit the tests' releases say ur was built from.
const urTestCommit = "0123456789abcdef0123456789abcdef01234567"

// Reading 9's names (plan-REPO-small-readings #9), written out apart from all/ur/artifacts.txt.
func urReadingNineNames(version string) []string {
	names := []string{}
	for _, arch := range []string{"amd64", "arm64"} {
		names = append(names,
			"ur-"+version+"-darwin-"+arch+".tar.gz", "ur-"+version+"-darwin-"+arch+".pkg",
			"ur-"+version+"-linux-"+arch+".tar.gz", "ur_"+version+"_"+arch+".deb",
			"ur-"+version+"-windows-"+arch+".zip")
	}
	for _, arch := range []string{"x86_64", "aarch64"} {
		names = append(names, "ur-"+version+"."+arch+".rpm", "ur-"+version+"-"+arch+".pkg.tar.zst")
	}
	slices.Sort(names)
	return names
}

// all/ur/artifacts.txt, expanded as the scripts expand it.
func urTableNames(t *testing.T, version string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "ur", "artifacts.txt"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		names = append(names, strings.ReplaceAll(line, "{version}", version))
	}
	return names
}

func TestUrArtifactTableIsReadingNine(t *testing.T) {
	names := urTableNames(t, urTestVersion)
	if len(names) != 14 {
		t.Errorf("the table names %d artifacts, and six targets make 14", len(names))
	}
	sorted := slices.Sorted(slices.Values(names))
	if !slices.Equal(sorted, urReadingNineNames(urTestVersion)) {
		t.Errorf("the table is %v, and reading 9 is %v", sorted, urReadingNineNames(urTestVersion))
	}
}

// A build home with the real build-ur.sh and its lib, stubs for the three platform scripts, and a
// sidecar checkout whose commit time is SOURCE_DATE_EPOCH.
type urBuildHome struct {
	t         *testing.T
	directory string
	bin       string
	log       string
	out       string
}

func copyTestFile(t *testing.T, from string, to string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, mode); err != nil {
		t.Fatal(err)
	}
}

func writeTestScript(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

// make: build writes the six targets' ur, engine their ur-engine (UR_STUB_ENGINE_TARGETS in place of
// them where set), tun-helper their ur-tun-helper (UR_STUB_TUN_HELPER_TARGETS), each a script printing its name and target;
// go-apps the toolchain, without which build stops. engine copies each target's library from ENGINE_FILES, as the real one
// does. ur go says $UR_STUB_GO_SAYS.
const urStubMake = `#!/bin/sh
printf 'make %s\n' "$*" >> "$UR_STUB_LOG"
out=""
goal=build
go_apps=""
engine_files=""
for argument in "$@"; do
    case "$argument" in
        OUT=*) out="${argument#OUT=}" ;;
        ENGINE_FILES=*) engine_files="${argument#ENGINE_FILES=}" ;;
        GO_APPS=*) go_apps="${argument#GO_APPS=}" ;;
        build | engine | tun-helper | go-apps) goal="$argument" ;;
    esac
done
base=ur
targets="darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64"
if [ "$goal" = engine ]; then
    base=ur-engine
    targets="${UR_STUB_ENGINE_TARGETS:-$targets}"
fi
if [ "$goal" = tun-helper ]; then
    base=ur-tun-helper
    targets="${UR_STUB_TUN_HELPER_TARGETS:-$targets}"
fi
if [ "$goal" = go-apps ]; then
    mkdir -p "$out/go-apps"
    echo list > "$out/go-apps/manifest.json"
    exit 0
fi
if [ "$goal" = build ] && [ ! -s "$go_apps/go-apps/manifest.json" ]; then
    echo "make build: no toolchain at $go_apps" >&2
    exit 2
fi
for target in $targets; do
    name=$base
    case "$target" in windows/*) name=$base.exe ;; esac
    mkdir -p "$out/$target"
    printf '#!/bin/sh\n[ "$1" != go ] || { echo "${UR_STUB_GO_SAYS:-no such folder}" >&2; exit 1; }\necho "%s %s"\n' "$base" "$target" > "$out/$target/$name"
    chmod 0755 "$out/$target/$name"
    [ "$goal" != engine ] || [ ! -d "$engine_files/$target" ] || cp "$engine_files/$target"/* "$out/$target/"
done
`

// The local engine's libraries as a release has them, <os>/<arch>/<file>, for every target but those of without, in directory.
func writeTestEngineFiles(t *testing.T, directory string, without ...string) string {
	t.Helper()
	for target, name := range map[string]string{
		"darwin/amd64": "liblitert-lm.dylib", "darwin/arm64": "liblitert-lm.dylib", "linux/amd64": "liblitert-lm.so",
		"linux/arm64": "liblitert-lm.so", "windows/amd64": "litert-lm.dll", "windows/arm64": "litert-lm.dll",
	} {
		if !slices.Contains(without, target) {
			copyTestContent(t, filepath.Join(directory, filepath.FromSlash(target), name), "library "+target+"\n")
		}
	}
	return directory
}

// go: version -m with or without each fork's => line, and test, which passes.
const urStubGo = `#!/bin/sh
case "$1" in
    version)
        printf '%s: go1.27.3\n\tpath\tgithub.com/urnetwork/sidecar/cli/ur\n' "$3"
        printf '\tdep\tgithub.com/pion/sctp\tv1.11.1\n'
        if [ -z "${UR_STUB_NO_SCTP_FORK:-}" ]; then printf '\t=>\t../../connect/sctp\t(devel)\t\n'; fi
        printf '\tdep\tgvisor.dev/gvisor\tv0.0.0-20260909230408-9b1144b679cb\n'
        if [ -z "${UR_STUB_NO_GVISOR_FORK:-}" ]; then printf '\t=>\tgithub.com/urnetwork/gvisor\tv0.0.0-20260909230408-9b1144b679cb\th1:x=\n'; fi
        ;;
    test)
        printf 'go test %s\n' "$RELEASE_BINARIES" >> "$UR_STUB_LOG"
        printf '%s\n' "--- PASS: TestHygieneReleaseBinary (0.01s)"
        ;;
    *)
        echo "unexpected go $*" >&2
        exit 41
        ;;
esac
`

// A platform script's stub: it records itself and writes the names it owns.
func urStubPlatform(step string, names ...string) string {
	script := "#!/bin/sh\nset -e\nprintf '%s\\n' " + step + " >> \"$UR_STUB_LOG\"\n"
	for _, name := range names {
		script += "printf 'artifact\\n' > \"$OUT_DIR/" + strings.ReplaceAll(name, urTestVersion, "${EXTERNAL_WARP_VERSION}") + "\"\n"
	}
	return script
}

func newUrBuildHome(t *testing.T) *urBuildHome {
	t.Helper()
	directory := t.TempDir()
	self := &urBuildHome{
		t:         t,
		directory: directory,
		bin:       filepath.Join(directory, "stub-bin"),
		log:       filepath.Join(directory, "stub.log"),
		out:       filepath.Join(directory, "out", "ur"),
	}
	root := rolloutRoot(t)
	copyTestFile(t, filepath.Join(root, "build-ur.sh"), filepath.Join(directory, "all", "build-ur.sh"), 0o700)
	copyTestFile(t, filepath.Join(root, "ur", "lib.sh"), filepath.Join(directory, "all", "ur", "lib.sh"), 0o600)
	copyTestFile(t, filepath.Join(root, "ur", "artifacts.txt"), filepath.Join(directory, "all", "ur", "artifacts.txt"), 0o600)
	writeTestScript(t, filepath.Join(directory, "all", "build-ur-macos.sh"), urStubPlatform("macos",
		"ur-"+urTestVersion+"-darwin-amd64.tar.gz", "ur-"+urTestVersion+"-darwin-amd64.pkg",
		"ur-"+urTestVersion+"-darwin-arm64.tar.gz", "ur-"+urTestVersion+"-darwin-arm64.pkg"))
	writeTestScript(t, filepath.Join(directory, "all", "build-ur-linux.sh"), urStubPlatform("linux",
		"ur_"+urTestVersion+"_amd64.deb", "ur_"+urTestVersion+"_arm64.deb",
		"ur-"+urTestVersion+".x86_64.rpm", "ur-"+urTestVersion+".aarch64.rpm",
		"ur-"+urTestVersion+"-x86_64.pkg.tar.zst", "ur-"+urTestVersion+"-aarch64.pkg.tar.zst"))
	writeTestScript(t, filepath.Join(directory, "all", "build-ur-windows.sh"), urStubPlatform("windows",
		"ur-"+urTestVersion+"-windows-amd64.zip", "ur-"+urTestVersion+"-windows-arm64.zip"))
	writeTestScript(t, filepath.Join(self.bin, "make"), urStubMake)
	writeTestScript(t, filepath.Join(self.bin, "go"), urStubGo)

	sidecar := filepath.Join(directory, "sidecar")
	for name, content := range map[string]string{"LICENSE": "license\n", "NOTICE": "notice\n", "check/doc.go": "package check\n", "cli/ur/main.go": "package main\n"} {
		copyTestContent(t, filepath.Join(sidecar, filepath.FromSlash(name)), content)
	}
	git := func(arguments ...string) {
		command := exec.Command("git", append([]string{"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, arguments...)...)
		command.Dir = sidecar
		command.Env = branchesGitEnvironment("GIT_COMMITTER_DATE=@1762646400 +0000", "GIT_AUTHOR_DATE=@1762646400 +0000")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", arguments, err, output)
		}
	}
	git("init", "-q", "-b", "sidecar")
	git("add", "-A")
	git("commit", "-q", "-m", "Start the sidecar")
	return self
}

func copyTestContent(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A built urarchive, from this checkout.
func buildTestUrarchive(t *testing.T) string {
	t.Helper()
	output := filepath.Join(t.TempDir(), "urarchive")
	command := exec.Command("go", "build", "-o", output, "./urarchive")
	command.Dir = rolloutRoot(t)
	command.Env = environmentWith("GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=", "CGO_ENABLED=0")
	if combined, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build urarchive: %v\n%s", err, combined)
	}
	return output
}

func (self *urBuildHome) run(overrides ...string) (int, string) {
	self.t.Helper()
	engineFiles := writeTestEngineFiles(self.t, self.t.TempDir())
	command := exec.Command("bash", filepath.Join(self.directory, "all", "build-ur.sh"))
	command.Env = environmentWith(append([]string{
		"BUILD_HOME=" + self.directory,
		"EXTERNAL_WARP_VERSION=" + urTestVersion,
		"WARP_VERSION=",
		"OUT_DIR=" + self.out,
		"GO=" + filepath.Join(self.bin, "go"),
		"MAKE=" + filepath.Join(self.bin, "make"),
		"URARCHIVE=" + buildTestUrarchive(self.t),
		"UR_STUB_LOG=" + self.log,
		"UR_ENGINE_FILES_DIR=" + engineFiles,
		"SOURCE_DATE_EPOCH=1",
	}, overrides...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		exitError, ok := err.(*exec.ExitError)
		if !ok {
			self.t.Fatal(err)
		}
		return exitError.ExitCode(), string(output)
	}
	return 0, string(output)
}

func (self *urBuildHome) written() []string {
	self.t.Helper()
	entries, err := os.ReadDir(self.out)
	if err != nil && !os.IsNotExist(err) {
		self.t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestBuildUrWritesEveryTargetsName(t *testing.T) {
	home := newUrBuildHome(t)
	code, output := home.run()
	if code != 0 {
		t.Fatalf("build-ur.sh failed: %d\n%s", code, output)
	}
	if written := home.written(); !slices.Equal(written, urReadingNineNames(urTestVersion)) {
		t.Errorf("build-ur.sh wrote %v, and reading 9 is %v", written, urReadingNineNames(urTestVersion))
	}
	log, err := os.ReadFile(home.log)
	if err != nil {
		t.Fatal(err)
	}
	steps := strings.Split(strings.TrimSpace(string(log)), "\n")
	if len(steps) != 8 || !strings.HasPrefix(steps[0], "make -C "+home.directory+"/sidecar/cli go-apps OUT=") ||
		!strings.HasPrefix(steps[1], "make -C "+home.directory+"/sidecar/cli build OUT=") || !strings.HasPrefix(steps[2], "make -C "+home.directory+"/sidecar/cli engine OUT=") ||
		!strings.HasPrefix(steps[3], "make -C "+home.directory+"/sidecar/cli tun-helper OUT=") ||
		!strings.HasPrefix(steps[4], "go test ") || steps[5] != "macos" || steps[6] != "linux" || steps[7] != "windows" {
		t.Errorf("build-ur.sh ran %q", steps)
	}
	// a ur, a ur-engine (DESIGN-COMPUTE §6.5's desktop row) and a ur-tun-helper (DESIGN.md §17.11.1) for each of the six targets
	binaries := strings.Fields(strings.TrimPrefix(steps[4], "go test "))
	targets := map[string][]string{}
	for _, binary := range binaries {
		name := strings.TrimSuffix(filepath.Base(binary), ".exe")
		targets[name] = append(targets[name], filepath.Base(filepath.Dir(filepath.Dir(binary)))+"/"+filepath.Base(filepath.Dir(binary)))
	}
	six := []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"}
	if len(binaries) != 18 || !slices.Equal(targets["ur"], six) || !slices.Equal(targets["ur-engine"], six) || !slices.Equal(targets["ur-tun-helper"], six) {
		t.Errorf("TestHygieneReleaseBinary read %v, not the six ur, the six ur-engine and the six ur-tun-helper", binaries)
	}
}

// No ur-engine for one of the six targets stops the build before any package is made.
func TestBuildUrShipsTheEngineForEachTarget(t *testing.T) {
	for _, targets := range []string{
		"darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64",
		"darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64",
		"darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/arm64",
	} {
		home := newUrBuildHome(t)
		code, output := home.run("UR_STUB_ENGINE_TARGETS=" + targets)
		if code == 0 || !strings.Contains(output, "ur-engine for") {
			t.Fatalf("make engine for %q went on: %d\n%s", targets, code, output)
		}
		if written := home.written(); len(written) != 0 {
			t.Errorf("a refused build wrote %v", written)
		}
	}
}

// So does a target without its tunnel helper.
func TestBuildUrShipsTheTunHelperForEachTarget(t *testing.T) {
	targets := []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"}
	for i, target := range targets {
		home := newUrBuildHome(t)
		code, output := home.run("UR_STUB_TUN_HELPER_TARGETS=" + strings.Join(slices.Delete(slices.Clone(targets), i, i+1), " "))
		if written := home.written(); code == 0 || !strings.Contains(output, "no ur-tun-helper for "+target) || len(written) != 0 {
			t.Errorf("make tun-helper for all but %s went on: %d, wrote %v\n%s", target, code, written, output)
		}
	}
}

// ur ships with the engine's library beside every ur-engine (DESIGN-COMPUTE §6.5, CO-274): a release without the folder, or
// with one that lacks a target's, stops before any package is made.
func TestBuildUrShipsTheEnginesLibraryForEachTarget(t *testing.T) {
	for _, c := range []struct{ folder, says string }{
		{"", "set UR_ENGINE_FILES_DIR"},
		{writeTestEngineFiles(t, t.TempDir(), "windows/arm64"), "no library of the local engine beside ur-engine in "},
		{writeTestEngineFiles(t, t.TempDir(), "darwin/amd64"), "no library of the local engine beside ur-engine in "},
	} {
		home := newUrBuildHome(t)
		code, output := home.run("UR_ENGINE_FILES_DIR=" + c.folder)
		if code == 0 || !strings.Contains(output, c.says) {
			t.Errorf("with the engine's files %q the build went on: %d\n%s", c.folder, code, output)
		}
		if written := home.written(); len(written) != 0 {
			t.Errorf("a refused build wrote %v", written)
		}
	}
}

// Every ur has the compiler and the library of Go apps inside (DESIGN-COMPUTE §58.3): build gets what go-apps made, by this
// script or by the release before it, and a ur that says it came without them is no release.
func TestBuildUrPutsTheGoCompilerInside(t *testing.T) {
	home := newUrBuildHome(t)
	if code, output := home.run(); code != 0 {
		t.Fatalf("build-ur.sh failed: %d\n%s", code, output)
	}
	log, err := os.ReadFile(home.log)
	if err != nil {
		t.Fatal(err)
	}
	made := regexp.MustCompile(`(?m)^make -C \S+ go-apps OUT=(\S+) `).FindStringSubmatch(string(log))
	if made == nil || !strings.Contains(string(log), " GO_APPS="+made[1]+"\n") {
		t.Errorf("make build doesn't get what make go-apps made:\n%s", log)
	}

	// a release that made it already hands it over, and make isn't asked again
	home = newUrBuildHome(t)
	folder := filepath.Join(home.directory, "out", "go-apps")
	copyTestContent(t, filepath.Join(folder, "go-apps", "manifest.json"), "list\n")
	if code, output := home.run("UR_GO_APPS_DIR=" + folder); code != 0 {
		t.Fatalf("build-ur.sh failed with the release's toolchain: %d\n%s", code, output)
	}
	if log, err := os.ReadFile(home.log); err != nil || strings.Contains(string(log), " go-apps ") || !strings.Contains(string(log), " GO_APPS="+folder+"\n") {
		t.Errorf("make go-apps ran again, or build got another folder: %v\n%s", err, log)
	}

	for _, broken := range []string{"UR_GO_APPS_DIR=" + t.TempDir(), "UR_STUB_GO_SAYS=ur: this ur came without the Go compiler: install ur again from a release"} {
		home := newUrBuildHome(t)
		if code, output := home.run(broken); code == 0 {
			t.Fatalf("%s went on:\n%s", broken, output)
		}
		if written := home.written(); len(written) != 0 {
			t.Errorf("a refused build wrote %v", written)
		}
	}
}

// Each Linux .tar.gz holds ur, git's two helpers as links to it, LICENSE and NOTICE, stamped with the
// sidecar commit's time and not the caller's SOURCE_DATE_EPOCH.
func TestBuildUrLinuxArchiveLinksGitsHelpers(t *testing.T) {
	home := newUrBuildHome(t)
	if code, output := home.run(); code != 0 {
		t.Fatalf("build-ur.sh failed: %d\n%s", code, output)
	}
	file, err := os.Open(filepath.Join(home.out, "ur-"+urTestVersion+"-linux-arm64.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decompressor, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(decompressor)
	names := []string{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name)
		if header.ModTime.Unix() != 1762646400 {
			t.Errorf("%s is stamped %v, not the sidecar commit's time", header.Name, header.ModTime)
		}
		if strings.HasPrefix(header.Name, "git-") && (header.Typeflag != tar.TypeSymlink || header.Linkname != "ur") {
			t.Errorf("%s is %c to %q, not a link to ur", header.Name, header.Typeflag, header.Linkname)
		}
		if executable := header.Mode&0o111 != 0; header.Typeflag == tar.TypeReg && executable != slices.Contains([]string{"ur", "ur-engine", "ur-tun-helper"}, header.Name) {
			t.Errorf("%s has the mode %o", header.Name, header.Mode)
		}
		if want := map[string]string{"ur": "ur linux/arm64", "ur-engine": "ur-engine linux/arm64", "liblitert-lm.so": "library linux/arm64"}[header.Name]; want != "" {
			content, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(content), want) {
				t.Errorf("the arm64 archive holds another target's %s: %q", header.Name, content)
			}
		}
	}
	if want := []string{"LICENSE", "NOTICE", "git-credential-ur", "git-remote-ur", "liblitert-lm.so", "ur", "ur-engine", "ur-tun-helper"}; !slices.Equal(names, want) {
		t.Errorf("the archive holds %v, want %v", names, want)
	}
}

// go version -m must show cli's gVisor fork: the release fixture, which strips every replace, cannot
// see a ur that lost it (reading 3).
func TestBuildUrFailsWithoutTheGvisorFork(t *testing.T) {
	home := newUrBuildHome(t)
	code, output := home.run("UR_STUB_NO_GVISOR_FORK=1")
	if code == 0 || !strings.Contains(output, "does not link cli's gVisor fork") {
		t.Fatalf("build-ur.sh passed a ur without the gVisor fork: %d\n%s", code, output)
	}
	if written := home.written(); len(written) != 0 {
		t.Errorf("a refused build wrote %v", written)
	}
}

func TestBuildUrFailsWithoutTheSctpFork(t *testing.T) {
	home := newUrBuildHome(t)
	code, output := home.run("UR_STUB_NO_SCTP_FORK=1")
	if code == 0 || !strings.Contains(output, "does not link connect's sctp fork") {
		t.Fatalf("build-ur.sh passed a ur without the sctp fork: %d\n%s", code, output)
	}
}

// A platform step that leaves a file the table does not name fails the build, so nothing unlisted
// rides to the release.
func TestBuildUrRefusesAnArtifactOutsideTheTable(t *testing.T) {
	home := newUrBuildHome(t)
	writeTestScript(t, filepath.Join(home.directory, "all", "build-ur-windows.sh"), urStubPlatform("windows",
		"ur-"+urTestVersion+"-windows-amd64.zip", "ur-"+urTestVersion+"-windows-arm64.zip", "wintun.dll"))
	code, output := home.run()
	if code == 0 || !strings.Contains(output, "wintun.dll is not one of all/ur/artifacts.txt's names") {
		t.Fatalf("build-ur.sh took an unlisted file: %d\n%s", code, output)
	}
}

// A platform step that fails stops the build.
func TestBuildUrStopsAtAFailedPlatform(t *testing.T) {
	home := newUrBuildHome(t)
	writeTestScript(t, filepath.Join(home.directory, "all", "build-ur-linux.sh"), "#!/bin/sh\nexit 37\n")
	code, output := home.run()
	if code == 0 {
		t.Fatalf("build-ur.sh went on past a failed platform step:\n%s", output)
	}
	log, err := os.ReadFile(home.log)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(strings.Split(string(log), "\n"), "windows") {
		t.Errorf("the Windows step ran after the Linux one failed")
	}
}

// run.sh builds ur after the draft release exists and before it is finalized, and preflights it before
// any build starts.
func TestRunBuildsUrAfterTheDraftAndBeforeFinalizing(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	draft := strings.Index(source, "\ngithub_create_draft_release\n")
	region := strings.Index(source, "\nif release_build cli-ur \"$UR_OUT\"; then\n")
	finalize := strings.Index(source, "\ngithub_create_release\n")
	if draft < 0 || region < 0 || finalize < 0 || !(draft < region && region < finalize) {
		t.Errorf("draft at %d, ur at %d, finalize at %d: ur must sit between them", draft, region, finalize)
	}
	preflight := strings.Index(source, "\nur_release_preflight\n")
	stage := strings.Index(source, "\nwarpctl stage version")
	if preflight < 0 || stage < 0 || preflight > stage {
		t.Errorf("ur's preflight at %d does not run before the release starts at %d", preflight, stage)
	}
}

// The ur region in component_required_test.go's harness, with a build-ur.sh stub writing what
// UR_STUB_MODE says.
func runUrRegion(t *testing.T, setup string, overrides ...string) componentResult {
	t.Helper()
	region := componentRegion(t, `UR_OUT="${BUILD_OUT:-$BUILD_HOME/out}/ur"`, "builder_message \"ur \\`")
	names := urTableNames(t, "0.0.0-123")
	stub := `#!/bin/sh
printf 'build-ur\n' >> "$BUILD_HOME/events"
mkdir -p "$OUT_DIR"
case "${UR_STUB_MODE:-complete}" in
    none) exit 0 ;;
    fail) exit 37 ;;
esac
`
	for index, name := range names {
		if index == 0 {
			stub += "if [ \"$UR_STUB_MODE\" = empty ]; then : > \"$OUT_DIR/" + name + "\"; else printf 'new\\n' > \"$OUT_DIR/" + name + "\"; fi\n"
			continue
		}
		if index == len(names)-1 {
			stub += "[ \"$UR_STUB_MODE\" = missing ] || "
		}
		stub += "printf 'new\\n' > \"$OUT_DIR/" + name + "\"\n"
	}
	setup = componentFunctions(t, "ur_artifact_names", "require_ur_artifacts", "ur_release_commit") + `
# the harness records only that there was a message; these tests read its words
builder_message() { printf 'message\n' >> "$event_log"; print -r -- "$1"; }
mkdir -p "$BUILD_HOME/all/ur"
command cp "` + filepath.Join(rolloutRoot(t), "ur", "artifacts.txt") + `" "$BUILD_HOME/all/ur/artifacts.txt"
cat > "$BUILD_HOME/all/build-ur.sh" <<'UR_STUB'
` + stub + `UR_STUB
chmod 0700 "$BUILD_HOME/all/build-ur.sh"
GO_MOD_VERSION=2026
MACOS_DIRECT_IDENTITY=SYNTHETIC
UR_INSTALLER_IDENTITY=SYNTHETIC
APPLE_API_KEY_P8=
# The browser candidate is staged before this region runs.
UR_BROWSER_OUT="$BUILD_OUT/ur-browser"
mkdir -p "$UR_BROWSER_OUT/v1" "$WARP_HOME/mmm/ur.io/astro/public/app"
for name in uninstall.sh uninstall.ps1; do
    printf 'script fixture\n' > "$WARP_HOME/mmm/ur.io/astro/public/app/$name"
done
for name in ` + strings.Join(browserTestFiles, " ") + `; do
    printf 'browser fixture\n' > "$UR_BROWSER_OUT/v1/$name"
done
# The four files for the own cloud, with a stand-in for their check.
UR_CLOUD_IMAGES="$BUILD_OUT/cloud"
mkdir -p "$UR_CLOUD_IMAGES" "$BUILD_HOME/cloud"
for name in ` + strings.Join(cloudReleaseNames("0.0.0-123"), " ") + `; do
    printf 'cloud fixture\n' > "$UR_CLOUD_IMAGES/$name"
done
printf '%s\n' '[[ "$*" == "images 0.0.0-123 $(command git -C "$BUILD_HOME/sidecar" rev-parse HEAD) $BUILD_HOME/sidecar/v2026 "* ]] || exit 1' 'print -rl -- ${(o)$(ls "$5")}' > "$BUILD_HOME/cloud/release-check.zsh"
# ursums, after every artifact's upload
go() {
    [[ "$1 $2" == "run ./ursums" && "$PWD" == "$BUILD_HOME/all" ]] || { printf 'unexpected-go\n' >> "$event_log"; return 41; }
    record_component_step sums || return $?
    shift 2
    local output= name
    while (( $# >= 2 )); do
        case "$1" in
            -o) output="$2" ;;
            -commit) record_component_step "commit:$2" || return $? ;;
            -also)
                name="${2%%=*}"
                case "$name" in
                    ur-cloud-*|enclave-measurements.json) [[ "$2" == "$name=$UR_CLOUD_IMAGES/$name" ]] || return 42 ;;
                    uninstall.sh|uninstall.ps1) [[ "$2" == "$name=$WARP_HOME/mmm/ur.io/astro/public/app/$name" ]] || return 42 ;;
                    infer_manifest.json) [[ "$2" == "$name=$BUILD_HOME/sidecar/v2026/$name" ]] || return 42 ;;
                    *) [[ "$2" == "$name=$UR_BROWSER_OUT/v1/$name" ]] || return 42 ;;
                esac
                record_component_step "also:$name" || return $?
                ;;
        esac
        shift 2
    done
    [[ -n "$output" && $# == 0 ]] || return 43
    mkdir -p "$output" && printf 'release\n' > "$output/ur-release.json" && printf 'sums\n' > "$output/SHA256SUMS"
}
` + setup + `
# the release's sidecar checkout, one commit, where the test brings none
if [[ ! -e "$BUILD_HOME/sidecar" ]]; then
    mkdir -p "$BUILD_HOME/sidecar/v2026"
    print -r -- "package main" > "$BUILD_HOME/sidecar/main.go"
    print -r -- "{}" > "$BUILD_HOME/sidecar/v2026/infer_manifest.json"
    for arguments in "init -q -b sidecar" "add -A" "commit -q -m Release"; do
        git -C "$BUILD_HOME/sidecar" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null ${=arguments} || return 44
    done
fi
eval "${UR_TEST_SIDECAR_CHANGE:-}"
`
	return runComponent(t, region, setup, overrides...)
}

// The statement names the commit ur was built from, and a sidecar checkout with a changed file stops the
// release before ur is built: nobody could build that ur again.
func TestRunNamesTheCommitUrIsBuiltFrom(t *testing.T) {
	result := runUrRegion(t, "")
	commit := regexp.MustCompile(`(?m)^commit:[0-9a-f]{40}$`)
	if result.exitCode != 0 || !commit.MatchString(result.events) {
		t.Fatalf("the sums name no commit: %+v", result)
	}
	changed := runUrRegion(t, "", `UR_TEST_SIDECAR_CHANGE=print -r -- "// changed" >> "$BUILD_HOME/sidecar/main.go"`)
	if changed.exitCode == 0 || stepCount(changed.events, "build-ur") != 0 || stepCount(changed.events, "sums") != 0 ||
		!strings.Contains(changed.output, "main.go") {
		t.Fatalf("a changed sidecar was built: %+v", changed)
	}
	// what git ignores or does not track is not part of the commit, and build output is always there
	untracked := runUrRegion(t, "", `UR_TEST_SIDECAR_CHANGE=print -r -- "x" > "$BUILD_HOME/sidecar/build.log"`)
	if untracked.exitCode != 0 {
		t.Fatalf("an untracked file stopped the release: %+v", untracked)
	}
}

func TestRunUploadsEveryUrArtifact(t *testing.T) {
	result := runUrRegion(t, "")
	if result.exitCode != 0 || !strings.Contains(result.events, "release-continued") {
		t.Fatalf("the ur region failed: %+v", result)
	}
	extras := append([]string{"uninstall.sh", "uninstall.ps1", "infer_manifest.json"}, browserTestFiles...)
	artifacts := append(urTableNames(t, "0.0.0-123"), extras...)
	before, after, found := strings.Cut(result.events, "sums\n")
	if !found || stepCount(result.events, "sums") != 1 {
		t.Fatalf("expected one checksum step: %+v", result)
	}
	for _, name := range artifacts {
		if stepCount(before, "asset:"+name) != 1 {
			t.Errorf("expected one upload of %s before the checksum step: %+v", name, result)
		}
	}
	for _, name := range extras {
		if stepCount(after, "also:"+name) != 1 {
			t.Errorf("expected %s in the checksum inputs: %+v", name, result)
		}
	}
	cloudNames := cloudReleaseNames("0.0.0-123")
	for _, name := range cloudNames {
		if stepCount(after, "also:"+name) != 1 || stepCount(after, "asset:"+name) != 1 {
			t.Errorf("expected %s in the checksum inputs and uploaded once: %+v", name, result)
		}
	}
	if got, want := stepCount(result.events, "scan"), len(artifacts)+len(cloudNames)+2; got != want {
		t.Errorf("expected one scan per upload, got %d, want %d", got, want)
	}
	release := strings.Index(after, "asset:ur-release.json\n")
	listing := strings.Index(after, "asset:SHA256SUMS\n")
	if release < 0 || listing < release {
		t.Errorf("release metadata and checksums must be uploaded last, in order: %+v", result)
	}
}

// A release whose sidecar has no list of models stops before its sums: the mirror could serve none from it.
func TestRunRefusesASidecarWithoutItsModelList(t *testing.T) {
	result := runUrRegion(t, "", `UR_TEST_SIDECAR_CHANGE=git -C "$BUILD_HOME/sidecar" -c user.name=test -c user.email=test@example.com -c core.hooksPath=/dev/null rm -q v2026/infer_manifest.json && git -C "$BUILD_HOME/sidecar" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null commit -q -m Remove`)
	if result.exitCode == 0 || stepCount(result.events, "sums") != 0 || !strings.Contains(result.output, "infer_manifest.json") {
		t.Fatalf("a release with no model list reached its sums: %+v", result)
	}
}

func TestRunRejectsMissingUrArtifacts(t *testing.T) {
	for _, mode := range []string{"missing", "empty", "none", "fail"} {
		result := runUrRegion(t, "", "UR_STUB_MODE="+mode)
		if result.exitCode == 0 || strings.Contains(result.events, "publish\n") || strings.Contains(result.events, "release-continued") {
			t.Fatalf("%s ur artifacts falsely succeeded: %+v", mode, result)
		}
	}
}

// Artifacts an earlier run left are removed before the build, so a build that writes nothing cannot
// publish them.
func TestRunRejectsStaleUrArtifacts(t *testing.T) {
	setup := `mkdir -p "$BUILD_HOME/out/ur"
`
	for _, name := range urTableNames(t, "0.0.0-123") {
		setup += `printf 'old\n' > "$BUILD_HOME/out/ur/` + name + `"
`
	}
	result := runUrRegion(t, setup, "UR_STUB_MODE=none")
	if result.exitCode == 0 || strings.Contains(result.events, "publish\n") || strings.Contains(result.events, "release-continued") {
		t.Fatalf("stale ur artifacts were published: %+v", result)
	}
}

// The preflight fails on a missing script or a cli without its build, before any work.
func TestRunPreflightRefusesAMissingUrScript(t *testing.T) {
	preflight := componentFunctions(t, "ur_artifact_names", "ur_release_preflight")
	for _, missing := range []string{"build-ur-windows.sh", "macos-notarize.zsh", "cli Makefile", "the cloud images' folder", "the cloud's values", "the engine's folder", "the engine's pinned files", "apple/CLiteRTLM.xcframework.zip", "apple/CLiteRTLM_mac.xcframework.zip", "android/arm64/liblitert-lm.so", ""} {
		home := t.TempDir()
		for _, script := range []string{"build-ur.sh", "build-ur-macos.sh", "build-ur-linux.sh", "build-ur-windows.sh", "ur/distro-smoke.sh", "macos-notarize.zsh"} {
			if script != missing {
				writeTestScript(t, filepath.Join(home, "all", script), "#!/bin/sh\n")
			}
		}
		copyTestFile(t, filepath.Join(rolloutRoot(t), "ur", "artifacts.txt"), filepath.Join(home, "all", "ur", "artifacts.txt"), 0o600)
		if missing != "cli Makefile" {
			copyTestContent(t, filepath.Join(home, "sidecar", "cli", "Makefile"), "build:\n\ttrue\n")
		}
		check, images, engineFiles := "[[ \"$1\" == source ]]\n", t.TempDir(), t.TempDir()
		// in place of sidecar's cmd/enginefiles, which says whether the folder has what the manifest pins
		writeTestScript(t, filepath.Join(home, "stub-bin", "go"), `#!/bin/sh
[ -f "$PWD/cli/Makefile" ] && [ "$*" = "run ./cmd/enginefiles -manifest infer_manifest.json -dir $UR_ENGINE_FILES_DIR" ] && [ -z "$UR_STUB_OFF_PINS" ]
`)
		offPins := ""
		switch missing {
		case "the cloud's values":
			check = "exit 1\n"
		case "the cloud images' folder":
			images = ""
		case "the engine's folder":
			engineFiles = ""
		case "the engine's pinned files":
			offPins = "1"
		}
		// the apps' own builds read these, hours later
		for _, name := range []string{"apple/CLiteRTLM.xcframework.zip", "apple/CLiteRTLM_mac.xcframework.zip", "android/arm64/liblitert-lm.so"} {
			if engineFiles != "" && name != missing {
				copyTestContent(t, filepath.Join(engineFiles, filepath.FromSlash(name)), "library\n")
			}
		}
		copyTestContent(t, filepath.Join(home, "cloud", "release-check.zsh"), check)
		command := exec.Command("zsh", "-c", `builder_message() { print -r -- "$1" }
eval "$1"
ur_release_preflight`, "preflight", preflight)
		command.Env = environmentWith("BUILD_HOME="+home, "UR_CLOUD_IMAGES="+images, "UR_ENGINE_FILES_DIR="+engineFiles, "UR_STUB_OFF_PINS="+offPins,
			"PATH="+filepath.Join(home, "stub-bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
		output, err := command.CombinedOutput()
		if missing == "" {
			if err != nil {
				t.Errorf("the preflight refused a whole checkout: %v\n%s", err, output)
			}
			continue
		}
		if err == nil || strings.Contains(missing, "/CLite") && !strings.Contains(string(output), missing) {
			t.Errorf("the preflight passed without %s, or didn't name it:\n%s", missing, output)
		}
	}
}
