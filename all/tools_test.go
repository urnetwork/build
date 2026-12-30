// SPDX-License-Identifier: MPL-2.0
package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Execute only the production preflight, with synthetic host commands. The
// release entrypoint itself would pull, build, publish, and send notifications.
func TestSDKBuildToolsPreflight(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh required")
	}
	preflight := componentRegion(t, "# Check the complete host toolchain", "\n\nbuilder_message ()")
	for _, test := range []struct {
		name, nuget, cargo, buildTest, missing, dotnetFailure, want string
		wantProbe                                                   bool
	}{
		{"registries skipped", "", "", "", "", "1", "preflight passed", false},
		{"NuGet ready without dotnet on PATH", "test-token", "", "", "", "", "preflight passed", true},
		{"NuGet SDK incompatible", "test-token", "", "", "", "1", "sdk/csharp\" init", true},
		{"required tool absent", "test-token", "", "", "zig", "", "Missing required build tool(s)", false},
		{"security scanner absent", "", "", "", "govulncheck", "", "  - govulncheck", false},
		{"protobuf compiler absent", "", "", "", "protoc", "", "  - protoc", false},
		{"enabled Cargo absent", "", "test-token", "", "cargo", "", "  - cargo", false},
		{"SDK smoke tool absent", "", "", "1", "cargo", "", "  - cargo", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "build host with spaces")
			bin := filepath.Join(dir, "bin")
			if err := os.MkdirAll(bin, 0755); err != nil {
				t.Fatal(err)
			}
			// Keep an independent inventory: omitting a newly required command from
			// the fixture should fail the successful preflight tests.
			for _, name := range strings.Fields("bash cargo clang++ cmake codesign curl docker ffprobe gem geoipupdate git go gobind gomobile govulncheck gsed hdiutil install_name_tool java jq lsof make mktemp mvn nc node npm npx openssl otool pandoc pip pkill productbuild productsign protoc python python3 qemu-img qemu-system-aarch64 realpath rsync ruby scp sdkmanager security shasum ssh ssh-keygen sudo swift tar timeout unzip xcodebuild xcrun zip zig") {
				if name == test.missing {
					continue
				}
				body := `#!/bin/sh
case "${0##*/}" in
  go)
    if [ "$1" = version ]; then
      printf 'go version go1.27.5 darwin/arm64\n'
    else
      printf '%s\n' "$@" >> "$SDK_TOOL_TEST_LOG"
      [ "$SDK_TOOL_TEST_FAILURE" != 1 ] || exit 7
    fi ;;
  java) printf 'openjdk version "21.0.8"\n' ;;
  node) printf 'v24.14.1\n' ;;
  npm) printf '11.11.0\n' ;;
esac
`
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "nvm.sh"), nil, 0644); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(dir, "probe")
			cmd := exec.Command(zsh, "-f", "-c", preflight+"\nprintf 'preflight passed\\n'\n")
			// Do not inherit publishing credentials or shell startup files.
			cmd.Env = []string{
				"PATH=" + bin, "WARP_HOME=" + dir, "NVM_DIR=" + dir,
				"BUILD_TEST=" + test.buildTest, "NUGET_API_KEY=" + test.nuget, "CARGO_REGISTRY_TOKEN=" + test.cargo,
				"SDK_TOOL_TEST_LOG=" + log, "SDK_TOOL_TEST_FAILURE=" + test.dotnetFailure,
			}
			b, err := cmd.CombinedOutput()
			if !strings.Contains(string(b), test.want) {
				t.Fatalf("want %q, got %s: %v", test.want, b, err)
			}
			if wantSuccess := test.want == "preflight passed"; (err == nil) != wantSuccess {
				t.Fatalf("unexpected preflight exit: %v\n%s", err, b)
			}
			probe, _ := os.ReadFile(log)
			if test.wantProbe {
				want := "-C\n" + filepath.Join(dir, "sdk/packaging") + "\nrun\n.\ncheck-tools\ncsharp\n"
				if string(probe) != want {
					t.Fatalf("incorrect shared tool probe: %q", probe)
				}
			} else if len(probe) != 0 {
				t.Fatalf("unexpected tool probe: %s", probe)
			}
		})
	}
}

func TestHostGoToolchainRequiresSecurityPatch(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh required")
	}
	guard := componentRegion(t, `if [[ "$(go version)"`, `if [ "$NUGET_API_KEY" ] || [ "$BUILD_TEST" ]; then`)
	for _, version := range []string{"1.27.4", "1.27.5", "1.27.50", "1.28.0"} {
		t.Run(version, func(t *testing.T) {
			cmd := exec.Command(zsh, "-f", "-c", `go() { printf 'go version go%s darwin/arm64\n' "$HOST_TEST_GO_VERSION"; }; `+guard)
			cmd.Env = []string{"HOST_TEST_GO_VERSION=" + version}
			output, err := cmd.CombinedOutput()
			if (err == nil) != (version == "1.27.5") {
				t.Fatalf("Go %s: %v: %s", version, err, output)
			}
		})
	}
}
