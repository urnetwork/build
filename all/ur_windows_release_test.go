// SPDX-License-Identifier: MPL-2.0

// ur's Windows zips (REPO-M1-03): build-ur-windows.sh with build/all/windows's VM helpers stubbed over
// a directory that plays the guest, where "signing" appends a signature to each ur.exe. The real
// signature needs the VM's certificate (EXT-2), and sign-ur.ps1 runs only there.

package allbuild

import (
	"archive/zip"
	"bytes"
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

// The VM's helpers over $UR_STUB_GUEST: the thumbprint check fails without UR_STUB_THUMBPRINT, and
// sign-ur.ps1 appends a signature unless UR_STUB_SIGN says not to.
const urStubWindowsLib = `
win_init() { :; }
win_boot_vm() { printf 'boot\n' >> "$UR_STUB_EVENTS"; }
win_wait_ssh() { return 0; }
win_shutdown_vm() { printf 'shutdown\n' >> "$UR_STUB_EVENTS"; }
ur_stub_guest_path() { printf '%s/%s' "$UR_STUB_GUEST" "${1#C:/}"; }
win_scp_to() { mkdir -p "$(dirname "$(ur_stub_guest_path "$2")")"; cp "$1" "$(ur_stub_guest_path "$2")"; }
win_scp_from() { cp "$(ur_stub_guest_path "$1")" "$2"; }
win_ssh() {
    case "$*" in
        *URN_SIGN_THUMBPRINT*)
            [ -n "${UR_STUB_THUMBPRINT:-}" ] || return 3
            mkdir -p "$UR_STUB_GUEST/Windows/Temp/ur-sign/amd64" "$UR_STUB_GUEST/Windows/Temp/ur-sign/arm64"
            printf 'thumbprint\n' >> "$UR_STUB_EVENTS"
            ;;
        *sign-ur.ps1*)
            printf 'sign\n' >> "$UR_STUB_EVENTS"
            [ "${UR_STUB_SIGN:-}" = fail ] && return 1
            for exe in amd64/ur.exe amd64/ur-engine.exe amd64/ur-tun-helper.exe arm64/ur.exe arm64/ur-engine.exe arm64/ur-tun-helper.exe; do
                [ -f "$UR_STUB_GUEST/Windows/Temp/ur-sign/$exe" ] || return 1
                [ "${UR_STUB_SIGN:-}" = none ] || printf 'SIGNATURE' >> "$UR_STUB_GUEST/Windows/Temp/ur-sign/$exe"
            done
            for arch in amd64 arm64; do
                grep -q SIGNED "$UR_STUB_GUEST/Windows/Temp/ur-sign/$arch/litert-lm.dll" || return 1
            done
            ;;
        *) printf 'unexpected win_ssh %s\n' "$*" >&2; return 41 ;;
    esac
}
`

type urWindowsHarness struct {
	t         *testing.T
	directory string
	events    string
	out       string
}

// A copy of build-ur-windows.sh beside the stubbed VM helpers, with ur/lib.sh and the zip's documents.
func newUrWindowsHarness(t *testing.T) *urWindowsHarness {
	t.Helper()
	directory := t.TempDir()
	self := &urWindowsHarness{t: t, directory: directory, events: filepath.Join(directory, "events"), out: filepath.Join(directory, "out")}
	root := rolloutRoot(t)
	all := filepath.Join(directory, "home", "all")
	copyTestFile(t, filepath.Join(root, "build-ur-windows.sh"), filepath.Join(all, "build-ur-windows.sh"), 0o700)
	// the makers' zip is the test's own, and so is its pin; curl is a copy of it
	wintun := self.writeWintun()
	library, err := os.ReadFile(filepath.Join(root, "ur", "lib.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(library), urTestWintunPin) {
		t.Fatal("ur/lib.sh doesn't hold Wintun to fetch-deps.ps1's pin")
	}
	copyTestContent(t, filepath.Join(all, "ur", "lib.sh"), strings.ReplaceAll(string(library), urTestWintunPin, fmt.Sprintf("%x", sha256.Sum256(wintun))))
	copyTestFile(t, filepath.Join(root, "ur", "windows", "sign-ur.ps1"), filepath.Join(all, "ur", "windows", "sign-ur.ps1"), 0o600)
	copyTestFile(t, filepath.Join(root, "ur", "windows", "README.txt"), filepath.Join(all, "ur", "windows", "README.txt"), 0o600)
	copyTestContent(t, filepath.Join(all, "windows", "lib.sh"), urStubWindowsLib)
	copyTestContent(t, filepath.Join(directory, "home", "sidecar", "LICENSE"), "license\n")
	copyTestContent(t, filepath.Join(directory, "home", "sidecar", "NOTICE"), "notice\n")
	for _, arch := range []string{"amd64", "arm64"} {
		copyTestContent(t, filepath.Join(directory, "bin", "windows", arch, "ur.exe"), "MZ ur "+arch+"\n")
		copyTestContent(t, filepath.Join(directory, "bin", "windows", arch, "ur-engine.exe"), "MZ ur-engine "+arch+"\n")
		copyTestContent(t, filepath.Join(directory, "bin", "windows", arch, "ur-tun-helper.exe"), "MZ ur-tun-helper "+arch+"\n")
		copyTestContent(t, filepath.Join(directory, "bin", "windows", arch, "litert-lm.dll"), "MZ library "+arch+" SIGNED\n")
	}
	if err := os.MkdirAll(self.out, 0o700); err != nil {
		t.Fatal(err)
	}
	return self
}

// windows/app/tools/fetch-deps.ps1's $WintunSha256.
const urTestWintunPin = "07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51"

// Writes a zip laid out as Wintun's, and a curl that fetches it.
func (self *urWindowsHarness) writeWintun() []byte {
	self.t.Helper()
	content := &bytes.Buffer{}
	writer := zip.NewWriter(content)
	for name, text := range map[string]string{"wintun/bin/amd64/wintun.dll": "MZ wintun amd64", "wintun/bin/arm64/wintun.dll": "MZ wintun arm64",
		"wintun/LICENSE.txt": "Prebuilt Binaries License\n"} {
		file, err := writer.Create(name)
		if err == nil {
			_, err = io.WriteString(file, text)
		}
		if err != nil {
			self.t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		self.t.Fatal(err)
	}
	copyTestContent(self.t, filepath.Join(self.directory, "wintun.zip"), content.String())
	path := filepath.Join(self.directory, "path", "curl")
	copyTestContent(self.t, path, "#!/bin/sh\nwhile [ \"$1\" != -o ]; do shift; done\nprintf 'curl\\n' >> \"$UR_STUB_EVENTS\"\ncp \""+filepath.Join(self.directory, "wintun.zip")+"\" \"$2\"\n")
	if err := os.Chmod(path, 0o700); err != nil {
		self.t.Fatal(err)
	}
	return content.Bytes()
}

func (self *urWindowsHarness) run(overrides ...string) componentResult {
	self.t.Helper()
	command := exec.Command("bash", filepath.Join(self.directory, "home", "all", "build-ur-windows.sh"))
	command.Env = environmentWith(append([]string{
		"PATH=" + filepath.Join(self.directory, "path") + ":" + os.Getenv("PATH"),
		"UR_STUB_EVENTS=" + self.events,
		"UR_STUB_GUEST=" + filepath.Join(self.directory, "guest"),
		"UR_STUB_THUMBPRINT=0123456789ABCDEF0123456789ABCDEF01234567",
		"UR_STUB_SIGN=",
		"UR_BIN_DIR=" + filepath.Join(self.directory, "bin"),
		"OUT_DIR=" + self.out,
		"BUILD_HOME=" + filepath.Join(self.directory, "home"),
		"EXTERNAL_WARP_VERSION=" + urTestVersion,
		"GO_MOD_VERSION=2026",
		"SOURCE_DATE_EPOCH=1762646400",
		"URARCHIVE=" + buildTestUrarchive(self.t),
	}, overrides...)...)
	output, err := command.CombinedOutput()
	result := componentResult{output: string(output)}
	if err != nil {
		exitError, ok := err.(*exec.ExitError)
		if !ok {
			self.t.Fatal(err)
		}
		result.exitCode = exitError.ExitCode()
	}
	events, err := os.ReadFile(self.events)
	if err != nil && !os.IsNotExist(err) {
		self.t.Fatal(err)
	}
	result.events = string(events)
	return result
}

func (self *urWindowsHarness) zipContents(arch string) map[string]string {
	self.t.Helper()
	reader, err := zip.OpenReader(filepath.Join(self.out, "ur-"+urTestVersion+"-windows-"+arch+".zip"))
	if err != nil {
		self.t.Fatal(err)
	}
	defer reader.Close()
	contents := map[string]string{}
	for _, file := range reader.File {
		opened, err := file.Open()
		if err != nil {
			self.t.Fatal(err)
		}
		data, err := io.ReadAll(opened)
		opened.Close()
		if err != nil {
			self.t.Fatal(err)
		}
		contents[file.Name] = string(data)
	}
	return contents
}

// Signing is the gate (owner decision 77): with no thumbprint on the VM nothing is zipped.
func TestWindowsStepFailsWithoutAThumbprint(t *testing.T) {
	harness := newUrWindowsHarness(t)
	result := harness.run("UR_STUB_THUMBPRINT=")
	if result.exitCode == 0 || strings.Contains(result.events, "sign\n") || !strings.Contains(result.output, "no URN_SIGN_THUMBPRINT") {
		t.Fatalf("the Windows step went on without a thumbprint: %+v", result)
	}
	if entries, _ := os.ReadDir(harness.out); len(entries) != 0 {
		t.Errorf("a refused step wrote %d files", len(entries))
	}
	if !strings.Contains(result.events, "shutdown\n") {
		t.Errorf("the VM was left running")
	}
	script, err := os.ReadFile(filepath.Join(rolloutRoot(t), "ur", "windows", "sign-ur.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), "if (-not $Thumbprint) {\n  throw ") || !strings.Contains(string(script), "signtool verify /pa /all $exe") {
		t.Errorf("sign-ur.ps1 does not refuse an empty thumbprint and verify what it signs")
	}
}

// Every exe is the signed bytes: git's two helpers are copied from ur.exe after signing.
func TestZipHoldsTheHelpersByteEqual(t *testing.T) {
	harness := newUrWindowsHarness(t)
	if result := harness.run(); result.exitCode != 0 {
		t.Fatalf("build-ur-windows.sh failed: %+v", result)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		contents := harness.zipContents(arch)
		if contents["ur.exe"] != "MZ ur "+arch+"\nSIGNATURE" {
			t.Errorf("%s's ur.exe is %q, not the signed one", arch, contents["ur.exe"])
		}
		for _, helper := range []string{"git-remote-ur.exe", "git-credential-ur.exe"} {
			if contents[helper] != contents["ur.exe"] {
				t.Errorf("%s's %s differs from ur.exe", arch, helper)
			}
		}
	}
	// the helpers are the signed ones, each zip's its own architecture's, and the engine's library the very file that came
	for _, arch := range []string{"amd64", "arm64"} {
		for _, name := range []string{"ur-engine", "ur-tun-helper"} {
			if content := harness.zipContents(arch)[name+".exe"]; content != "MZ "+name+" "+arch+"\nSIGNATURE" {
				t.Errorf("%s's %s.exe is %q, not the signed one", arch, name, content)
			}
		}
		if library := harness.zipContents(arch)["litert-lm.dll"]; library != "MZ library "+arch+" SIGNED\n" {
			t.Errorf("%s's litert-lm.dll is %q, not the file that ur pins", arch, library)
		}
	}
}

// The zip has Wintun as its makers signed it, each architecture's own, with its license text (sidecar's owner decision 1722).
func TestZipHoldsWintunUnchanged(t *testing.T) {
	harness := newUrWindowsHarness(t)
	if result := harness.run(); result.exitCode != 0 {
		t.Fatalf("build-ur-windows.sh failed: %+v", result)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		names := slices.Sorted(func(yield func(string) bool) {
			for name := range harness.zipContents(arch) {
				if !yield(name) {
					return
				}
			}
		})
		want := []string{"LICENSE", "NOTICE", "README.txt", "git-credential-ur.exe", "git-remote-ur.exe", "litert-lm.dll", "ur-engine.exe", "ur-tun-helper.exe", "ur.exe", "wintun-license.txt", "wintun.dll"}
		if !slices.Equal(names, want) {
			t.Errorf("%s's zip holds %v, want %v", arch, names, want)
		}
		if contents := harness.zipContents(arch); contents["wintun.dll"] != "MZ wintun "+arch || contents["wintun-license.txt"] != "Prebuilt Binaries License\n" {
			t.Errorf("%s's zip has %q and %q", arch, contents["wintun.dll"], contents["wintun-license.txt"])
		}
	}
	readme, err := os.ReadFile(filepath.Join(rolloutRoot(t), "ur", "windows", "README.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), `%LOCALAPPDATA%\Programs\URnetwork\`) || !strings.Contains(string(readme), "PATH") {
		t.Errorf("README.txt does not name the folder and the PATH step")
	}
	for _, want := range []string{"git-remote-ur.exe", "git-credential-ur.exe", "ur-engine.exe", "litert-lm.dll", "ur-tun-helper.exe", "wintun.dll", "wintun-license.txt", "Go compiler", "https://github.com/urnetwork/sidecar/releases"} {
		if !strings.Contains(string(readme), want) {
			t.Errorf("README.txt does not name %s", want)
		}
	}
}

// Another zip than the pinned one stops the step before the VM boots.
func TestWindowsStepRefusesAnotherWintun(t *testing.T) {
	harness := newUrWindowsHarness(t)
	if err := os.WriteFile(filepath.Join(harness.directory, "wintun.zip"), []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	if result := harness.run(); result.exitCode == 0 || strings.Contains(result.events, "boot") || !strings.Contains(result.output, "not the pinned Wintun") {
		t.Fatalf("the step went on with another Wintun: %+v", result)
	}
}

// A library that came unsigned stops the step: a signature now would change the bytes that ur pins.
func TestWindowsStepRefusesAnUnsignedLibrary(t *testing.T) {
	harness := newUrWindowsHarness(t)
	copyTestContent(t, filepath.Join(harness.directory, "bin", "windows", "arm64", "litert-lm.dll"), "MZ library arm64\n")
	if result := harness.run(); result.exitCode == 0 || !strings.Contains(result.output, "the engine's .dll came unsigned") {
		t.Errorf("an unsigned library was zipped: %+v", result)
	}
	if entries, _ := os.ReadDir(harness.out); len(entries) != 0 {
		t.Errorf("a refused step wrote %d files", len(entries))
	}
	script, err := os.ReadFile(filepath.Join(rolloutRoot(t), "ur", "windows", "sign-ur.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), "signtool verify /pa /all $library.FullName") || strings.Contains(string(script), "/td SHA256 $library") {
		t.Error("sign-ur.ps1 does not verify the engine's libraries, or signs them")
	}
}

func TestWindowsStepRefusesAnUnsignedExe(t *testing.T) {
	for _, mode := range []string{"none", "fail"} {
		harness := newUrWindowsHarness(t)
		result := harness.run("UR_STUB_SIGN=" + mode)
		if result.exitCode == 0 {
			t.Fatalf("an exe the VM did not sign (%s) was zipped: %+v", mode, result)
		}
		if entries, _ := os.ReadDir(harness.out); len(entries) != 0 {
			t.Errorf("%s: a refused step wrote %d files", mode, len(entries))
		}
	}
}

// Both zips hold the local engine's helper (DESIGN-COMPUTE §6.5): one missing binary stops the step before the VM boots,
// and the README names the helper.
func TestWindowsStepShipsTheEngineOnBothArchitectures(t *testing.T) {
	for _, name := range []string{"windows/amd64/ur-engine.exe", "windows/arm64/ur-engine.exe", "windows/arm64/ur.exe", "windows/arm64/ur-tun-helper.exe", "windows/arm64/litert-lm.dll"} {
		missing := newUrWindowsHarness(t)
		if err := os.Remove(filepath.Join(missing.directory, "bin", name)); err != nil {
			t.Fatal(err)
		}
		if result := missing.run(); result.exitCode == 0 || strings.Contains(result.events, "boot") {
			t.Errorf("a zip went on without %s: %+v", name, result)
		}
	}
	readme, err := os.ReadFile(filepath.Join(rolloutRoot(t), "ur", "windows", "README.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "ur-engine.exe") {
		t.Error("README.txt does not name ur-engine.exe")
	}
	script, err := os.ReadFile(filepath.Join(rolloutRoot(t), "ur", "windows", "sign-ur.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	for _, exe := range []string{`"amd64\ur.exe"`, `"amd64\ur-engine.exe"`, `"amd64\ur-tun-helper.exe"`, `"arm64\ur.exe"`, `"arm64\ur-engine.exe"`, `"arm64\ur-tun-helper.exe"`} {
		if !strings.Contains(string(script), exe) {
			t.Errorf("sign-ur.ps1 does not sign %s", exe)
		}
	}
}
