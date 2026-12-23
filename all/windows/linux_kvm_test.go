// The Linux KVM host beside the Mac's, exercised without docker or QEMU.
// SPDX-License-Identifier: MPL-2.0

package windowsbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Run a script with lib.sh sourced for `host` ("" leaves WINDOWS_VM_HOST unset, as on the Mac).
func runVMHost(t *testing.T, host, script string, environment ...string) (string, error) {
	t.Helper()
	command := exec.Command("bash", "-c", "set -euo pipefail\nsource \"$1\"\nwin_init\n"+script, "vm-host-test",
		filepath.Join(windowsBuildRoot(t), "lib.sh"))
	command.Env = environmentWithout("WINDOWS_VM_HOST", "IMAGE", "SSH_PORT", "SSH_KEY", "UEFI_CODE", "UEFI_VARS_TEMPLATE", "MEM", "CPUS",
		"WIN_VNC_PORT", "WIN_REQUIRED_BUILD", "WIN_QEMU_IMAGE", "WIN_QEMU_CONTAINER")
	if host != "" {
		command.Env = append(command.Env, "WINDOWS_VM_HOST="+host)
	}
	command.Env = append(command.Env, environment...)
	output, err := command.CombinedOutput()
	return string(output), err
}

func TestMacStaysTheDefaultHost(t *testing.T) {
	const script = `
echo "$(basename "$IMAGE") $MEM $WIN_VNC_PORT $WIN_REQUIRED_BUILD $(basename "$UEFI_CODE") [${WIN_GUEST_GOARCH:-}${WIN_PROVISION_EXTRA_INPUT:-}]"
win_guest_file "$WIN_HERE/packer/scripts/provision.ps1" | cmp - "$WIN_HERE/packer/scripts/provision.ps1"
source "$WIN_HERE/build-plan.sh"; win_windows_build_plan; echo "[$WIN_EXTRA_SOURCE_REPOS]"`
	for _, host := range []string{"", "mac"} {
		output, err := runVMHost(t, host, script)
		if want := "windows-arm64.qcow2 8192 5901 26100 edk2-aarch64-code.fd []\n[]\n"; err != nil || output != want {
			t.Errorf("host %q: %v: %q, want %q", host, err, output, want)
		}
	}
	if output, err := runVMHost(t, "windows", ""); err == nil || !strings.Contains(output, "must be mac or linux-kvm") {
		t.Errorf("an unknown host was accepted: %v: %s", err, output)
	}
}

