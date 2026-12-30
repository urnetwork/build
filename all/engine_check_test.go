// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The stand-ins for make and go write each program under its own name, and say with which tags and targets they were asked.
func newEngineCheckHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	root := rolloutRoot(t)
	for _, name := range []string{"engine-check.sh", "ur/lib.sh", "ur/macos/engine-check.zsh", "ur/macos/ur-engine-Info.plist", "ur/macos/ur-engine.entitlements", "ur/windows/engine-check.ps1"} {
		copyTestFile(t, filepath.Join(root, name), filepath.Join(home, "all", name), 0o700)
	}
	copyTestContent(t, filepath.Join(home, "sidecar", "cmd", "enginecheck", "main.go"), "package main\n")
	writeTestEngineFiles(t, filepath.Join(home, "engine-files"))
	writeTestScript(t, filepath.Join(home, "tools", "make"), `#!/bin/sh
for argument in "$@"; do
	case "$argument" in
	OUT=*) out="${argument#OUT=}" ;;
	ENGINE_TARGETS=*) targets="${argument#ENGINE_TARGETS=}" ;;
	ENGINE_FILES=*) files="${argument#ENGINE_FILES=}" ;;
	esac
done
for target in $targets; do
	mkdir -p "$out/$target"
	[ ! -d "$files/$target" ] || cp "$files/$target"/* "$out/$target/"
	case "$target" in
	windows/*) echo engine > "$out/$target/ur-engine.exe" ;;
	*) echo engine > "$out/$target/ur-engine" ;;
	esac
done
`)
	writeTestScript(t, filepath.Join(home, "tools", "go"), `#!/bin/sh
[ -f cmd/enginecheck/main.go ] && [ "$CGO_ENABLED" = 0 ] || exit 41
while [ "$1" != -o ]; do shift; done
[ "$BROKEN" = "$GOOS/$GOARCH" ] || cp "$STUB_CHECK" "$2"
`)
	// says no where it is told to, crashes where it is told to, and else writes what it was asked
	writeTestScript(t, filepath.Join(home, "stub-check"), `#!/bin/sh
echo "$*" >> "$STUB_LOG"
while [ "$1" != -out ]; do shift; done
case "$2" in
*"${STUB_CRASHES:-none}".txt) exit 137 ;;
*"${STUB_SAYS_NO:-none}".txt) echo "no: stub" > "$2"; exit 1 ;;
esac
echo yes > "$2"
`)
	return home
}

func (home engineCheckHome) run(t *testing.T, env []string, program string, args ...string) (string, error) {
	t.Helper()
	command := exec.Command(program, args...)
	command.Env = environmentWith(append([]string{
		"BUILD_HOME=" + string(home), "UR_ENGINE_FILES_DIR=" + filepath.Join(string(home), "engine-files"), "HOME=" + filepath.Join(string(home), "person"), "STUB_CHECK=" + filepath.Join(string(home), "stub-check"),
		"STUB_LOG=" + filepath.Join(string(home), "log"), "PATH=" + filepath.Join(string(home), "tools") + string(os.PathListSeparator) + os.Getenv("PATH"),
	}, env...)...)
	output, err := command.CombinedOutput()
	return string(output), err
}

type engineCheckHome string

// The folder holds both programs of each target and what starts them, and one missing program stops it.
func TestEngineCheckMakesItsFolder(t *testing.T) {
	home := engineCheckHome(newEngineCheckHome(t))
	script := filepath.Join(string(home), "all", "engine-check.sh")
	folder := filepath.Join(string(home), "folder")
	if output, err := home.run(t, nil, "bash", script, folder); err != nil {
		t.Fatalf("%v:\n%s", err, output)
	}
	for _, name := range []string{
		"darwin/amd64/enginecheck", "darwin/amd64/ur-engine", "darwin/arm64/enginecheck", "darwin/arm64/ur-engine",
		"windows/amd64/enginecheck.exe", "windows/amd64/ur-engine.exe", "windows/arm64/enginecheck.exe", "windows/arm64/ur-engine.exe",
		"darwin/amd64/liblitert-lm.dylib", "darwin/arm64/liblitert-lm.dylib", "windows/amd64/litert-lm.dll", "windows/arm64/litert-lm.dll",
		"engine-check.zsh", "engine-check.ps1", "ur-engine-Info.plist", "ur-engine.entitlements",
	} {
		if _, err := os.Stat(filepath.Join(folder, name)); err != nil {
			t.Errorf("the folder has no %s", name)
		}
	}
	if output, err := home.run(t, nil, "bash", script, folder); err == nil || !strings.Contains(output, "is there already") {
		t.Errorf("a folder that is there was written over: %v\n%s", err, output)
	}
	if output, err := home.run(t, []string{"BROKEN=windows/arm64"}, "bash", script, folder+"-2"); err == nil || !strings.Contains(output, "no enginecheck for windows/arm64") {
		t.Errorf("a folder without a program was made: %v\n%s", err, output)
	}
	if output, err := home.run(t, []string{"UR_ENGINE_FILES_DIR="}, "bash", script, folder+"-3"); err == nil || !strings.Contains(output, "set UR_ENGINE_FILES_DIR") {
		t.Errorf("a folder without the engine was made: %v\n%s", err, output)
	}
}

