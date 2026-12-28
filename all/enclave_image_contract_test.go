// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The recipe fixture records local invocations and emits tiny raw file stand-ins.
const enclaveImageRecipeFixture = `#!/bin/sh
set -eu
leg=$(basename "$PWD")
mode=${3#fixture-}
case "$mode" in
    gcp) test "$#" = 5 && test "$4:$5" = debian:cloud:gcp || exit 96 ;;
    aws) test "$#" = 5 && test "$4:$5" = ubuntu:cloud:aws || exit 96 ;;
    *) test "$#" = 3 || exit 96 ;;
esac
config=$(dirname "$0")/../container
test "$(cat "$config/recipe-marker")" = 'pinned recipe'
fixture=$(cat "$config/fixture-root")
test "${PATH%%:*}" = "$fixture/tools"
test -z "${MKOSI_CONFIG-}${SOURCE_DATE_EPOCH-}${PYTHONPATH-}${PYTHONHOME-}${GIT_DIR-}${GIT_CONFIG_GLOBAL-}${TAR_OPTIONS-}"
test "$HOME" = "$PWD/home"
test "$TMPDIR" = "$PWD/tmp"
test "$XDG_CACHE_HOME" = "$HOME/.cache"
test "$XDG_CONFIG_HOME" = "$HOME/.config"
test "$XDG_DATA_HOME" = "$HOME/.local/share"
test "$XDG_STATE_HOME" = "$HOME/.local/state"
test "$XDG_RUNTIME_DIR" = "$PWD/runtime"
test "$1" = "$PWD/snapshot/inputs"
test "$2" = "$PWD/image"
for artifact in ur rust-toolchain.tar jj.tar.gz template-tools.tar linux-image-ur-enclave.deb guest.packages.lock container.packages.lock; do
    test "$(cat "$1/$artifact")" = "fixture $artifact"
done
test -r "$1/artifacts.sha256"
for staged in "$1"/*; do
    case "${staged##*/}" in
        artifacts.sha256|ur|rust-toolchain.tar|jj.tar.gz|template-tools.tar|linux-image-ur-enclave.deb|guest.packages.lock|container.packages.lock) ;;
        *) echo "fixture recipe was staged ${staged##*/}" >&2; exit 95 ;;
    esac
done
prior="$fixture/outputs/$mode/ur-enclave.raw"
test "$(cat "$prior")" = 'previous image'
printf 'fixture leg %s\n' "$leg"
mkdir "$2"
case "$mode:$leg" in
    missing-root:second) ;;
    changed-root:second) printf '%064d\n' 2 > "$2/ur-enclave.roothash" ;;
    malformed-root:second) printf '%064s\n' x > "$2/ur-enclave.roothash" ;;
    linked-root:second) ln -s "$PWD/../first/image/ur-enclave.roothash" "$2/ur-enclave.roothash" ;;
    *) printf '%064d\n' 1 > "$2/ur-enclave.roothash" ;;
esac
case "$mode:$leg" in
    matching:*) printf 'synthetic image\n' > "$2/ur-enclave.raw" ;;
    different:second) printf 'synthetic imagf\n' > "$2/ur-enclave.raw" ;;
    failed:second) printf 'unfinished image\n' > "$2/ur-enclave.raw"; exit 9 ;;
    missing:second) exit 0 ;;
    symlink:second) ln -s "$prior" "$2/ur-enclave.raw" ;;
    input-mutation:first)
        chmod u+w "$1/ur"
        printf 'changed input\n' > "$1/ur"
        printf 'synthetic image\n' > "$2/ur-enclave.raw" ;;
    recipe-mutation:first)
        printf 'changed recipe\n' > "$config/recipe-marker"
        printf 'synthetic image\n' > "$2/ur-enclave.raw" ;;
    seed-mutation:first)
        chmod u+w "$PWD/../seed/inputs/ur"
        printf 'changed seed\n' > "$PWD/../seed/inputs/ur"
        printf 'synthetic image\n' > "$2/ur-enclave.raw" ;;
    output-mutation:second)
        printf 'synthetic imagf\n' > "$PWD/../first/image/ur-enclave.raw"
        printf 'synthetic imagf\n' > "$2/ur-enclave.raw" ;;
    *) printf 'synthetic image\n' > "$2/ur-enclave.raw" ;;
esac
`

