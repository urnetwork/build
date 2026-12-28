// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ur.io's build copies (mmm's Makefile and sidecar.ur.io/promoted.py) serve exactly what ur's check of its newest release
// passed: the four browser files the release built, and its statement as the signed-out page's latest.json. A refused, a
// changed or an unfetched release stops the build, and with none published there is no copy at all.
func TestBrowserOriginServesTheSignedRelease(t *testing.T) {
	mmmSource := filepath.Join(rolloutRoot(t), "..", "..", "mmm")
	if _, err := os.Stat(filepath.Join(mmmSource, "sidecar.ur.io", "promoted.py")); os.IsNotExist(err) {
		t.Skip("the mmm checkout is required for the browser image fixture")
	}
	// run.sh changes into mmm and runs make there, so make names stage.mjs by its physical path. With -f from
	// another directory make keeps a linked checkout's path, for which stage.mjs does not take itself as the program.
	mmmSource, err := filepath.EvalSymlinks(mmmSource)
	if err != nil {
		t.Fatal(err)
	}
	makefile := filepath.Join(mmmSource, "mmm", "Makefile")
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
	// each program with the one that it is packed from, which the release keeps
	copyTestContent(t, filepath.Join(builder, "Makefile"), "build_sidecar_page_wasm:\n\ttest ! -e wasm/sidecar_page.wasm\n\tmkdir -p wasm\n"+
		"\tprintf 'candidate wasm\\nbuild\\t-tags=sidecar_page\\n' > wasm/sidecar_page.wasm\n\tprintf unpacked > wasm/sidecar_page.unpacked.wasm\n"+
		"\tprintf '// matching runtime' > wasm/wasm_exec.js\n"+
		"build_sidecar_store_wasm:\n\ttest ! -e wasm/sidecar-store.wasm\n\tprintf 'candidate store wasm' > wasm/sidecar-store.wasm\n"+
		"\tprintf unpacked > wasm/sidecar-store.unpacked.wasm\n"+
		"build_sidecar_proof_wasm:\n\ttest ! -e wasm/sidecar-proof.wasm\n\tprintf 'candidate proof wasm' > wasm/sidecar-proof.wasm\n"+
		"\tprintf unpacked > wasm/sidecar-proof.unpacked.wasm\n"+
		"build_sidecar_tuning_wasm:\n\ttest ! -e wasm/sidecar-tuning.wasm\n\tprintf 'candidate tuning wasm' > wasm/sidecar-tuning.wasm\n"+
		"\tprintf unpacked > wasm/sidecar-tuning.unpacked.wasm\n"+
		"build_sidecar_cloud_wasm:\n\ttest ! -e wasm/sidecar-cloud.wasm\n\tprintf 'candidate cloud wasm' > wasm/sidecar-cloud.wasm\n"+
		"\tprintf unpacked > wasm/sidecar-cloud.unpacked.wasm\n"+
		"build_sidecar_whole_wasm:\n\ttest ! -e wasm/sidecar-whole.wasm\n\tprintf 'candidate whole wasm\\nbuild\\t-tags=sidecar_page,sidecar_page_whole\\n' > wasm/sidecar-whole.wasm\n"+
		"\tprintf unpacked > wasm/sidecar-whole.unpacked.wasm\n")
	// go builds the stand-in from the sidecar checkout the caller names
	tools := t.TempDir()
	copyTestContent(t, filepath.Join(tools, "ur"), urStandIn)
	copyTestContent(t, filepath.Join(tools, "go"), `#!/bin/sh
set -eu
test "$PWD" = "$TEST_CLI" && test "$GOWORK" = off
test "$1 $2 $3 $5" = "build -trimpath -o ./ur"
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
	// the release's list of AI models, from sidecar's version directory
	copyTestContent(t, filepath.Join(workspace, "build", "sidecar", "v2026", "infer_manifest.json"), "{}\n")
	// the own cloud's files, with a stand-in for their check
	cloudImages := t.TempDir()
	for _, name := range cloudReleaseNames(urTestVersion) {
		copyTestContent(t, filepath.Join(cloudImages, name), "cloud fixture")
	}
	copyTestContent(t, filepath.Join(workspace, "build", "cloud", "release-check.zsh"), `[[ "$1 $2 $3" == "images `+urTestVersion+` `+urTestCommit+`" ]] || exit 1
print -rl -- ${(o)$(ls "$5")}
`)
	allDirectory, err := filepath.Abs(rolloutRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(allDirectory, filepath.Join(workspace, "build", "all")); err != nil {
		t.Fatal(err)
	}
	publish.Env = environmentWith("WARP_HOME="+workspace, "BUILD_HOME="+filepath.Join(workspace, "build"), "GO_MOD_VERSION=2026", "BUILD_OUT="+t.TempDir(),
		"EXTERNAL_WARP_VERSION="+urTestVersion, "UR_BROWSER_OUT="+candidate, "UR_OUT="+native, "UR_CLOUD_IMAGES="+cloudImages, "PUBLISHED="+published)
	if output, err := publish.CombinedOutput(); err != nil {
		t.Fatalf("publish the browser assets and the statement: %v\n%s", err, output)
	}
	signTestRelease(t, published)
	makeTarget("fetch-promoted-sidecar", true, "fetched ur "+urTestVersion)
	makeTarget("stage-sidecar-image", true, "")
	served := channelFiles(t, origin)
	// ur.io's release has the program for a browser's moving storage too (allowed-origins.json's whole_program)
	browserFiles := append(slices.Clone(browserTestFiles), "sidecar-whole.wasm")
	// what is served beside the release's files is a compressed copy of one of them, for nginx (precompress.mjs)
	for path, data := range served {
		name := strings.TrimPrefix(path, "v1/")
		if slices.Contains(browserFiles, name) {
			continue
		}
		plain, isGzip := strings.CutSuffix(path, ".gz")
		if !isGzip {
			plain = strings.TrimSuffix(path, ".br")
		}
		if plain == path || served[plain] == "" {
			t.Fatalf("%s is served, and the release has no such file", path)
		}
		if !isGzip {
			continue
		}
		reader, err := gzip.NewReader(strings.NewReader(data))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if unpacked, err := io.ReadAll(reader); err != nil || string(unpacked) != served[plain] {
			t.Fatalf("%s isn't %s: %v", path, plain, err)
		}
	}
	for _, name := range browserFiles {
		staged, err := os.ReadFile(filepath.Join(candidate, "v1", name))
		if err != nil || !bytes.Equal(staged, []byte(served["v1/"+name])) {
			t.Fatalf("%s differs from the release's: %v", name, err)
		}
	}
	for _, name := range []string{"v1/sidecar.wasm", "v1/sidecar-store.wasm", "v1/sidecar-proof.wasm", "v1/sidecar-tuning.wasm", "v1/sidecar-cloud.wasm", "v1/sidecar-whole.wasm"} {
		if !strings.Contains(served["v1/loader.js"], fmt.Sprintf("%x", sha256.Sum256([]byte(served[name])))) {
			t.Fatalf("the served loader doesn't pin the candidate's %s", name)
		}
	}
	if !strings.HasPrefix(served["v1/worker.js"], "// matching runtime") {
		t.Fatal("the served Worker's runtime differs from the candidate's")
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
	for _, name := range append([]string{"ur-release.json"}, browserFiles...) {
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

// The program for a browser's moving storage is uploaded and signed exactly where the candidate has it.
func TestRunPublishesTheWholeProgramOnlyWhereItIsStaged(t *testing.T) {
	section := componentRegion(t, "ur_browser_files=(", "# The cloud wizard's images")
	for _, isStaged := range []bool{false, true} {
		candidate := t.TempDir()
		want := []string{}
		for _, name := range browserTestFiles {
			if name == "sidecar-whole.wasm" {
				continue
			}
			copyTestContent(t, filepath.Join(candidate, "v1", name), "browser fixture: "+name)
			want = append(want, name)
		}
		if isStaged {
			copyTestContent(t, filepath.Join(candidate, "v1", "sidecar-whole.wasm"), "the whole program")
			want = append(want, "sidecar-whole.wasm")
		}
		publish := exec.Command("zsh", "-f", "-e", "-c", `github_release_upload() { test -s "$2" && print -r -- "upload $1"; }
`+section+`
print -rl -- "${ur_browser_sums[@]}"`)
		publish.Env = environmentWith("UR_BROWSER_OUT=" + candidate)
		output, err := publish.CombinedOutput()
		if err != nil {
			t.Fatalf("publish the browser files: %v\n%s", err, output)
		}
		lines := []string{}
		for _, name := range want {
			lines = append(lines, "upload "+name)
		}
		for _, name := range want {
			lines = append(lines, "-also", name+"="+candidate+"/v1/"+name)
		}
		if got := strings.TrimSpace(string(output)); got != strings.Join(lines, "\n") {
			t.Errorf("with the whole program staged %v, run.sh does\n%s\nwant\n%s", isStaged, got, strings.Join(lines, "\n"))
		}
	}
}
