// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Before a release is published, run.sh writes BUILDER-SHA256SUMS (the
// release's files and their sha256, from this machine's own copies), signs it
// with the build machine's chip key, and uploads both, after the provider
// install scripts. These tests run that production code with stand-ins for
// GitHub and for the chip (chipsign).

const builderSumsSetup = `
printf 'fixture:%s\n' "$BUILD_HOME" >> "$event_log"
GO_MOD_SUFFIX="$PROVIDER_MODULE_SUFFIX"
mkdir -p "$BUILD_HOME/out" "$BUILD_HOME/connect${GO_MOD_SUFFIX}/scripts"
for script in Provider_Install_Linux.sh Provider_Install_macOS.sh Provider_Install_Win32.ps1 urnet-tools.ps1 urnetwork-updater.ps1; do
    printf 'script %s\n' "$script" > "$BUILD_HOME/connect${GO_MOD_SUFFIX}/scripts/$script"
done
cat > "$BUILD_HOME/chipsign" <<'CHIPSIGN'
#!/bin/sh
printf 'chip:sign\n' >> "$BUILD_HOME/events"
if [ "$CHIP_FAIL" = 1 ]; then echo "chipsign: the chip refused" >&2; exit 1; fi
if [ "$1" != sign ] || [ "$3" != "$BUILD_CHIP_KEY" ] || [ "$5" != f16e7e1d7bd53451 ]; then echo "chipsign: wrong arguments" >&2; exit 2; fi
cat > "$BUILD_HOME/chipsign-signed"
# a stand-in signature, as long as an ML-DSA-87 one: 6172 base64 characters
head -c 4627 /dev/zero | base64 | tr -d '\n'
echo
CHIPSIGN
chmod +x "$BUILD_HOME/chipsign"
: > "$BUILD_HOME/build.chipkey"
if [ "$NO_KEY" != 1 ]; then
    export BUILD_CHIPSIGN="$BUILD_HOME/chipsign" BUILD_CHIP_KEY="$BUILD_HOME/build.chipkey" BUILD_CHIP_KEY_ID=f16e7e1d7bd53451
fi
builder_message() { printf 'message:%s\n' "$1" >> "$event_log"; }
`

// one nightly: its files go up, then the step before publishing
const builderSumsRun = `
for name in ${=ASSETS}; do
    printf 'asset %s\n' "$name" > "$BUILD_HOME/out/$name"
    github_release_upload "$name" "$BUILD_HOME/out/$name"
done
builder_sums_publish "$PRERELEASE"
printf 'release-published\n' >> "$event_log"
`

func runBuilderSums(t *testing.T, runs int, overrides ...string) (componentResult, string) {
	t.Helper()
	paths := componentRegion(t, "provider_release_scripts_dir=", "\n\n")
	setup := componentFunctions(t, "builder_sums_record", "builder_sums_sign", "builder_sums_publish") + builderSumsSetup + paths
	defaults := []string{"ASSETS=a.apk b.zip", "PRERELEASE=", "CHIP_FAIL=", "NO_KEY=", "PROVIDER_MODULE_SUFFIX="}
	result := runComponent(t, strings.Repeat(builderSumsRun, runs), setup, append(defaults, overrides...)...)
	return result, result.output
}

// the files run.sh wrote for version 0.0.0-123 in the fixture
func builderSumsFiles(t *testing.T, result componentResult) (string, string) {
	t.Helper()
	dir := builderSumsDir(t, result)
	list, err := os.ReadFile(filepath.Join(dir, "BUILDER-SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	sigs, err := os.ReadFile(filepath.Join(dir, "BUILDER-SHA256SUMS.sigs"))
	if err != nil {
		t.Fatal(err)
	}
	return string(list), string(sigs)
}

func builderSumsDir(t *testing.T, result componentResult) string {
	t.Helper()
	for _, line := range strings.Split(result.events, "\n") {
		if dir, ok := strings.CutPrefix(line, "fixture:"); ok {
			return filepath.Join(dir, ".release-checkpoints", "0.0.0-123", "builder-sums")
		}
	}
	t.Fatalf("no fixture path in events:\n%s", result.events)
	return ""
}

func sha256Line(content, name string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:]) + "  " + name
}