// Checks pinned recipe bytes, input isolation and local replacement through a synthetic builder.
func TestEnclaveImageDoubleBuildCompares(t *testing.T) {
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repository := filepath.Join(workspace, "sidecar")
	input := filepath.Join(workspace, "inputs")
	fixtureHome := filepath.Join(workspace, "home")
	fixtureTmp := filepath.Join(workspace, "tmp")
	tools := filepath.Join(workspace, "tools")
	oldTools := filepath.Join(workspace, "old-tools")
	noGitTools := filepath.Join(workspace, "no-git-tools")
	poison := filepath.Join(workspace, "ambient")
	config := filepath.Join(repository, "enclave", "container")
	for _, directory := range []string{filepath.Join(repository, "enclave", "image"), config, input, fixtureHome, fixtureTmp, tools, oldTools, noGitTools, poison} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	setupEnv := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + fixtureHome, "TMPDIR=" + fixtureTmp,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C",
	}
	git := func(args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), "git", args...)
		command.Dir = repository
		command.Env = setupEnv
		data, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture git %v: %v\n%s", args, err, data)
		}
		return strings.TrimSpace(string(data))
	}
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--quiet", "--template=")
	fixtureRecipe := filepath.Join(repository, "enclave", "image", "build.sh")
	marker := filepath.Join(config, "recipe-marker")
	write(fixtureRecipe, enclaveImageRecipeFixture, 0o755)
	snapshot := filepath.Join(repository, "enclave", "image", "snapshot.conf")
	write(snapshot, "Environment=SOURCE_DATE_EPOCH=1757203200\n", 0o600)
	if err := os.MkdirAll(filepath.Join(filepath.Dir(snapshot), "ubuntu"), 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(filepath.Dir(snapshot), "ubuntu", "snapshot.conf"), "Environment=SOURCE_DATE_EPOCH=1757203200\n", 0600)
	write(marker, "pinned recipe\n", 0o600)
	write(filepath.Join(config, "fixture-root"), workspace+"\n", 0o600)
	write(filepath.Join(repository, ".gitattributes"), "enclave/image/build.sh export-ignore\n", 0o600)
	git("add", "--", ".gitattributes", "enclave")
	git("-c", "user.name=Image Fixture", "-c", "user.email=image-fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Pin the fixture recipe")
	commit := git("rev-parse", "HEAD")
	recipeBlob := git("rev-parse", "HEAD:enclave/image/build.sh")
	write(snapshot, "[Build]\n", 0o600)
	git("add", "--", "enclave/image/snapshot.conf")
	git("-c", "user.name=Image Fixture", "-c", "user.email=image-fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Omit the pinned epoch in this fixture")
	noEpoch := git("rev-parse", "HEAD")
	// what run.sh's go_mod_fork makes of a commit that it releases: the recipe is in the version folder
	treeOf := func(folders map[string]string) string {
		var entries strings.Builder
		for name, tree := range folders {
			fmt.Fprintf(&entries, "040000 tree %s\t%s\n", tree, name)
		}
		command := exec.CommandContext(t.Context(), "git", "mktree")
		command.Dir, command.Env, command.Stdin = repository, setupEnv, strings.NewReader(entries.String())
		data, err := command.Output()
		if err != nil {
			t.Fatalf("fixture git mktree: %v", err)
		}
		return strings.TrimSpace(string(data))
	}
	commitOf := func(folders map[string]string) string {
		return git("-c", "user.name=Image Fixture", "-c", "user.email=image-fixture@example.invalid", "-c", "commit.gpgsign=false", "commit-tree", "-m", "A fixture's folders", treeOf(folders))
	}
	recipeTree := git("rev-parse", commit+":enclave")
	versionTree := treeOf(map[string]string{"enclave": recipeTree})
	released := commitOf(map[string]string{"cli": recipeTree, "v2026": versionTree})
	noRecipe := commitOf(map[string]string{"cli": versionTree})
	twoRecipes := commitOf(map[string]string{"enclave": recipeTree, "v2026": versionTree})
	write(fixtureRecipe, "#!/bin/sh\nexit 93\n", 0o755)
	gitInfo := filepath.Join(repository, ".git", "info")
	if err := os.MkdirAll(gitInfo, 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(gitInfo, "attributes"), "enclave/container/recipe-marker export-ignore\n", 0o600)
	globalAttributes := filepath.Join(poison, "attributes")
	globalConfig := filepath.Join(poison, "config")
	write(globalAttributes, "enclave/container/fixture-root export-ignore\n", 0o600)
	git("config", "--file", globalConfig, "core.attributesFile", globalAttributes)

	gitProgram, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	python := exec.CommandContext(t.Context(), "python3", "-I", "-S", "-c", "import os, sys; print(os.path.realpath(sys.executable))")
	pythonOutput, err := python.CombinedOutput()
	if err != nil {
		t.Fatalf("finding the fixture Python: %v\n%s", err, pythonOutput)
	}
	pythonProgram := strings.TrimSpace(string(pythonOutput))
	if !filepath.IsAbs(gitProgram) || !filepath.IsAbs(pythonProgram) {
		t.Fatal("the fixture Git and Python need absolute tool paths")
	}
	if err := os.Symlink(gitProgram, filepath.Join(tools, "fixture-git")); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{tools, oldTools, noGitTools} {
		if err := os.Symlink(pythonProgram, filepath.Join(directory, "python3")); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(tools, "git"), `#!/bin/sh
set -eu
if [ "${1-}" != --no-lazy-fetch ] || [ -n "${GIT_NO_LAZY_FETCH-}" ]; then
    echo 'fixture Git requires the global no-fetch option' >&2
    exit 97
fi
exec "${0%/*}/fixture-git" "$@"
`, 0o755)
	write(filepath.Join(oldTools, "git"), `#!/bin/sh
case "${1-}" in
    --no-lazy-fetch) echo 'unknown option: --no-lazy-fetch' >&2; exit 129 ;;
    --version) echo 'git version 2.39.5' ;;
    *) exit 98 ;;
esac
`, 0o755)
	for _, name := range []string{"git", "python3"} {
		write(filepath.Join(poison, name), "#!/bin/sh\necho 'ambient tool was called' >&2\nexit 96\n", 0o755)
	}

	artifacts := []string{"ur", "rust-toolchain.tar", "jj.tar.gz", "template-tools.tar", "linux-image-ur-enclave.deb", "guest.packages.lock", "container.packages.lock"}
	var manifest strings.Builder
	for _, artifact := range artifacts {
		data := "fixture " + artifact + "\n"
		write(filepath.Join(input, artifact), data, 0o600)
		fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256([]byte(data)), artifact)
	}
	manifestPath := filepath.Join(input, "artifacts.sha256")
	write(manifestPath, manifest.String(), 0o600)
	// An input directory prepared before PiG was dropped (CO-117, D-HIMP-20) may still hold it; the wrapper stages
	// only its named inputs, so the fixture recipe, which refuses anything else, never sees it.
	write(filepath.Join(input, "pig"), "fixture pig\n", 0o600)

	allDir := rolloutRoot(t)
	if !filepath.IsAbs(allDir) {
		allDir, err = os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
	}
	wrapper := filepath.Join(allDir, "..", "enclave", "build.sh")
	const prior = "previous image\n"
	cases := []struct {
		mode              string
		refusal           string
		legs              int
		toolDirectory     string
		beforeScratch     bool
		missingRecipeBlob bool
		distribution      string
		launch            string
	}{
		{mode: "matching", legs: 2},
		{mode: "gcp", distribution: "debian", launch: "cloud:gcp", legs: 2},
		{mode: "aws", distribution: "ubuntu", launch: "cloud:aws", legs: 2},
		{mode: "mixed", distribution: "ubuntu", launch: "cloud:gcp", refusal: "invalid measured cloud and distribution"},
		{mode: "invalid", distribution: "debian", launch: "env", refusal: "invalid measured cloud and distribution"},
		{mode: "released", legs: 2},
		{mode: "no-recipe", refusal: "the commit has the image recipe in no folder"},
		{mode: "two-recipes", refusal: "the commit has the image recipe in enclave and v2026"},
		{mode: "missing-epoch", refusal: "missing or ambiguous snapshot build epoch"},
		{mode: "missing-root", refusal: "second enclave image build produced no verified payload root", legs: 2},
		{mode: "malformed-root", refusal: "second enclave image build produced an invalid payload root", legs: 2},
		{mode: "linked-root", refusal: "second enclave image build produced no verified payload root", legs: 2},
		{mode: "changed-root", refusal: "the two verified enclave payload roots differ", legs: 2},
		{mode: "different", refusal: "the two verified enclave images differ", legs: 2},
		{mode: "failed", refusal: "second enclave image build failed", legs: 2},
		{mode: "missing", refusal: "second enclave image build produced no regular image", legs: 2},
		{mode: "symlink", refusal: "second enclave image build produced no regular image", legs: 2},
		{mode: "input-mutation", refusal: "staged source or inputs changed during the first build", legs: 1},
		{mode: "recipe-mutation", refusal: "staged source or inputs changed during the first build", legs: 1},
		{mode: "seed-mutation", refusal: "staged source or inputs changed before the second build", legs: 1},
		{mode: "output-mutation", refusal: "the two verified enclave images differ", legs: 2},
		{mode: "unsupported-git", refusal: "the approved Git could not enable --no-lazy-fetch", toolDirectory: oldTools, beforeScratch: true},
		{mode: "git-not-supplied", refusal: "the approved tool directory must supply an executable Git", toolDirectory: noGitTools, beforeScratch: true},
		{mode: "missing-object", refusal: "cannot read a pinned recipe blob from local Git", missingRecipeBlob: true},
	}
	ambient := []string{
		"PATH=" + poison, "HOME=" + fixtureHome, "XDG_CACHE_HOME=" + poison,
		"GIT_DIR=" + poison, "GIT_CONFIG_GLOBAL=" + globalConfig, "PYTHONPATH=" + poison,
		"PYTHONHOME=" + poison, "MKOSI_CONFIG=" + poison, "SOURCE_DATE_EPOCH=ambient", "TAR_OPTIONS=--fixture-invalid",
	}
	for _, test := range cases {
		output := filepath.Join(workspace, "outputs", test.mode)
		if err := os.MkdirAll(output, 0o700); err != nil {
			t.Fatal(err)
		}
		image := filepath.Join(output, "ur-enclave.raw")
		write(image, prior, 0o600)
		reader, err := os.Open(image)
		if err != nil {
			t.Fatal(err)
		}
		toolDirectory := test.toolDirectory
		if toolDirectory == "" {
			toolDirectory = tools
		}
		scratch := fixtureTmp
		if test.beforeScratch {
			scratch = filepath.Join(workspace, test.mode+"-unallocated")
		}
		if test.missingRecipeBlob {
			// The local fixture has no remote. Keep the recipe object out of the database for this one call.
			object := filepath.Join(repository, ".git", "objects", recipeBlob[:2], recipeBlob[2:])
			backup := filepath.Join(workspace, "recipe-blob")
			if err := os.Rename(object, backup); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Rename(backup, object); err != nil {
					t.Error(err)
				}
			})
		}
		selectedCommit := commit
		switch test.mode {
		case "missing-epoch":
			selectedCommit = noEpoch
		case "released":
			selectedCommit = released
		case "no-recipe":
			selectedCommit = noRecipe
		case "two-recipes":
			selectedCommit = twoRecipes
		}
		arguments := []string{repository, selectedCommit, input, output, "fixture-" + test.mode, toolDirectory}
		distribution := "debian"
		if test.launch != "" {
			distribution = test.distribution
			arguments = append(arguments, distribution, test.launch)
		}
		command := exec.CommandContext(t.Context(), wrapper, arguments...)
		command.Env = append(slices.Clone(ambient), "TMPDIR="+scratch)
		var diagnostics bytes.Buffer
		command.Stderr = &diagnostics
		report, runErr := command.Output()
		log := diagnostics.Bytes()
		if test.refusal != "" && len(report) != 0 {
			t.Errorf("%s emitted a report for a refused build", test.mode)
		}
		if test.beforeScratch {
			if _, err := os.Lstat(scratch); !os.IsNotExist(err) {
				t.Errorf("%s used the unallocated scratch directory: %v", test.mode, err)
			}
		}
		oldImage, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || string(oldImage) != prior {
			t.Fatalf("%s build changed the open prior image: %q (%v)", test.mode, oldImage, err)
		}
		wantImage := prior
		if test.refusal == "" {
			if runErr != nil {
				t.Fatalf("%s build failed: %v\n%s", test.mode, runErr, log)
			}
			wantImage = "synthetic image\n"
			wantReport := map[string]any{
				"format": 1, "version": "fixture-" + test.mode, "sidecar_commit": selectedCommit,
				"distribution": distribution, "source_date_epoch": 1757203200,
				"sha256":              fmt.Sprintf("%x", sha256.Sum256([]byte(wantImage))),
				"payload_root_sha256": fmt.Sprintf("%064d", 1),
			}
			var record map[string]any
			if err := json.Unmarshal(report, &record); err != nil {
				t.Fatalf("invalid reproduction report: %v", err)
			}
			got, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(wantReport)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("wrong image reproduction report %s, %v", report, err)
			}
		} else if runErr == nil || !strings.Contains(string(log), test.refusal) {
			t.Errorf("%s build returned %v\n%s, want %q", test.mode, runErr, log, test.refusal)
		}
		if data, err := os.ReadFile(image); err != nil || string(data) != wantImage {
			t.Errorf("%s build left image %q (%v), want %q", test.mode, data, err, wantImage)
		}
		var legs []string
		for _, line := range strings.Split(string(log), "\n") {
			if leg, found := strings.CutPrefix(line, "fixture leg "); found {
				legs = append(legs, leg)
			}
		}
		if !slices.Equal(legs, []string{"first", "second"}[:test.legs]) {
			t.Errorf("%s build used recipe legs %v\n%s", test.mode, legs, log)
		}
		if entries, err := os.ReadDir(output); err != nil || len(entries) != 1 || entries[0].Name() != "ur-enclave.raw" {
			t.Errorf("%s build left unexpected local output entries %v (%v)", test.mode, entries, err)
		}
	}
	if entries, err := os.ReadDir(fixtureTmp); err != nil || len(entries) != 0 {
		t.Errorf("the builds left scratch entries %v (%v)", entries, err)
	}
	for _, artifact := range artifacts {
		if data, err := os.ReadFile(filepath.Join(input, artifact)); err != nil || string(data) != "fixture "+artifact+"\n" {
			t.Errorf("the builds changed input %s: %q (%v)", artifact, data, err)
		}
	}
	if data, err := os.ReadFile(manifestPath); err != nil || string(data) != manifest.String() {
		t.Errorf("the builds changed the input manifest %q (%v)", data, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "pinned recipe\n" {
		t.Errorf("the builds changed the recipe checkout %q (%v)", data, err)
	}
}

// inputs.sh takes the recipe from a development checkout's top or from a release commit's version folder, and from no
// other: it goes on to build ur, the first thing that it makes, only with one recipe.
func TestEnclaveImageInputsTakeTheRecipeOfOneFolder(t *testing.T) {
	tools := t.TempDir()
	copyTestContent(t, filepath.Join(tools, "make"), "#!/bin/sh\necho fixture ur >&2\nexit 9\n")
	if err := os.Chmod(filepath.Join(tools, "make"), 0o700); err != nil {
		t.Fatal(err)
	}
	inputs, err := filepath.Abs(filepath.Join(rolloutRoot(t), "..", "enclave", "inputs.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		folders []string
		words   string
	}{
		{[]string{"enclave/image"}, "fixture ur"},
		{[]string{"v2026/enclave/image", "cli"}, "fixture ur"},
		{[]string{"cli"}, "has the image recipe in 0 folders, not in one"},
		{[]string{"enclave/image", "v2026/enclave/image"}, "has the image recipe in 2 folders, not in one"},
	} {
		sidecar, output := t.TempDir(), t.TempDir()
		for _, folder := range test.folders {
			if err := os.MkdirAll(filepath.Join(sidecar, folder), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		command := exec.CommandContext(t.Context(), "bash", inputs, sidecar, sidecar, filepath.Join(output, "cache"), filepath.Join(output, "inputs"))
		command.Env = environmentWith("PATH=" + tools + ":" + os.Getenv("PATH"))
		log, err := command.CombinedOutput()
		if err == nil || !strings.Contains(string(log), test.words) || test.words != "fixture ur" && strings.Contains(string(log), "fixture ur") {
			t.Errorf("with %v: %v, want %q\n%s", test.folders, err, test.words, log)
		}
	}
}
