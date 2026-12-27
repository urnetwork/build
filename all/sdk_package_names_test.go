// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The nightly tests the SDK package programs before it allocates a version, and
// those tests see no publishing credential. A failure names its tests and lets
// the release go on.
func TestRunTestsTheSDKPackagePrograms(t *testing.T) {
	source := componentRegion(t, "# The tests of the programs that build, check and publish the SDK packages", "\n# Cross-platform build guards")
	const setup = `
export NPM_TOKEN=x NUGET_API_KEY=x EXTERNAL_WARP_VERSION
go() {
    [[ "$*" == "-C $BUILD_HOME/sdk/packaging test -count=1 -v -timeout 10m ." ]] || { record_component_step "unexpected-go:$*"; return 41; }
    local name
    for name in ${=SDK_CREDENTIALS} EXTERNAL_WARP_VERSION; do
        if [[ -n "${(P)name}" ]]; then record_component_step "inherited:$name"; fi
    done
    record_component_step packaging-tests
    print -r -- "$TEST_OUTPUT"
    [[ -z "$TEST_OUTPUT" || "$TEST_OUTPUT" == *$'\n'ok ]]
}
builder_message() { record_component_step "message:$1"; }
`
	data, err := os.ReadFile("release-state.py")
	if err != nil {
		t.Fatal(err)
	}
	auth := regexp.MustCompile(`(?s)\nAUTH = \((.*?)\)`).FindStringSubmatch(string(data))
	if auth == nil {
		t.Fatal("release-state.py names no publishing credentials")
	}
	names := regexp.MustCompile(`\w+`).FindAllString(auth[1], -1)
	overrides := []string{"SDK_CREDENTIALS=" + strings.Join(names, " ")}
	for _, name := range names {
		overrides = append(overrides, name+"=synthetic")
	}
	const started = "message:testing the SDK package programs\npackaging-tests\n"
	if result := runComponent(t, source, setup, overrides...); result.exitCode != 0 || result.events != started+"release-continued\n" {
		t.Fatalf("%+v", result)
	}
	for output, named := range map[string]string{
		"ok so far\n--- FAIL: TestOne (0.01s)\n    a_test.go:1: x\n--- FAIL: TestTwo (0.02s)\nFAIL": "(TestOne TestTwo)",
		"package.go:1: syntax error": "(they did not run to the end)",
	} {
		result := runComponent(t, source, setup, append(overrides, "TEST_OUTPUT="+output)...)
		if result.exitCode != 0 || !strings.HasPrefix(result.events, started+"message:WARNING: ") || !strings.Contains(result.events, named) || !strings.HasSuffix(result.events, "release-continued\n") {
			t.Errorf("%q: %+v", output, result)
		}
	}
}

// The nightly's log names every test that skipped itself, with its reason, also
// when the step is green. No message is sent for them.
func TestRunNamesTheSDKPackageTestsThatDidNotRun(t *testing.T) {
	source := componentRegion(t, "# The tests of the programs that build, check and publish the SDK packages", "\n# Cross-platform build guards")
	const setup = `
go() { print -r -- "$TEST_OUTPUT"; [[ "$TEST_OUTPUT" == *$'\n'ok ]]; }
builder_message() { record_component_step "message:$1"; }
`
	const skipped = "=== RUN   TestOne\n    a_test.go:71: not run, no cmake\n--- SKIP: TestOne (0.00s)\n" +
		"=== RUN   TestTwo\n    a_test.go:9: a note\n--- PASS: TestTwo (0.00s)\n" +
		"=== RUN   TestThree\n=== RUN   TestThree/part\n--- SKIP: TestThree (0.00s)\n"
	const named = "SDK package test not run: TestOne (not run, no cmake)\nSDK package test not run: TestThree (no reason given)\n"
	for result, messages := range map[string]int{"ok": 1, "--- FAIL: TestFour (0.01s)\nFAIL": 2} {
		got := runComponent(t, source, setup, "TEST_OUTPUT="+skipped+result)
		if got.exitCode != 0 || !strings.Contains(got.output, named) || strings.Count(got.output, "test not run: ") != 2 || strings.Count(got.events, "message:") != messages {
			t.Errorf("%q: %+v", result, got)
		}
	}
}

