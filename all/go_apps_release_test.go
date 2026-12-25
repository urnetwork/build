// The toolchain of Go apps in a release (sidecar DESIGN-COMPUTE.md 58.3): made once, the same files for a resumed release, in
// the Play and the Solana APK and not in the github one, which F-Droid builds again byte for byte (decision 1265).
// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// run.sh's go_apps functions with BUILD_HOME=directory, then the given commands.
func runGoApps(t *testing.T, directory string, commands string) (string, error) {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	functions := ""
	for _, name := range []string{"go_apps_build", "go_apps_check", "go_apps_pack", "go_apps_unpack", "go_apps_in_apk", "go_apps_in_ios_app"} {
		_, body, found := strings.Cut(string(source), "\n"+name+" () {\n")
		body, _, ended := strings.Cut(body, "\n}\n")
		if !found || !ended {
			t.Fatalf("run.sh has no %s", name)
		}
		functions += name + " () {\n" + body + "\n}\n"
	}
	command := exec.Command("zsh", "-f", "-c", functions+commands)
	command.Env = environmentWith("BUILD_HOME="+directory, "UR_GO_APPS_DIR="+filepath.Join(directory, "out", "go-apps"),
		"PATH="+filepath.Join(directory, "tools")+string(os.PathListSeparator)+os.Getenv("PATH"))
	output, err := command.CombinedOutput()
	return string(output), err
}

func TestGoAppsAreBuiltOnceAndCheckedAgain(t *testing.T) {
	directory := t.TempDir()
	writeTestScript(t, filepath.Join(directory, "tools", "make"), `#!/bin/sh
for argument in "$@"; do case "$argument" in OUT=*) out="${argument#OUT=}" ;; esac; done
[ ! -e "$out/go-apps" ] || exit 41
mkdir -p "$out/go-apps/lib"
echo list > "$out/go-apps/manifest.json"; echo a > "$out/go-apps/lib/a b.a"; echo tool > "$out/go-apps/go-tool.wasm"
`)
	if output, err := runGoApps(t, directory, "go_apps_check"); err == nil {
		t.Fatalf("a release without the toolchain went on:\n%s", output)
	}
	// twice: a new full release makes it again, over the last one's
	if output, err := runGoApps(t, directory, "go_apps_build && go_apps_build && go_apps_check"); err != nil {
		t.Fatalf("%v:\n%s", err, output)
	}
	made := filepath.Join(directory, "out", "go-apps")
	for _, change := range []func() error{
		func() error {
			return os.WriteFile(filepath.Join(made, "go-apps", "go-tool.wasm"), []byte("other\n"), 0o600)
		},
		func() error { return os.Remove(filepath.Join(made, "go-apps", "lib", "a b.a")) },
	} {
		if output, err := runGoApps(t, directory, "go_apps_build"); err != nil {
			t.Fatalf("%v:\n%s", err, output)
		}
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if output, err := runGoApps(t, directory, "go_apps_check"); err == nil {
			t.Errorf("a resumed release took a changed toolchain:\n%s", output)
		}
	}
}

