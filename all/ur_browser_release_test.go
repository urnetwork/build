// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The ur of this test: `release fetch` copies $TEST_PUBLISHED's files, exits 3 while that holds none, and `release
// verify` prints each good file as ur does (sidecar/cli's cmd_release_fetch.go and cmd_release_verify.go; their own tests
// hold the signature checks). Both read the sums only.
const urBrowserStandIn = `#!/bin/sh
set -eu
test "$1" = release
test -n "$XDG_STATE_HOME"
verb=$2
directory=$3
shift 3
if [ "$verb" = fetch ]; then
    test ! -e "$TEST_PUBLISHED/refused" || exit 1
    test -e "$TEST_PUBLISHED/ur-release.json" || exit 3
    mkdir "$directory"
    for name in SHA256SUMS ur-release.json "$@"; do cp "$TEST_PUBLISHED/$name" "$directory/$name"; done
    echo "$TEST_RELEASE"
    exit 0
fi
test "$verb" = verify
cd "$directory"
for name in *; do
    test "$name" != SHA256SUMS || continue
    grep -qxF "$(shasum -a 256 "$name" | cut -d' ' -f1)  $name" SHA256SUMS || { echo "refused: $name" >&2; exit 1; }
    echo "$name: good"
done
`

// ur.io's build copies (mmm's Makefile and sidecar.ur.io/promoted.py) serve exactly what ur's check of its newest release
// passed: the four browser files the release built, and its statement as the signed-out page's latest.json. A refused, a
// changed or an unfetched release stops the build, and with none published there is no copy at all.
func TestBrowserOriginServesTheSignedRelease(t *testing.T) {
	mmmSource := filepath.Join(rolloutRoot(t), "..", "..", "mmm")
	makefile := filepath.Join(mmmSource, "mmm", "Makefile")
	if _, err := os.Stat(filepath.Join(mmmSource, "sidecar.ur.io", "promoted.py")); os.IsNotExist(err) {
		t.Skip("the mmm checkout is required for the browser image fixture")
	}
	image := t.TempDir()
	origin := filepath.Join(image, "build", "sidecar.ur.io")
	site := filepath.Join(image, "build", "preview.ur.io", "app")
	builder := t.TempDir()
	releases := t.TempDir()
	published := t.TempDir()
	candidate := filepath.Join(releases, urTestVersion, "ur-browser")
	hostTable := filepath.Join(builder, "hosts.json")
	copyTestContent(t, filepath.Join(builder, "nvm.sh"), "nvm() { test \"$1\" = use; }\n")
	// The key-origin loader requires an explicit host for every page service.
	copyTestContent(t, hostTable, `{"hosts":[
		{"service":"api","host":"api.example.test","tcp":443},
		{"service":"auth","host":"auth.example.test","tcp":443},
		{"service":"evs","host":"evs.example.test","tcp":443},
		{"service":"gkm","host":"gkm.example.test","tcp":443},
		{"service":"sockets","host":"sockets.example.test","tcp":443},
		{"service":"dns","host":"dns.example.test","tcp":443},
		{"service":"platform","host":"platform.example.test","tcp":443}
	]}`)
	copyTestContent(t, filepath.Join(builder, "Makefile"), "build_sidecar_wasm:\n\ttest ! -e wasm/sidecar.wasm\n\tmkdir -p wasm\n\tprintf 'candidate wasm' > wasm/sidecar.wasm\n\tprintf '// matching runtime' > wasm/wasm_exec.js\n")
	// go builds the stand-in from the sidecar checkout the caller names
	tools := t.TempDir()
	copyTestContent(t, filepath.Join(tools, "ur"), urBrowserStandIn)
	copyTestContent(t, filepath.Join(tools, "go"), `#!/bin/sh
set -eu
test "$PWD" = "$TEST_CLI" && test "$GOWORK" = off
test "$1 $2 $3 $5" = "build -trimpath -o ."
cp "${0%/go}/ur" "$4"
`)
	for _, name := range []string{"ur", "go"} {
		if err := os.Chmod(filepath.Join(tools, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cli := t.TempDir()
	makeTarget := func(target string, wantSuccess bool, words string) {
		t.Helper()
		cmd := exec.Command("make", "-f", makefile, target, "SDK_JS_DIR="+builder, "SIDECAR_HOST_TABLE="+hostTable,
			"SIDECAR_CANDIDATE_DIR="+candidate, "SIDECAR_RELEASES="+releases, "SIDECAR_CLI_DIR="+cli)
		cmd.Dir = image
		cmd.Env = environmentWith("PATH="+tools+":"+os.Getenv("PATH"), "NVM_DIR="+builder, "TEST_RELEASE="+urTestVersion,
			"TEST_PUBLISHED="+published, "TEST_CLI="+cli)
		if output, err := cmd.CombinedOutput(); (err == nil) != wantSuccess || !strings.Contains(string(output), words) {
			t.Fatalf("%s: %v, want %q\n%s", target, err, words, output)
		}
	}
	makeTarget("stage-sidecar-candidate", true, "")

	// nothing fetched: no empty page as if nothing were published
	makeTarget("stage-sidecar", false, "make fetch-promoted-sidecar first")
	// nothing published: what an earlier build left goes, and nothing takes its place
	copyTestContent(t, filepath.Join(origin, "v1", "loader.js"), "stale unchecked loader")
	copyTestContent(t, filepath.Join(site, "ur", "latest.json"), "a stale statement")
	copyTestContent(t, filepath.Join(site, "install.sh"), "the installer")
	makeTarget("fetch-promoted-sidecar", true, "no release of ur is published yet")
	makeTarget("stage-sidecar-default", true, "")
	makeTarget("stage-sidecar-image", true, "")
	if files := channelFiles(t, origin); len(files) != 0 {
		t.Fatalf("the key origin serves %v with no release", files)
	}
	if files := channelFiles(t, site); len(files) != 1 || files["install.sh"] == "" {
		t.Fatalf("ur.io/app serves %v with no release", files)
	}

	// the release as run.sh's own ur step uploads it
	native := t.TempDir()
	for _, name := range urTableNames(t, urTestVersion) {
		copyTestContent(t, filepath.Join(native, name), "final native artifact")
	}
	section := componentRegion(t, "ur_browser_files=(", "builder_message \"ur ")
	publish := exec.Command("zsh", "-f", "-c", `set -e
ur_commit=`+urTestCommit+`
github_release_upload() { cp "$2" "$PUBLISHED/$1"; }
error_trap() { return $?; }
builder_message() { :; }
`+section)
	workspace := t.TempDir()
	writeRemovalFixtures(t, filepath.Join(workspace, "mmm", "ur.io", "astro", "public", "app"))
	publish.Env = environmentWith("WARP_HOME="+workspace, "BUILD_HOME="+filepath.Dir(rolloutRoot(t)), "BUILD_OUT="+t.TempDir(),
		"EXTERNAL_WARP_VERSION="+urTestVersion, "UR_BROWSER_OUT="+candidate, "UR_OUT="+native, "PUBLISHED="+published)
	if output, err := publish.CombinedOutput(); err != nil {
		t.Fatalf("publish the browser assets and the statement: %v\n%s", err, output)
	}
	makeTarget("fetch-promoted-sidecar", true, "fetched ur "+urTestVersion)
	makeTarget("stage-sidecar-image", true, "")
	served := channelFiles(t, origin)
	if len(served) != len(browserTestFiles) {
		t.Fatalf("served %d files", len(served))
	}
	for _, name := range browserTestFiles {
		staged, err := os.ReadFile(filepath.Join(candidate, "v1", name))
		if err != nil || !bytes.Equal(staged, []byte(served["v1/"+name])) {
			t.Fatalf("%s differs from the release's: %v", name, err)
		}
	}
	wasmHash := fmt.Sprintf("%x", sha256.Sum256([]byte(served["v1/sidecar.wasm"])))
	if !strings.Contains(served["v1/loader.js"], wasmHash) || !strings.HasPrefix(served["v1/worker.js"], "// matching runtime") {
		t.Fatal("served loader pin or Worker runtime differs from the candidate")
	}
	statement, err := os.ReadFile(filepath.Join(published, "ur-release.json"))
	if err != nil {
		t.Fatal(err)
	}
	pages := channelFiles(t, site)
	if len(pages) != 2 || pages["ur/latest.json"] != string(statement) {
		t.Fatalf("ur.io/app serves %v", pages)
	}

	// Whatever is refused leaves the last whole copies, and no file of another build is taken.
	unchanged := func(step string) {
		t.Helper()
		if !maps.Equal(channelFiles(t, origin), served) || !maps.Equal(channelFiles(t, site), pages) {
			t.Fatalf("%s changed the served copies", step)
		}
	}
	kept := filepath.Join(releases, "ur-site", "release")
	for _, name := range append([]string{"ur-release.json"}, browserTestFiles...) {
		path := filepath.Join(kept, name)
		good, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		copyTestContent(t, path, "later candidate")
		makeTarget("stage-sidecar-image", false, "does not verify")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		makeTarget("stage-sidecar-image", false, "does not verify")
		copyTestContent(t, path, string(good))
	}
	unchanged("a changed release")
	copyTestContent(t, filepath.Join(published, "refused"), "")
	makeTarget("fetch-promoted-sidecar", false, "refused the release")
	if err := os.Remove(filepath.Join(published, "refused")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(published, "ur-release.json")); err != nil {
		t.Fatal(err)
	}
	makeTarget("fetch-promoted-sidecar", false, "a release was fetched before")
	makeTarget("stage-sidecar-image", true, "")
	unchanged("a refused release")
}