func TestBuilderSumsSignedAndUploadedBeforePublishing(t *testing.T) {
	result, output := runBuilderSums(t, 1, "ASSETS=b.zip a.apk", "PROVIDER_MODULE_SUFFIX=/v2026")
	if result.exitCode != 0 {
		t.Fatalf("exit %d\n%s\n%s", result.exitCode, output, result.events)
	}
	events := result.events
	// the scripts, then the list, then its signature, and only then publishing
	order := []string{"asset:a.apk", "asset:Provider_Install_Linux-0.0.0-123.sh", "asset:urnetwork-updater-0.0.0-123.ps1",
		"asset:BUILDER-SHA256SUMS\n", "asset:BUILDER-SHA256SUMS.sigs", "release-published"}
	at := 0
	for _, want := range order {
		i := strings.Index(events[at:], want)
		if i < 0 {
			t.Fatalf("%q missing or out of order in:\n%s", want, events)
		}
		at += i
	}
	list, sigs := builderSumsFiles(t, result)
	want := strings.Join([]string{
		"urnetwork-build-sums 1 v0.0.0-123",
		sha256Line("script Provider_Install_Linux.sh\n", "Provider_Install_Linux-0.0.0-123.sh"),
		sha256Line("script Provider_Install_Win32.ps1\n", "Provider_Install_Win32-0.0.0-123.ps1"),
		sha256Line("script Provider_Install_macOS.sh\n", "Provider_Install_macOS-0.0.0-123.sh"),
		sha256Line("asset a.apk\n", "a.apk"),
		sha256Line("asset b.zip\n", "b.zip"),
		sha256Line("script urnet-tools.ps1\n", "urnet-tools-0.0.0-123.ps1"),
		sha256Line("script urnetwork-updater.ps1\n", "urnetwork-updater-0.0.0-123.ps1"),
	}, "\n") + "\n"
	if list != want {
		t.Fatalf("BUILDER-SHA256SUMS:\n%s\nwant:\n%s", list, want)
	}
	lines := strings.Split(strings.TrimSuffix(sigs, "\n"), "\n")
	if len(lines) != 2 || lines[0] != "urnetwork-signatures 1" || !strings.HasPrefix(lines[1], "ml-dsa-87 f16e7e1d7bd53451 ") || len(lines[1]) != len("ml-dsa-87 f16e7e1d7bd53451 ")+6172 {
		t.Fatalf("BUILDER-SHA256SUMS.sigs:\n%.200s", sigs)
	}
}

func TestBuilderSumsStopBeforePublishing(t *testing.T) {
	for _, c := range []struct {
		name     string
		override string
		reason   string
	}{
		{"the chip refuses", "CHIP_FAIL=1", "the chip did not sign: chipsign: the chip refused"},
		{"no key set up", "NO_KEY=1", "BUILD_CHIPSIGN, BUILD_CHIP_KEY and BUILD_CHIP_KEY_ID are not set"},
	} {
		t.Run(c.name, func(t *testing.T) {
			result, output := runBuilderSums(t, 1, c.override)
			if result.exitCode == 0 || strings.Contains(result.events, "release-published") || strings.Contains(result.events, "asset:BUILDER-SHA256SUMS") {
				t.Fatalf("went on: exit %d\n%s\n%s", result.exitCode, output, result.events)
			}
			if !strings.Contains(result.events, "message:error: `v0.0.0-123` is not published: the build machine could not sign its list of files (BUILDER-SHA256SUMS): "+c.reason) {
				t.Fatalf("no reason given:\n%s", result.events)
			}
		})
	}
}

// A resumed run makes the same list and keeps the signature it already made:
// the chip signs once, and the same bytes go up again.
func TestBuilderSumsResumeKeepsTheSignature(t *testing.T) {
	result, output := runBuilderSums(t, 2)
	if result.exitCode != 0 {
		t.Fatalf("exit %d\n%s\n%s", result.exitCode, output, result.events)
	}
	if strings.Count(result.events, "chip:sign") != 1 {
		t.Fatalf("the chip signed %d times:\n%s", strings.Count(result.events, "chip:sign"), result.events)
	}
	if strings.Count(result.events, "release-published") != 2 {
		t.Fatalf("%s", result.events)
	}
}

// A prerelease (the per-architecture APKs) gets its own list, without the
// provider scripts.
func TestBuilderSumsPrereleaseHasNoScripts(t *testing.T) {
	result, output := runBuilderSums(t, 1, "PRERELEASE=true", "ASSETS=c.apk")
	if result.exitCode != 0 {
		t.Fatalf("exit %d\n%s\n%s", result.exitCode, output, result.events)
	}
	list, _ := builderSumsFiles(t, result)
	if want := "urnetwork-build-sums 1 v0.0.0-123\n" + sha256Line("asset c.apk\n", "c.apk") + "\n"; list != want {
		t.Fatalf("BUILDER-SHA256SUMS:\n%s", list)
	}
	if strings.Contains(result.events, "Provider_Install") {
		t.Fatalf("scripts on a prerelease:\n%s", result.events)
	}
}