// On an Intel Mac one check, on Apple silicon its own and, where Rosetta is there, Intel's without and with AVX. One no, or
// a crash, is the script's own no, and the downloaded files go.
func TestEngineCheckOnAMac(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	for _, c := range []struct {
		name    string
		env     []string
		results map[string]string
		fails   bool
	}{
		{name: "an Intel Mac", results: map[string]string{"amd64": "yes\n"}},
		{name: "Apple silicon", env: []string{"STUB_ARM=1"}, results: map[string]string{"arm64": "yes\n"}},
		{name: "Apple silicon with Rosetta", env: []string{"STUB_ARM=1", "STUB_ROSETTA=1"}, results: map[string]string{"arm64": "yes\n", "amd64-rosetta": "yes\n", "amd64-rosetta-avx": "yes\n"}},
		{name: "one no", env: []string{"STUB_ARM=1", "STUB_ROSETTA=1", "STUB_SAYS_NO=amd64-rosetta"}, results: map[string]string{"arm64": "yes\n", "amd64-rosetta": "no: stub\n", "amd64-rosetta-avx": "yes\n"}, fails: true},
		{name: "a crash", env: []string{"STUB_CRASHES=amd64"}, results: map[string]string{"amd64": "no: the check ended with 137\n"}, fails: true},
	} {
		home := engineCheckHome(newEngineCheckHome(t))
		tools := filepath.Join(string(home), "tools")
		writeTestScript(t, filepath.Join(tools, "sysctl"), "#!/bin/sh\n[ -z \"$STUB_ARM\" ] || echo 1\n[ -n \"$STUB_ARM\" ]\n")
		writeTestScript(t, filepath.Join(tools, "arch"), "#!/bin/sh\n[ -n \"$STUB_ROSETTA\" ]\n")
		// says too whether the engine's library lies in the bundle that it signs
		writeTestScript(t, filepath.Join(tools, "codesign"), "#!/bin/sh\nfor last in \"$@\"; do :; done\n[ ! -s \"$last/Contents/MacOS/liblitert-lm.dylib\" ] || echo 'the library is there' >> \"$STUB_LOG\"\necho \"codesign $*\" >> \"$STUB_LOG\"\n")
		folder := filepath.Join(string(home), "folder")
		if output, err := home.run(t, nil, "bash", filepath.Join(string(home), "all", "engine-check.sh"), folder); err != nil {
			t.Fatalf("%v:\n%s", err, output)
		}
		files := filepath.Join(string(home), "person", "Library", "Application Support", "ur", "_local", "engine-check")
		copyTestContent(t, filepath.Join(files, "models", "part"), "bytes")
		output, err := home.run(t, c.env, "zsh", filepath.Join(folder, "engine-check.zsh"), "-from", "/downloads")
		if (err != nil) != c.fails {
			t.Errorf("%s: %v\n%s", c.name, err, output)
		}
		results := map[string]string{}
		paths, _ := filepath.Glob(filepath.Join(folder, "engine-check-darwin-*.txt"))
		for _, path := range paths {
			data, _ := os.ReadFile(path)
			results[strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "engine-check-darwin-"), ".txt")] = string(data)
		}
		if len(results) != len(c.results) {
			t.Errorf("%s: the results are %q, want %q\n%s", c.name, results, c.results, output)
		}
		for name, want := range c.results {
			if results[name] != want {
				t.Errorf("%s: %s says %q, want %q", c.name, name, results[name], want)
			}
		}
		if _, err := os.Stat(files); err == nil {
			t.Errorf("%s: the downloaded files stay", c.name)
		}
		log, _ := os.ReadFile(filepath.Join(string(home), "log"))
		lines := strings.Split(string(log), "\n")
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, "codesign ") && strings.Contains(line, "ur-engine.entitlements --sign - ") && strings.HasSuffix(line, "ur-engine.app")
		}) || !strings.Contains(string(log), "-keep -from /downloads") {
			t.Errorf("%s: the engine was not signed with its entitlements, or -from was lost:\n%s", c.name, log)
		}
		if !strings.Contains(string(log), "the library is there\ncodesign --force") {
			t.Errorf("%s: the engine's library is not beside ur-engine in its bundle:\n%s", c.name, log)
		}
		if avx := strings.Contains(string(log), "-env ROSETTA_ADVERTISE_AVX=1"); avx != slices.Contains(c.env, "STUB_ROSETTA=1") {
			t.Errorf("%s: asked for AVX: %v", c.name, avx)
		}
	}
}
