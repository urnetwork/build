// SPDX-License-Identifier: MPL-2.0

// What build does with ur's release integrity (REPO-M3-01; DESIGN.md §4.10, D-REPO-12; owner decision 1149): the sums
// run.sh makes after every artifact, and ur-verified-release.zsh, through which ur-channels.zsh and ur-cloud-publish.zsh
// read a published release. Signing is factury/release's and the check itself is ur's own (sidecar/cli's
// cmd_release_verify.go), each with its own tests, so the ur here is a stand-in and no test holds a key.

package allbuild

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The ur of build's tests, with the two commands build and mmm run, answering as ur does (sidecar/cli's
// cmd_release_fetch.go and cmd_release_verify.go):
//
//   - verify refuses a release without both signature files, or with one that is not of its SHA256SUMS, and prints a line
//     for each file the sums list. A file they do not list has no line.
//   - fetch copies the release in $TEST_PUBLISHED, and exits 3 while that holds none. mmm's build, its one caller here,
//     gives it a state folder of its own.
//
// A signature of this stand-in is signTestRelease's: a line naming the sums' own SHA-256.
const urStandIn = `#!/bin/sh
set -eu
test "$1" = release
verb=$2
directory=$3
shift 3
if [ "$verb" = fetch ]; then
    test -n "$XDG_STATE_HOME"
    test ! -e "$TEST_PUBLISHED/refused" || exit 1
    test -e "$TEST_PUBLISHED/ur-release.json" || exit 3
    mkdir "$directory"
    for name in SHA256SUMS SHA256SUMS.sig SHA256SUMS.sigs ur-release.json "$@"; do cp "$TEST_PUBLISHED/$name" "$directory/$name"; done
    echo "$TEST_RELEASE"
    exit 0
fi
test "$verb" = verify
cd "$directory"
sum() { shasum -a 256 "$1" | cut -d' ' -f1; }
for name in SHA256SUMS.sig SHA256SUMS.sigs; do
    test "$(cat "$name")" = "signs $(sum SHA256SUMS)" || { echo "refused: $name does not verify" >&2; exit 1; }
    echo "SHA256SUMS: signature good"
done
while read -r listed name; do
    if [ ! -e "$name" ]; then
        echo "$name: not here"
    elif [ "$(sum "$name")" = "$listed" ]; then
        echo "$name: good"
    else
        echo "refused: $name does not match its signed sum" >&2
        exit 1
    fi
done < SHA256SUMS
echo "release verified"
`

// The stand-in ur as a program in a directory of its own.
func urStandInProgram(t *testing.T) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "ur")
	writeTestScript(t, program, urStandIn)
	return program
}

// Signs directory's SHA256SUMS as the stand-in ur reads it.
func signTestRelease(t *testing.T, directory string) {
	t.Helper()
	signature := fmt.Sprintf("signs %x\n", sha256.Sum256([]byte(readTestFile(t, filepath.Join(directory, "SHA256SUMS")))))
	for _, name := range []string{"SHA256SUMS.sig", "SHA256SUMS.sigs"} {
		copyTestContent(t, filepath.Join(directory, name), signature)
	}
}

// The sidecar checkout beside this build checkout, or "".
func siblingSidecar(t *testing.T) string {
	t.Helper()
	root := rolloutRoot(t)
	for _, sidecar := range []string{filepath.Join(root, "..", "sidecar"), filepath.Join(root, "..", "..", "sidecar")} {
		if _, err := os.Stat(filepath.Join(sidecar, "cli", "go.mod")); err == nil {
			return sidecar
		}
	}
	return ""
}

// The browser files of a release (run.sh's ur_browser_files).
var browserTestFiles = []string{"index.html", "loader.js", "worker.js", "sidecar.wasm", "sidecar-store.wasm", "sidecar-proof.wasm", "sidecar-tuning.wasm",
	"sidecar-cloud.wasm", "sidecar-whole.wasm", "cloud-return.html", "cloud-return.js"}

