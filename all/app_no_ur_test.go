package allbuild

// No desktop app ships ur: each runs the sidecar in its own process, and ur comes from its own release (sidecar's DESIGN.md
// 18.4). What refuses a package that holds one: run.sh's require_no_ur for both Mac apps, linux/verify.sh's no_ur for the
// Linux packages, and build-flatpak-container.sh for the Flatpak. The Windows MSI's check is the windows repository's. Beside it
// what an app does have beside itself, which app-helpers.sh makes.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestRequireNoUrRefusesAnAppThatHoldsUr(t *testing.T) {
	helper := componentFunctions(t, "require_no_ur")
	if helper == "" {
		t.Fatal("run.sh has no require_no_ur")
	}
	check := func(app string) (string, error) {
		output, err := exec.Command("zsh", "-f", "-c", `builder_message() { print -r -- "$1" }
eval "$1"
require_no_ur "$2"`, "no-ur", helper, app).CombinedOutput()
		return string(output), err
	}
	for path, refused := range map[string]bool{
		"Contents/MacOS/URnetwork":                                    false,
		"Contents/Resources/ur.lproj/Localizable.strings":             false, // Urdu
		"Contents/Resources/locale/ur/LC_MESSAGES/urnetwork.mo":       false,
		"Contents/Resources/curve":                                    false,
		"Contents/Helpers/ur.app/Contents/MacOS/other":                true,
		"Contents/MacOS/ur":                                           true,
		"Contents/Helpers/a b/ur-engine":                              true,
		"Contents/MacOS/ur-go-tool":                                   true,
		"Contents/Helpers/ur-engine.app/Contents/MacOS/other-program": true,
	} {
		app := filepath.Join(t.TempDir(), "URnetwork.app")
		copyTestContent(t, filepath.Join(app, path), "program\n")
		output, err := check(app)
		if (err != nil) != refused || refused && !strings.Contains(output, "URnetwork.app holds ur") {
			t.Errorf("%s: err %v, want refused %t:\n%s", path, err, refused, output)
		}
	}
	if output, err := check(filepath.Join(t.TempDir(), "URnetwork.app")); err == nil {
		t.Errorf("an app that is not there passed:\n%s", output)
	}
}

// The direct-download app is refused before Apple is sent anything.
func TestRunMacosDirectRefusesAnAppThatHoldsUr(t *testing.T) {
	result := runMacosDirect(t, "", "DIRECT_APP_MODE=holds-ur")
	if result.exitCode == 0 || strings.Contains(result.events, "notarize-app") || strings.Contains(result.events, "publish") {
		t.Fatalf("a direct-download app that holds ur went on: %+v", result)
	}
}

func TestLinuxVerifyRefusesAPackageThatHoldsUr(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "linux", "verify.sh"))
	if err != nil {
		t.Fatal(err)
	}
	function := regexp.MustCompile(`(?ms)^no_ur\(\) \{\n.*?^\}\n`).FindString(string(data))
	if function == "" {
		t.Fatal("linux/verify.sh has no no_ur")
	}
	const place = "/w/usr/lib/urnetwork"
	for _, c := range []struct {
		name  string
		paths string
		// where this package has what the app runs beside itself
		folder  string
		refused bool
	}{
		{"a daemon package", "./usr/lib/urnetwork/\n./usr/lib/urnetwork/urnetworkd\n./usr/lib/urnetwork/ur-unlock\n", "", false},
		{"Urdu's catalog", "usr/share/locale/ur/LC_MESSAGES/urnetwork.mo\n", "", false},
		{"Urdu's folder, as tar lists it", "usr/share/locale/ur/\nusr/share/locale/ur/LC_MESSAGES/urnetwork.mo\n", "", false},
		{"ur", "./usr/lib/urnetwork/urnetworkd\n./usr/lib/urnetwork/ur\n", "", true},
		{"ur-engine in a daemon package", "/usr/lib/urnetwork/ur-engine\n", "", true},
		{"go-apps in a daemon package", "./usr/lib/urnetwork/go-apps/go-tool.wasm\n", "", true},
		{"both in the AppDir", place + "/ur-engine\n" + place + "/go-apps/lib/fmt.a\n/w/AppRun\n", place, false},
		{"ur-engine elsewhere in the AppDir", "/w/usr/bin/ur-engine\n", place, true},
		{"go-apps elsewhere in the AppDir", "/w/usr/share/go-apps/manifest.json\n", place, true},
		{"ur beside them", place + "/ur-engine\n" + place + "/ur\n", place, true},
		{"the native compiler beside them", place + "/ur-engine\n" + place + "/ur-go-tool\n", place, true},
		{"an empty listing", "", "", true},
	} {
		command := exec.Command("bash", "-c", function+`no_ur "$1"`, "no-ur", c.folder)
		command.Stdin = strings.NewReader(c.paths)
		if output, err := command.CombinedOutput(); (err != nil) != c.refused {
			t.Errorf("%s: err %v, want refused %t:\n%s", c.name, err, c.refused, output)
		}
	}
	// rpm lists a folder as it lists a file, so Urdu's is left out by its mode
	if !strings.Contains(string(data), `rpm_holds_no_ur()     { rpm -qp --qf '[%{FILEMODES:perms} %{FILENAMES}\n]' "${RPM}" 2>/dev/null | sed -n '/^d/!s/^[^ ]* //p' `) {
		t.Error("linux/verify.sh takes an rpm's folders for files")
	}
	for _, check := range []string{"deb_holds_no_ur", "rpm_holds_no_ur", "arch_holds_no_ur", "tarball_holds_no_ur", "appdir_holds_no_ur"} {
		if strings.Count(string(data), check) != 2 {
			t.Errorf("linux/verify.sh does not run %s once", check)
		}
	}
}