// What F-Droid's build sees of the folder is what git has: its .gitignore. Nothing else of the checkout goes.
func TestGoAppsLeaveTheFdroidBuild(t *testing.T) {
	directory := t.TempDir()
	android := filepath.Join(directory, "android")
	folder := filepath.Join(android, "app", "app", "goapp", "goapp")
	copyTestContent(t, filepath.Join(folder, ".gitignore"), "*\n!.gitignore\n")
	copyTestContent(t, filepath.Join(android, ".gitignore"), "local.properties\n")
	copyTestContent(t, filepath.Join(android, "app", "build.gradle"), "tracked\n")
	for _, arguments := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-q", "-m", "app"}} {
		if output, err := exec.Command("git", append([]string{"-C", android}, arguments...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", arguments, err, output)
		}
	}
	copyTestContent(t, filepath.Join(folder, "go-tool.wasm.z"), "compiler\n")
	copyTestContent(t, filepath.Join(folder, "lib", "fmt.a.z"), "library\n")
	kept := filepath.Join(android, "app", "local.properties")
	copyTestContent(t, kept, "warp.version=1\n")
	if output, err := runGoApps(t, directory, "go_apps_unpack"); err != nil {
		t.Fatalf("%v:\n%s", err, output)
	}
	if entries, err := os.ReadDir(folder); err != nil || len(entries) != 1 || entries[0].Name() != ".gitignore" {
		t.Errorf("the folder holds %v, %v", entries, err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("the checkout's own local file went too: %v", err)
	}
}

func TestGoAppsInAnApk(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	apk := func(name string, files ...string) string {
		path := filepath.Join(directory, name)
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		archive := zip.NewWriter(file)
		for _, entry := range files {
			writer, err := archive.Create(entry)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	with := apk("with.apk", "classes.dex", "assets/goapp/manifest.json.z", "assets/goapp/go-tool.wasm.z")
	without := apk("without.apk", "classes.dex", "assets/goapp/page.html")
	for _, c := range []struct {
		command string
		good    bool
	}{
		{"go_apps_in_apk " + with, true},
		{"go_apps_in_apk " + with + " none", false},
		{"go_apps_in_apk " + without, false},
		{"go_apps_in_apk " + without + " none", true},
		{"go_apps_in_apk " + filepath.Join(directory, "missing.apk") + " none", false},
	} {
		if output, err := runGoApps(t, directory, c.command); (err == nil) != c.good {
			t.Errorf("%s: %v\n%s", c.command, err, output)
		}
	}
}

// The iPhone's app has the toolchain unless the release leaves it out, and then nothing of it.
func TestGoAppsInTheIosApp(t *testing.T) {
	directory := t.TempDir()
	with, without, empty := filepath.Join(directory, "with.app"), filepath.Join(directory, "without.app"), filepath.Join(directory, "empty.app")
	copyTestContent(t, filepath.Join(with, "goapp", "manifest.json.z"), "manifest\n")
	copyTestContent(t, filepath.Join(without, "Info.plist"), "app\n")
	copyTestContent(t, filepath.Join(empty, "goapp", "page.html"), "page\n")
	for _, c := range []struct {
		command string
		good    bool
	}{
		{"UR_PHONE_GO_APPS=YES; go_apps_in_ios_app " + with, true},
		{"UR_PHONE_GO_APPS=YES; go_apps_in_ios_app " + without, false},
		{"UR_PHONE_GO_APPS=YES; go_apps_in_ios_app " + empty, false},
		{"UR_PHONE_GO_APPS=NO; go_apps_in_ios_app " + with, false},
		{"UR_PHONE_GO_APPS=NO; go_apps_in_ios_app " + empty, false},
		{"UR_PHONE_GO_APPS=NO; go_apps_in_ios_app " + without, true},
		{"UR_PHONE_GO_APPS=NO; go_apps_in_ios_app " + filepath.Join(directory, "missing.app"), false},
	} {
		if output, err := runGoApps(t, directory, c.command); (err == nil) != c.good {
			t.Errorf("%s: %v\n%s", c.command, err, output)
		}
	}
}

// Xcode reads anything but NO as YES, so the release takes these two words only.
func TestGoAppsPreflightRefusesAnotherPhoneSetting(t *testing.T) {
	for _, value := range []string{"no", "0", "false", "YES NO"} {
		command := exec.Command("zsh", "-f", "-c", `builder_message() { print -r -- "$1" }
eval "$1"
go_apps_preflight`, "preflight", componentFunctions(t, "go_apps_preflight"))
		command.Env = environmentWith("BUILD_HOME="+t.TempDir(), "WARP_HOME="+t.TempDir(), "UR_PHONE_GO_APPS="+value)
		if output, err := command.CombinedOutput(); err == nil || !strings.Contains(string(output), "it can be YES or NO") {
			t.Errorf("UR_PHONE_GO_APPS=%s: %v\n%s", value, err, output)
		}
	}
}

// A release whose sidecar, sdk or site lacks its part stops at its start and names it.
func TestGoAppsPreflightNamesTheMissingPart(t *testing.T) {
	parts := map[string]string{
		"sidecar/cli/Makefile": "GO_APPS ?=\nbuild:\n\ttrue\ngo-apps:\n\ttrue\n",
		"sdk/goapp/pack.mjs":   "pack\n",
		"warp/mmm/ur.io/react/scripts/stage-go-toolchain.mjs":                   "stage\n",
		"warp/mmm/ur.io/react/src/app/sidecar/connection/goAppToolchain.gen.js": "export\n",
	}
	functions := componentFunctions(t, "go_apps_preflight")
	for _, missing := range []string{"", "sidecar/cli/Makefile", "sdk/goapp/pack.mjs", "warp/mmm/ur.io/react/scripts/stage-go-toolchain.mjs", "warp/mmm/ur.io/react/src/app/sidecar/connection/goAppToolchain.gen.js"} {
		home := t.TempDir()
		for name, content := range parts {
			if name != missing {
				copyTestContent(t, filepath.Join(home, name), content)
			}
		}
		if missing == "sidecar/cli/Makefile" {
			// a sidecar from before Go apps has the file and no such target
			copyTestContent(t, filepath.Join(home, missing), "build:\n\ttrue\n")
		}
		command := exec.Command("zsh", "-f", "-c", `builder_message() { print -r -- "$1" }
eval "$1"
go_apps_preflight`, "preflight", functions)
		command.Env = environmentWith("BUILD_HOME="+home, "WARP_HOME="+filepath.Join(home, "warp"))
		output, err := command.CombinedOutput()
		if missing == "" {
			if err != nil || len(output) != 0 {
				t.Errorf("a complete release was refused: %v\n%s", err, output)
			}
		} else if err == nil || !strings.Contains(string(output), strings.TrimPrefix(missing, "warp/")) {
			t.Errorf("without %s: %v\n%s", missing, err, output)
		}
	}
	// a sidecar whose ur has no compiler inside
	home := t.TempDir()
	for name, content := range parts {
		copyTestContent(t, filepath.Join(home, name), strings.Replace(content, "GO_APPS ?=\n", "", 1))
	}
	command := exec.Command("zsh", "-f", "-c", `builder_message() { print -r -- "$1" }
eval "$1"
go_apps_preflight`, "preflight", functions)
	command.Env = environmentWith("BUILD_HOME="+home, "WARP_HOME="+filepath.Join(home, "warp"))
	if output, err := command.CombinedOutput(); err == nil || !strings.Contains(string(output), "takes no GO_APPS") {
		t.Errorf("a sidecar from before: %v\n%s", err, output)
	}
}

// Every taker stands after the check, the F-Droid build after the folder is emptied, and both texts say what its app can't do.
func TestRunHandsTheGoAppsOn(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	last := -1
	for _, step := range []string{
		"\ngo_apps_preflight\n", "\ngo_apps_build\n", "node scripts/stage-go-toolchain.mjs ", `(cd "$WARP_HOME/mmm/mmm" && URNETWORK_ROOT="$BUILD_HOME" make check)`,
		"goAppToolchain.gen.js \\\n", "\ngo_apps_check\n", `go_apps_pack "$BUILD_HOME/apple/app/goapp"`, "if release_build ios ",
		" -destination generic/platform=iOS UR_PHONE_GO_APPS=$UR_PHONE_GO_APPS &&\n    go_apps_in_ios_app build.xcarchive/Products/Applications/URnetwork.app &&\n",
		`"$BUILD_HOME/all/app-helpers.sh"`, `go_apps_pack "$BUILD_HOME/android/app/app/goapp/goapp"`, "if release_build android ",
		"\ngo_apps_unpack\n", "if release_build fdroid ", `-github-universal-release.apk" none`, "if release_build cli-ur ",
	} {
		if strings.Count(source, step) != 1 {
			t.Fatalf("run.sh has %q %d times", step, strings.Count(source, step))
		}
		if at := strings.Index(source, step); at < last {
			t.Errorf("run.sh runs %q too early", step)
		} else {
			last = at
		}
	}
	description, err := os.ReadFile(filepath.Join(rolloutRoot(t), "..", "metadata", "en-US", "full_description.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"run.sh": source, "F-Droid's description": string(description)} {
		if !strings.Contains(text, " can't build Go apps, the small programs that you or your agents write in URnetwork. The version from Google Play can. The two can't replace each other: ") {
			t.Errorf("%s doesn't say what the github APK can't do", name)
		}
	}
}