// npm refused the package's second name: the release goes on and the message
// has npm's reason.
func TestRunReportsAnUnpublishedNpmName(t *testing.T) {
	source := componentRegion(t, "# npm has the package under a second name", "\n\n\n")
	const setup = `
builder_message() { printf 'message:%s\n' "$1" >> "$event_log"; }
mkdir -p "$BUILD_HOME/sdk/js/release"
if [[ -n "$NPM_NAME" ]]; then print -r -- "$NPM_NAME" > "$BUILD_HOME/sdk/js/release/npm-name.json"; fi
`
	for _, test := range []struct{ name, result, want string }{
		{"no credential", ``, ""},
		{"published", `{"name":"urnetwork","version":"0.0.0-123"}`, ""},
		{"an earlier version's", `{"name":"urnetwork","version":"0.0.0-122","failed":"code E403"}`, ""},
		{"refused", `{"name":"urnetwork","version":"0.0.0-123","failed":"npm publish urnetwork-0.0.0-123.tgz: exit status 1: code E403: 403 Forbidden\nmore"}`,
			"message:warning: npm `urnetwork` was not published for `0.0.0-123`: npm publish urnetwork-0.0.0-123.tgz: exit status 1: code E403: 403 Forbidden; see factury/release plan --channel sdk-npm\n"},
		{"cut off", `{"name":`, "message:warning: npm `urnetwork` was not published for `0.0.0-123`: its result is unreadable; see factury/release plan --channel sdk-npm\n"},
	} {
		result := runComponent(t, source, setup, "NPM_NAME="+test.result)
		if result.exitCode != 0 || result.events != test.want+"release-continued\n" {
			t.Errorf("%s: %+v", test.name, result)
		}
	}
}

// The publisher check reads the registries from the sealed plan, so a registry
// that the SDK drops or adds is not a fault of the release.
func TestRunChecksTheRegistriesOfTheSealedPlan(t *testing.T) {
	source := componentRegion(t, "# The plan names the registries of the SDK", `if [[ "$SDK_NPM_PUBLISH" = yes ]]; then`)
	const setup = `
mkdir -p "$BUILD_HOME/sdk/packaging/release"
print -r -- "$PLAN" > "$BUILD_HOME/sdk/packaging/release/plan.json"
go() {
    local registry=${@[-1]}
    record_component_step "credential:$registry"
    case " $KNOWN " in *" $registry "*) ;; *) print -u2 "panic: unknown package registry: $registry"; return 2 ;; esac
    case " $CREDENTIALS " in *" $registry "*) print yes ;; *) print no ;; esac
}
`
	for _, test := range []struct {
		name, plan, known, credentials string
		exit                           int
	}{
		{"the present registries", `{"registries":{"npm":true,"pypi":false,"swift":false}}`, "npm pypi swift", "npm", 0},
		{"one more registry", `{"registries":{"npm":true,"cocoapods":false}}`, "npm cocoapods", "npm", 0},
		{"a credential that appeared", `{"registries":{"npm":true,"pypi":false}}`, "npm pypi", "npm pypi", 1},
		{"a credential that is gone", `{"registries":{"npm":true}}`, "npm", "", 1},
		{"no registries", `{"registries":{}}`, "npm", "", 4},
		{"no plan", ``, "npm", "", 4},
	} {
		result := runComponent(t, source, setup, "PLAN="+test.plan, "KNOWN="+test.known, "CREDENTIALS="+test.credentials)
		if result.exitCode != test.exit || strings.Contains(result.events, "release-continued") != (test.exit == 0) {
			t.Errorf("%s: %+v", test.name, result)
		}
	}
}

// CocoaPods takes no new packages.
func TestBuildNamesNoCocoaPodsRegistry(t *testing.T) {
	for _, name := range []string{"run.sh", "release-state.py"} {
		data, err := os.ReadFile(filepath.Join(rolloutRoot(t), name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(data)), "cocoapods") {
			t.Errorf("%s still names CocoaPods", name)
		}
	}
}