// The SHA256SUMS and ur-release.json that ursums writes for a release of version, with its browser files, its uninstall
// scripts and also, each a "<name>=<path>" of its own.
func writeTestSums(t *testing.T, version string, also ...string) string {
	t.Helper()
	artifacts := t.TempDir()
	for _, name := range urTableNames(t, version) {
		copyTestContent(t, filepath.Join(artifacts, name), "bytes of "+name+"\n")
	}
	ursums := filepath.Join(t.TempDir(), "ursums")
	build := exec.Command("go", "build", "-o", ursums, "./ursums")
	build.Dir = rolloutRoot(t)
	build.Env = environmentWith("GOWORK=off", "GOTOOLCHAIN=local", cloudTestGoFlags(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build ursums: %v\n%s", err, output)
	}
	release := t.TempDir()
	args := []string{"-dir", artifacts, "-version", version, "-commit", urTestCommit, "-table", filepath.Join(rolloutRoot(t), "ur", "artifacts.txt"), "-o", release}
	args = append(args, writeRemovalFixtures(t, release)...)
	browser := t.TempDir()
	for _, name := range browserTestFiles {
		path := filepath.Join(browser, name)
		copyTestContent(t, path, "browser fixture: "+name)
		args = append(args, "-also", name+"="+path)
	}
	for _, file := range also {
		args = append(args, "-also", file)
	}
	if output, err := exec.Command(ursums, args...).CombinedOutput(); err != nil {
		t.Fatalf("ursums: %v\n%s", err, output)
	}
	return release
}

// The whole of a file the test needs.
func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The two uninstall scripts in directory, as ursums' arguments for them.
func writeRemovalFixtures(t *testing.T, directory string) []string {
	t.Helper()
	args := []string{}
	for _, name := range []string{"uninstall.sh", "uninstall.ps1"} {
		path := filepath.Join(directory, name)
		copyTestContent(t, path, "script fixture "+name+"\n")
		args = append(args, "-also", name+"="+path)
	}
	return args
}

// No private key, and no public key standing in for the release key, is in the scripts.
func TestScriptsHoldNoKeyMaterial(t *testing.T) {
	material := regexp.MustCompile(`PRIVATE KEY|BEGIN OPENSSH|ssh-ed25519 AAAA|ssh-rsa AAAA|ecdsa-sha2-nistp[0-9]+ AAAA|ml-dsa-[0-9]+(-private)? [A-Za-z0-9+/]{40}`)
	for _, name := range []string{"ur-verified-release.zsh", "ur-cloud-publish.zsh", "ur-channels.zsh", "build-ur.sh", "build-ur-macos.sh", "build-ur-linux.sh", "build-ur-windows.sh", "run.sh"} {
		data, err := os.ReadFile(filepath.Join(rolloutRoot(t), name))
		if err != nil {
			t.Fatal(err)
		}
		if location := material.FindIndex(data); location != nil {
			t.Errorf("%s holds key material at byte %d", name, location[0])
		}
	}
}

// The sums come last in run.sh: after build-ur.sh, which signs every artifact, and after every
// artifact's upload, which runs VirusTotal.
func TestSumsRunAfterSigning(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	order := []string{
		`"$BUILD_HOME/all/build-ur.sh"`,
		`github_release_upload "$ur_artifact" "$UR_OUT/$ur_artifact"`,
		`go run ./ursums -dir "$UR_OUT"`,
		`github_release_upload "ur-release.json" "$UR_SUMS_OUT/ur-release.json"`,
		`github_release_upload "SHA256SUMS" "$UR_SUMS_OUT/SHA256SUMS"`,
		"\ngithub_create_release\n",
	}
	previous := -1
	for _, step := range order {
		index := strings.Index(source, step)
		if index < 0 || strings.Count(source, step) != 1 {
			t.Fatalf("run.sh holds %q %d times", step, strings.Count(source, step))
		}
		if index < previous {
			t.Errorf("%q comes before the step it must follow", step)
		}
		previous = index
	}
}

// ur_verified_release copies a release only when ur calls it, and each file asked for, good.
func TestVerifiedReleaseIsWhatUrCallsGood(t *testing.T) {
	program := urStandInProgram(t)
	run := func(release string, program string, files ...string) (componentResult, string) {
		t.Helper()
		verified := filepath.Join(t.TempDir(), "verified")
		command := exec.Command("zsh", append([]string{"-f", "-c", `source "$1" && shift && ur_verified_release "$@"`, "zsh",
			filepath.Join(rolloutRoot(t), "ur-verified-release.zsh"), release, verified}, files...)...)
		command.Env = environmentWith("UR=" + program)
		output, err := command.CombinedOutput()
		result := componentResult{output: string(output)}
		if exitError, ok := err.(*exec.ExitError); ok {
			result.exitCode = exitError.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return result, verified
	}
	newRelease := func() string {
		t.Helper()
		release := t.TempDir()
		copyTestContent(t, filepath.Join(release, "listed"), "listed bytes\n")
		copyTestContent(t, filepath.Join(release, "SHA256SUMS"), fmt.Sprintf("%x  listed\n", sha256.Sum256([]byte("listed bytes\n"))))
		signTestRelease(t, release)
		return release
	}
	result, verified := run(newRelease(), program, "listed")
	if result.exitCode != 0 || readTestFile(t, filepath.Join(verified, "listed")) != "listed bytes\n" {
		t.Fatalf("a good release: %+v", result)
	}
	for _, refusal := range []struct {
		label   string
		program string
		spoil   func(release string)
		want    string
	}{
		{label: "no sums", want: "holds no SHA256SUMS", spoil: func(release string) { os.Remove(filepath.Join(release, "SHA256SUMS")) }},
		{label: "one signature", want: "release verify refuses", spoil: func(release string) { os.Remove(filepath.Join(release, "SHA256SUMS.sig")) }},
		{label: "sums changed after signing", want: "release verify refuses", spoil: func(release string) {
			path := filepath.Join(release, "SHA256SUMS")
			copyTestContent(t, path, readTestFile(t, path)+strings.Repeat("0", 64)+"  other\n")
		}},
		{label: "a changed file", want: "release verify refuses", spoil: func(release string) {
			copyTestContent(t, filepath.Join(release, "listed"), "other bytes\n")
		}},
		{label: "a file that is not here", want: "holds no listed", spoil: func(release string) { os.Remove(filepath.Join(release, "listed")) }},
		{label: "a file that is a link", want: "holds no listed", spoil: func(release string) {
			path := filepath.Join(release, "listed")
			if err := os.Rename(path, filepath.Join(release, "elsewhere")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("elsewhere", path); err != nil {
				t.Fatal(err)
			}
		}},
		{label: "a file the sums do not list", want: "lists no listed", spoil: func(release string) {
			copyTestContent(t, filepath.Join(release, "SHA256SUMS"), strings.Repeat("0", 64)+"  other\n")
			signTestRelease(t, release)
		}},
		{label: "no ur", program: "ur-that-is-not-installed", want: "there is no ur-that-is-not-installed program", spoil: func(release string) {}},
	} {
		release := newRelease()
		refusal.spoil(release)
		if refusal.program == "" {
			refusal.program = program
		}
		if result, _ := run(release, refusal.program, "listed"); result.exitCode != 1 || !strings.Contains(result.output, refusal.want) {
			t.Errorf("%s: %+v, want a refusal saying %q", refusal.label, result, refusal.want)
		}
	}
}