// The App Store's build is looked at in its archive, before it is exported, validated or uploaded.
func TestRunMacosStoreRefusesAnAppThatHoldsUr(t *testing.T) {
	start := "if release_build ios "
	ios := componentRegion(t, start, "if release_build macos-store ")
	source := strings.TrimPrefix(componentRegion(t, start, "# ============================================================================="), ios)
	result := runComponent(t, source, "", "ARTIFACT_EXTENSION=pkg", "ARTIFACT_MODE=complete", "ARCHIVED_UR=1")
	if result.exitCode == 0 || !strings.Contains(result.events, "archive\n") || strings.Contains(result.events, "export") || strings.Contains(result.events, "store-upload") {
		t.Fatalf("an app that holds ur went on: %+v", result)
	}
}

// What the container script says of the folder a Flatpak was made of, with the helpers it was given.
func TestFlatpakRefusesWhatItMustNotHold(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "linux", "build-flatpak-container.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, checks, found := strings.Cut(string(data), "\nrefuse() {\n")
	if !found {
		t.Fatal("build-flatpak-container.sh has no refuse")
	}
	whole := []string{"bin/urnetwork-gui", "share/locale/ur/LC_MESSAGES/urnetwork.mo", "lib/urnetwork/ur-engine", "lib/urnetwork/liblitert-lm.so", "lib/urnetwork/go-apps/go-tool.wasm", "lib/urnetwork/go-apps/lib/fmt.a"}
	for _, c := range []struct {
		name  string
		files []string
		says  string
	}{
		{"whole", whole, ""},
		{"with ur", append([]string{"bin/ur"}, whole...), "holds what it must not"},
		{"with the native compiler", append([]string{"lib/urnetwork/ur-go-tool"}, whole...), "holds what it must not"},
		{"with a second ur-engine", append([]string{"bin/ur-engine"}, whole...), "holds what it must not"},
		{"without ur-engine", slices.Concat(whole[:2], whole[3:]), "has no ur-engine"},
		{"without the engine's library", slices.Concat(whole[:3], whole[4:]), "liblitert-lm.so is not the one it was given"},
		{"without the library", whole[:5], "go-apps is not the one it was given"},
	} {
		directory := t.TempDir()
		for _, name := range c.files {
			writeTestScript(t, filepath.Join(directory, "build-flatpak", "files", name), "x\n")
		}
		for _, name := range whole[2:] {
			writeTestScript(t, filepath.Join(directory, "helpers", strings.TrimPrefix(name, "lib/urnetwork/")), "x\n")
		}
		command := exec.Command("bash", "-c", "set -euo pipefail\nrefuse() {\n"+checks)
		command.Dir = directory
		command.Env = append(os.Environ(), "VERSION=0.0.0-1", "ARCH=amd64", "UR_HELPER_DIR="+filepath.Join(directory, "helpers"))
		output, err := command.CombinedOutput()
		if (err != nil) != (c.says != "") || !strings.Contains(string(output), c.says) {
			t.Errorf("%s: err %v, want %q:\n%s", c.name, err, c.says, output)
		}
	}
}

// app-helpers.sh lays out each target's ur-engine and go-apps, without the native compilers, and stops when sidecar/cli made less.
func TestAppHelpersLaysOutEachTarget(t *testing.T) {
	run := func(broken string, targets ...string) (string, string, error) {
		home := t.TempDir()
		writeTestScript(t, filepath.Join(home, "tools", "make"), `#!/bin/sh
for argument in "$@"; do
	case "$argument" in
	OUT=*) out="${argument#OUT=}" ;;
	ENGINE_TARGETS=*) engines="${argument#ENGINE_TARGETS=}" ;;
	ENGINE_FILES=*) files="${argument#ENGINE_FILES=}" ;;
	esac
done
case "$3" in
engine)
	for target in $engines; do
		case "$target" in windows/*) name=ur-engine.exe ;; *) name=ur-engine ;; esac
		mkdir -p "$out/$target"; [ "$BROKEN" = ur-engine ] || echo "$target" > "$out/$target/$name"
		[ "$BROKEN" = library ] || cp "$files/$target"/* "$out/$target/"
	done ;;
go-apps)
	mkdir -p "$out/go-apps/lib/net" "$out/go-apps/native/linux-amd64"
	for name in manifest.json go-tool.wasm LICENSE go-build.wasm native/linux-amd64/go-tool lib/fmt.a lib/net/http.a; do
		[ "$BROKEN" = "$name" ] || { echo "$name" > "$out/go-apps/$name"; chmod 755 "$out/go-apps/$name"; }
	done
	[ "$BROKEN" != lib ] || rm -rf "$out/go-apps/lib" ;;
*) exit 41 ;;
esac
`)
		folder := filepath.Join(home, "helpers")
		command := exec.Command("bash", append([]string{filepath.Join(rolloutRoot(t), "app-helpers.sh"), folder}, targets...)...)
		engineFiles := ""
		if broken != "UR_ENGINE_FILES_DIR" {
			engineFiles = writeTestEngineFiles(t, filepath.Join(home, "engine-files"))
		}
		command.Env = environmentWith("BUILD_HOME="+home, "BROKEN="+broken, "UR_ENGINE_FILES_DIR="+engineFiles, "PATH="+filepath.Join(home, "tools")+string(os.PathListSeparator)+os.Getenv("PATH"))
		output, err := command.CombinedOutput()
		return folder, string(output), err
	}

	folder, output, err := run("", "windows/amd64", "windows/arm64", "linux/amd64", "linux/arm64")
	if err != nil {
		t.Fatalf("%v:\n%s", err, output)
	}
	got := []string{}
	if err := filepath.WalkDir(folder, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(path, folder+"/")
		if started := info.Mode()&0o111 != 0; started != strings.Contains(name, "/ur-engine") {
			t.Errorf("%s has the mode %s", name, info.Mode())
		}
		got = append(got, name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{}
	for _, target := range []string{"linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"} {
		for _, name := range []string{"LICENSE", "go-tool.wasm", "lib/fmt.a", "lib/net/http.a", "manifest.json"} {
			want = append(want, target+"/go-apps/"+name)
		}
		names := []string{"liblitert-lm.so", "ur-engine"}
		if strings.HasPrefix(target, "windows/") {
			names = []string{"litert-lm.dll", "ur-engine.exe"}
		}
		for _, name := range names {
			want = append(want, target+"/"+name)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the helpers are %q, want %q", got, want)
	}

	for _, broken := range []string{"ur-engine", "library", "UR_ENGINE_FILES_DIR", "manifest.json", "go-tool.wasm", "LICENSE", "lib"} {
		if _, output, err := run(broken, "linux/amd64"); err == nil {
			t.Errorf("it went on without %s:\n%s", broken, output)
		}
	}
	for _, targets := range [][]string{{}, {"darwin/arm64"}, {"linux/386"}} {
		if _, output, err := run("", targets...); err == nil {
			t.Errorf("it took the targets %q:\n%s", targets, output)
		}
	}
}
