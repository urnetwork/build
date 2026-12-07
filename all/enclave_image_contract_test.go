// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The recipe fixture records its two local invocations and emits tiny raw file stand-ins.
const enclaveImageRecipeFixture = `#!/bin/sh
set -eu
leg=$(basename "$PWD")
test "$HOME" = "$PWD/home"
test "$TMPDIR" = "$PWD/tmp"
test "$XDG_CACHE_HOME" = "$HOME/.cache"
test "$XDG_CONFIG_HOME" = "$HOME/.config"
test "$XDG_DATA_HOME" = "$HOME/.local/share"
test "$XDG_STATE_HOME" = "$HOME/.local/state"
test "$XDG_RUNTIME_DIR" = "$PWD/runtime"
test "$1" != "$ENCLAVE_ORIGINAL_INPUT"
test "$2" = "$PWD/image"
test "$3" = 2026.12.7-1
marker=$(dirname "$0")/../container/recipe-marker
test "$(cat "$marker")" = 'pinned recipe'
printf 'used in %s\n' "$leg" > "$marker"
for artifact in ur pig rust-toolchain.tar linux-image-ur-enclave.deb guest.packages.lock container.packages.lock; do
    test "$(cat "$1/$artifact")" = "fixture $artifact"
done
test -r "$1/artifacts.sha256"
test "$(cat "$ENCLAVE_PRIOR_IMAGE")" = 'previous image'
printf '%s\n' "$leg" >> "$ENCLAVE_CALLS"
mkdir "$2"
case "$ENCLAVE_FIXTURE_MODE:$leg" in
    different:second) printf 'synthetic imagf\n' > "$2/ur-enclave.raw" ;;
    failed:second) printf 'unfinished image\n' > "$2/ur-enclave.raw"; exit 9 ;;
    missing:second) exit 0 ;;
    symlink:second) ln -s "$ENCLAVE_PRIOR_IMAGE" "$2/ur-enclave.raw" ;;
    *) printf 'synthetic image\n' > "$2/ur-enclave.raw" ;;
esac
`

// Exercises the Build wrapper over pinned recipe bytes, isolated runs and already-existing local output.
func TestEnclaveImageDoubleBuildCompares(t *testing.T) {
	workspace := t.TempDir()
	repository := filepath.Join(workspace, "sidecar")
	input := filepath.Join(workspace, "inputs")
	fixtureHome := filepath.Join(workspace, "home")
	fixtureTmp := filepath.Join(workspace, "tmp")
	for _, directory := range []string{
		filepath.Join(repository, "enclave", "image"),
		filepath.Join(repository, "enclave", "container"),
		input, fixtureHome, fixtureTmp,
	} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	environment := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + fixtureHome, "TMPDIR=" + fixtureTmp,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C",
	}
	git := func(args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), "git", args...)
		command.Dir = repository
		command.Env = environment
		data, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture git %v: %v\n%s", args, err, data)
		}
		return strings.TrimSpace(string(data))
	}
	git("init", "--quiet", "--template=")
	fixtureRecipe := filepath.Join(repository, "enclave", "image", "build.sh")
	if err := os.WriteFile(fixtureRecipe, []byte(enclaveImageRecipeFixture), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(repository, "enclave", "container", "recipe-marker")
	if err := os.WriteFile(marker, []byte("pinned recipe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "enclave")
	git("-c", "user.name=Image Fixture", "-c", "user.email=image-fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Pin the fixture recipe")
	commit := git("rev-parse", "HEAD")
	if err := os.WriteFile(fixtureRecipe, []byte("#!/bin/sh\nexit 93\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	artifacts := []string{"ur", "pig", "rust-toolchain.tar", "linux-image-ur-enclave.deb", "guest.packages.lock", "container.packages.lock"}
	var manifest strings.Builder
	for _, artifact := range artifacts {
		data := []byte("fixture " + artifact + "\n")
		if err := os.WriteFile(filepath.Join(input, artifact), data, 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256(data), artifact)
	}
	manifestPath := filepath.Join(input, "artifacts.sha256")
	if err := os.WriteFile(manifestPath, []byte(manifest.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	allDir := rolloutRoot(t)
	if !filepath.IsAbs(allDir) {
		var err error
		allDir, err = os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
	}
	wrapper := filepath.Join(allDir, "..", "enclave", "build.sh")
	const prior = "previous image\n"
	cases := []struct {
		mode    string
		refusal string
	}{
		{mode: "matching"},
		{mode: "different", refusal: "the two verified enclave images differ"},
		{mode: "failed", refusal: "second enclave image build failed"},
		{mode: "missing", refusal: "second enclave image build produced no regular image"},
		{mode: "symlink", refusal: "second enclave image build produced no regular image"},
	}
	for _, test := range cases {
		caseDir := t.TempDir()
		output := filepath.Join(caseDir, "output")
		if err := os.Mkdir(output, 0o700); err != nil {
			t.Fatal(err)
		}
		image := filepath.Join(output, "ur-enclave.raw")
		if err := os.WriteFile(image, []byte(prior), 0o600); err != nil {
			t.Fatal(err)
		}
		reader, err := os.Open(image)
		if err != nil {
			t.Fatal(err)
		}
		calls := filepath.Join(caseDir, "calls")
		command := exec.CommandContext(t.Context(), wrapper, repository, commit, input, output, "2026.12.7-1")
		command.Env = append(slices.Clone(environment), "ENCLAVE_FIXTURE_MODE="+test.mode, "ENCLAVE_CALLS="+calls,
			"ENCLAVE_ORIGINAL_INPUT="+input, "ENCLAVE_PRIOR_IMAGE="+image)
		log, runErr := command.CombinedOutput()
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
		} else if runErr == nil || !strings.Contains(string(log), test.refusal) {
			t.Errorf("%s build returned %v\n%s, want %q", test.mode, runErr, log, test.refusal)
		}
		if data, err := os.ReadFile(image); err != nil || string(data) != wantImage {
			t.Errorf("%s build left image %q (%v), want %q", test.mode, data, err, wantImage)
		}
		if data, err := os.ReadFile(calls); err != nil || string(data) != "first\nsecond\n" {
			t.Errorf("%s build used recipe legs %q (%v)", test.mode, data, err)
		}
		if entries, err := os.ReadDir(output); err != nil || len(entries) != 1 || entries[0].Name() != "ur-enclave.raw" {
			t.Errorf("%s build left unexpected local output entries %v (%v)", test.mode, entries, err)
		}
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