// Every name of the ARM64 guest in the files the guest runs has its x64 form, and a new one that has none stops the render.
func TestLinuxHostRendersTheGuestFilesForX64(t *testing.T) {
	directory := t.TempDir()
	output, err := runVMHost(t, "linux-kvm", `
WIN_RUN_DIR="$RENDER_DIR"
for file in packer/http/Autounattend.pkrtpl.xml packer/scripts/provision.ps1 smoke-test.ps1; do cat "$(win_render_guest_file "$WIN_HERE/$file")"; done`,
		"RENDER_DIR="+directory)
	if err != nil {
		t.Fatalf("render: %v: %s", err, output)
	}
	for _, required := range []string{
		`processorArchitecture="amd64"`, `-match 'w11.amd64'`, `-Architecture x64 -InstallDir`, `Git-2.47.1-64-bit.exe`,
		`go$goVersion.windows-amd64.zip`, `llvm-mingw-$llvmVersion-ucrt-x86_64.zip`, `go version go$ExpectedGoVersion windows/amd64`,
		// the guest still builds both MSIs
		`Microsoft.VisualStudio.Component.VC.Tools.ARM64`, `aarch64-w64-mingw32-clang`,
	} {
		if !strings.Contains(output, required) {
			t.Errorf("the x64 guest files lack %q", required)
		}
	}
	if left := regexp.MustCompile(`processorArchitecture="arm64"|windows-arm64|ucrt-aarch64`).FindString(output); left != "" {
		t.Errorf("the x64 guest files still say %q", left)
	}
	unknown := filepath.Join(t.TempDir(), "provision.ps1")
	if err := os.WriteFile(unknown, []byte(`Get-RemoteFile "https://example.invalid/tool-windows-arm64.msi" $tool`), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err = runVMHost(t, "linux-kvm", `WIN_RUN_DIR="$RENDER_DIR"; win_render_guest_file "$UNKNOWN"`, "RENDER_DIR="+directory, "UNKNOWN="+unknown)
	if err == nil || !strings.Contains(output, "leaves an ARM64 guest name") {
		t.Errorf("an unknown ARM64 name was rendered: %v: %s", err, output)
	}
}

func TestLinuxHostExpectsAnAmd64Guest(t *testing.T) {
	for version, wantOK := range map[string]bool{"go version go1.27.5 windows/amd64": true, "go version go1.27.5 windows/arm64": false} {
		output, err := runVMHost(t, "linux-kvm", `win_ssh() { echo "$FAKE"; }; win_assert_guest_go_version 1.27.5`, "FAKE="+version)
		if (err == nil) != wantOK {
			t.Errorf("guest %q: %v: %s", version, err, output)
		}
	}
}

// The container gets /dev/kvm and the folders of its files, and nothing listens beyond this host's loopback.
func TestLinuxHostConfinesQEMU(t *testing.T) {
	directory := t.TempDir()
	for name, content := range map[string]string{
		"docker": "#!/bin/sh\n[ \"$1\" = container ] && exec test -n \"$VM_IS_UP\"\nprintf '%s\\n' \"$@\" > \"$ARGUMENTS\"\n", "stat": "#!/bin/sh\necho 994\n",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"vars.fd", "code.fd"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("firmware"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	recorded := filepath.Join(directory, "arguments")
	output, err := runVMHost(t, "linux-kvm", `
WIN_RUN_DIR="$DIRECTORY"
win_start_qemu "$IMAGE" -drive if=none,id=installcd,file=/isos/windows.iso
wait "$WIN_QEMU_PID"`, "DIRECTORY="+directory, "ARGUMENTS="+recorded, "PATH="+directory+":"+os.Getenv("PATH"),
		"IMAGE="+directory+"/image.qcow2", "UEFI_CODE="+directory+"/code.fd", "UEFI_VARS_TEMPLATE="+directory+"/vars.fd", "SSH_PORT=2322", "CPUS=5")
	if err != nil {
		t.Fatalf("start: %v: %s", err, output)
	}
	data, err := os.ReadFile(recorded)
	if err != nil {
		t.Fatal(err)
	}
	arguments := strings.Split(strings.TrimSpace(string(data)), "\n")
	after := map[string][]string{}
	for i, argument := range arguments[:len(arguments)-1] {
		after[argument] = append(after[argument], arguments[i+1])
		if strings.HasPrefix(argument, "--privileged") || strings.HasPrefix(argument, "--network") {
			t.Errorf("the container gets %s", argument)
		}
	}
	for flag, want := range map[string]string{
		"--device": "/dev/kvm", "--cap-drop": "ALL", "-smp": "5", "--cpus": "5",
		"-p": "127.0.0.1:2322:2222 127.0.0.1:5901:5901",
	} {
		if got := strings.Join(after[flag], " "); got != want {
			t.Errorf("%s = %q, want %q", flag, got, want)
		}
	}
	output, err = runVMHost(t, "linux-kvm", `WIN_RUN_DIR="$DIRECTORY"; win_start_qemu "$IMAGE"`, "DIRECTORY="+directory, "VM_IS_UP=1",
		"PATH="+directory+":"+os.Getenv("PATH"))
	if err == nil || !strings.Contains(output, "is up already") {
		t.Errorf("a second VM was started beside the first: %v: %s", err, output)
	}
	if !strings.Contains(string(data), "--volume=/isos:/isos\n") {
		t.Errorf("the folder of the ISO is not mounted:\n%s", data)
	}
}
