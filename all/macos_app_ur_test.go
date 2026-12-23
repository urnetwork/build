// SPDX-License-Identifier: MPL-2.0

// The direct-download app's own ur (macos-app-ur.zsh), with ur's own release's recorded stubs for codesign and
// security. A real signed run is the macOS builder's.

package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The app's own signing, after ur.app's: the export's identifier and entitlements kept, and never --deep, which
// would sign ur.app and the extensions with the app's.
const macosAppUrCodesign = `
app=$(last "$@")
case "$*" in
    "--force --options runtime --timestamp --preserve-metadata=identifier,entitlements --sign ` + urMacosApplicationIdentity + ` "*URnetwork.app)
        if [ -f "$app/Contents/Helpers/ur.app/Contents/embedded.provisionprofile" ]; then record sign-outer; else record sign-outer-without-ur; fi
        exit 0
        ;;
    "--verify --deep --strict --verbose=2 "*URnetwork.app) record verify-outer; exit 0 ;;
esac
`

type macosAppUrHarness struct {
	*urMacosHarness
	app string
}

func newMacosAppUrHarness(t *testing.T) *macosAppUrHarness {
	t.Helper()
	harness := newUrMacosHarness(t)
	writeTestScript(t, filepath.Join(harness.directory, "stub-bin", "codesign"),
		urMacosStubHeader+macosAppUrCodesign+strings.TrimPrefix(urMacosStubs["codesign"], urMacosStubHeader))
	// joins the two as text, so the test sees that both architectures went in
	writeTestScript(t, filepath.Join(harness.directory, "stub-bin", "lipo"), urMacosStubHeader+`
if [ "$1 $2" != "-create -output" ]; then record unexpected-lipo; exit 41; fi
record lipo
cat "$4" "$5" > "$3"
`)
	app := filepath.Join(harness.directory, "URnetwork.app")
	copyTestContent(t, filepath.Join(app, "Contents", "Info.plist"), "<plist/>\n")
	return &macosAppUrHarness{urMacosHarness: harness, app: app}
}

func (self *macosAppUrHarness) embed(overrides ...string) componentResult {
	self.t.Helper()
	command := exec.Command("zsh", filepath.Join(rolloutRoot(self.t), "macos-app-ur.zsh"), self.app)
	command.Env = environmentWith(append([]string{
		"PATH=" + filepath.Join(self.directory, "stub-bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"UR_STUB_EVENTS=" + self.events,
		"FAIL_STEP=",
		"UR_BIN_DIR=" + filepath.Join(self.directory, "bin"),
		"BUILD_HOME=" + filepath.Join(self.directory, "home"),
		"EXTERNAL_WARP_VERSION=" + urTestVersion,
		"MACOS_PROFILES_INSTALL_DIR=" + filepath.Join(self.directory, "profiles"),
		"UR_APPLICATION_IDENTITY=",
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

var macosAppUrSteps = []string{
	"identity:application", "profile:other", "profile:ur", "lipo", "sign-engine", "verify-engine", "sign-app", "verify-app",
	"sign-outer", "verify-outer",
}

func TestMacosAppCarriesItsOwnUr(t *testing.T) {
	harness := newMacosAppUrHarness(t)
	// an earlier run's is replaced, not added to
	copyTestContent(t, filepath.Join(harness.app, "Contents", "Helpers", "ur.app", "Contents", "stale"), "old\n")
	result := harness.embed()
	if result.exitCode != 0 {
		t.Fatalf("macos-app-ur.zsh failed: %+v", result)
	}
	if events := strings.Fields(result.events); !slices.Equal(events, macosAppUrSteps) {
		t.Errorf("the chain ran %v, want %v", events, macosAppUrSteps)
	}
	helper := filepath.Join(harness.app, "Contents", "Helpers", "ur.app", "Contents")
	for name, want := range map[string]string{
		"MacOS/ur": "#!/bin/sh\necho ur darwin/amd64\n#!/bin/sh\necho ur darwin/arm64\n",
		"Helpers/ur-engine.app/Contents/MacOS/ur-engine": "#!/bin/sh\necho ur-engine darwin/arm64\n",
	} {
		if data, err := os.ReadFile(filepath.Join(helper, name)); err != nil || string(data) != want {
			t.Errorf("%s holds %q (%v)", name, data, err)
		}
	}
	if plist, err := os.ReadFile(filepath.Join(helper, "Info.plist")); err != nil || !strings.Contains(string(plist), "<string>network.ur.cli</string>") || strings.Contains(string(plist), "@VERSION") {
		t.Errorf("Info.plist is not ur's, filled: %s (%v)", plist, err)
	}
	if _, err := os.Stat(filepath.Join(helper, "stale")); !os.IsNotExist(err) {
		t.Errorf("an earlier ur.app's file is still there: %v", err)
	}
}

// Every step is fatal, so run.sh never notarizes an app without its ur or with a broken seal.
func TestMacosAppUrStepFailuresAreFatal(t *testing.T) {
	for index, step := range macosAppUrSteps {
		if step == "profile:other" {
			// a profile that does not decode is passed over
			continue
		}
		harness := newMacosAppUrHarness(t)
		result := harness.embed("FAIL_STEP=" + step)
		events := strings.Fields(result.events)
		if result.exitCode == 0 || len(events) != index+1 || events[index] != step {
			t.Errorf("%s failure did not stop the chain: exit %d, %v", step, result.exitCode, events)
		}
	}
}

func TestMacosAppUrNeedsEveryBinary(t *testing.T) {
	for _, name := range []string{"amd64/ur", "arm64/ur", "arm64/ur-engine"} {
		harness := newMacosAppUrHarness(t)
		if err := os.Remove(filepath.Join(harness.directory, "bin", "darwin", name)); err != nil {
			t.Fatal(err)
		}
		if result := harness.embed(); result.exitCode == 0 || strings.Contains(result.events, "sign-") || !strings.Contains(result.output, "darwin/"+name) {
			t.Errorf("the app was signed without %s: %+v", name, result)
		}
	}
}
