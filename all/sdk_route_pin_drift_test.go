// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// Stands in for go build of sdk tools/serverroutepin: it accepts only the
// step's own build, in the sdk checkout with GOWORK off and GOFLAGS empty, and
// fails it when FAIL_STEP is route-pin-build. The tool it writes accepts only
// check of the server checkout at HEAD, run in the sdk checkout, and prints
// ROUTE_PIN_OUTPUT (to stdout when it exits 0, to stderr otherwise, as the
// tool does) and exits ROUTE_PIN_EXIT. builder_message records each post and
// prints it.
const sdkRoutePinSetup = `
mkdir -p "$BUILD_HOME/sdk" "$BUILD_HOME/server"
# its own step before this one (go_apps_release_test.go)
go_apps_preflight() { return 0; }
builder_message() {
    record_component_step message
    print -r -- "message: $1"
}
go() {
    if [[ "$PWD" != "$BUILD_HOME/sdk" || "$GOWORK" != off || -n "$GOFLAGS" || "$#" != 4 || "$1 $2" != "build -o" || "$4" != ./tools/serverroutepin ]]; then
        record_component_step "unexpected-go:$*"
        return 41
    fi
    if ! record_component_step route-pin-build; then
        print -r -- "tools/serverroutepin/main.go:31:1: syntax error: non-declaration statement outside function body"
        for line in {2..14}; do print -r -- "tools/serverroutepin/main.go:$line:2: undefined: x$line"; done
        return 1
    fi
    cat > "$3" <<'TOOL'
#!/bin/sh
if [ "$PWD" != "$BUILD_HOME/sdk" ] || [ "$*" != "-server $BUILD_HOME/server check HEAD" ]; then
    printf 'unexpected-check:%s\n' "$*" >> "$BUILD_HOME/events"
    exit 41
fi
printf 'route-pin-check\n' >> "$BUILD_HOME/events"
if [ "$ROUTE_PIN_EXIT" = 0 ]; then
    printf '%s\n' "$ROUTE_PIN_OUTPUT"
else
    printf '%s\n' "$ROUTE_PIN_OUTPUT" >&2
fi
exit "$ROUTE_PIN_EXIT"
TOOL
    chmod +x "$3"
}
`

// The step's region: from the IP-database-only run's exit, which stays before
// it, to the next preparation step. The error_trap after it fails the run if
// the step leaves a failed status behind.
func sdkRoutePinSource(t *testing.T) string {
	t.Helper()
	return componentRegion(t, "# The scheduled IP-database-only run", "# Read pins from the selected component recipes") +
		"\nerror_trap 'the step after the sdk route pin check'\n"
}

func runSdkRoutePin(t *testing.T, overrides ...string) componentResult {
	t.Helper()
	temp := t.TempDir()
	result := runComponent(t, sdkRoutePinSource(t), sdkRoutePinSetup, append([]string{"TMPDIR=" + temp, "FAIL_STEP=", "BUILD_IP_DATABASES_ONLY="}, overrides...)...)
	if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
		t.Errorf("the step left %v in TMPDIR (%v)", left, err)
	}
	return result
}

// The posts of one run, each the text builder_message was given (and the
// output after it, which the step does not write).
func sdkRoutePinMessages(output string) []string {
	return strings.Split("\n"+output, "\nmessage: ")[1:]
}

// The tool's report when the server differs: the decide lines first, then the
// others, then what to do (sdk tools/serverroutepin check).
func sdkRoutePinReport(decide []string, other []string) string {
	var out strings.Builder
	out.WriteString("the server at HEAD (90de316911) differs from the route pin (6df1cb0ea0), from the pin to the server:\n")
	if 0 < len(decide) {
		fmt.Fprintf(&out, "%d the sdk decides (an administration route or class, a route it may call that is gone, or a class it does not know):\n", len(decide))
		for _, line := range decide {
			fmt.Fprintf(&out, "  %s\n", line)
		}
	}
	if 0 < len(other) {
		fmt.Fprintf(&out, "%d other:\n", len(other))
		for _, line := range other {
			fmt.Fprintf(&out, "  %s\n", line)
		}
	}
	out.WriteString("decide each administration route's credential in apiAdminRouteAccess, then go run ./tools/serverroutepin update 90de3169117c3a5c0e1b8a7b6e3c2f1d0a9b8c7d and run the sdk's route tests (AUTHZ-CLIENT.md)")
	return out.String()
}

// In step, the check runs against the server checkout's HEAD, its line goes to
// the build log, and nothing is posted.
func TestSdkRoutePinInStepPostsNothing(t *testing.T) {
	line := "the server at HEAD (6df1cb0ea0) serves the routes pinned at 6df1cb0ea0"
	result := runSdkRoutePin(t, "ROUTE_PIN_EXIT=0", "ROUTE_PIN_OUTPUT="+line)
	want := "route-pin-build\nroute-pin-check\nrelease-continued\n"
	if result.exitCode != 0 || result.events != want {
		t.Fatalf("result = %+v, want exit 0 and events %q", result, want)
	}
	if !strings.Contains(result.output, line+"\n") {
		t.Errorf("the build log does not hold the check's line %q:\n%s", line, result.output)
	}
}

// When server main differs, one post carries the count of differences of each
// kind, how many the sdk decides first, and the report trimmed to its first 20
// differences (the ones the sdk decides come first) and Slack's 3000
// characters; the build log holds the whole report. The release goes on.
func TestSdkRoutePinDriftPostsTheReport(t *testing.T) {
	longRoute := "/network/" + strings.Repeat("x", 280)
	cases := []struct {
		name    string
		decide  []string
		other   []string
		summary string
		posted  []string
		absent  []string
	}{
		{
			name:    "two differences",
			decide:  []string{"+ POST /network/admin/block-client AppAdmin"},
			other:   []string{"+ GET /network/clients/stats Client"},
			summary: "Differences: 2 (2 added, 0 removed, 0 reclassified), 1 of them for the sdk to decide first",
			posted: []string{
				"the server at HEAD (90de316911) differs from the route pin (6df1cb0ea0), from the pin to the server:\n",
				"1 the sdk decides (",
				"  + POST /network/admin/block-client AppAdmin\n",
				"1 other:\n  + GET /network/clients/stats Client\n",
				"then go run ./tools/serverroutepin update 90de3169117c3a5c0e1b8a7b6e3c2f1d0a9b8c7d and run",
			},
			absent: []string{"more, in the build log"},
		},
		{
			name: "25 differences",
			decide: []string{
				"- GET /network/clients/legacy Client",
				"+ POST /network/admin/block-client AppAdmin",
				"~ POST /network/remove-client Client -> Network",
			},
			other: func() []string {
				var lines []string
				for i := 0; i < 22; i++ {
					lines = append(lines, fmt.Sprintf("+ GET /network/new-%02d Client", i))
				}
				return lines
			}(),
			summary: "Differences: 25 (23 added, 1 removed, 1 reclassified), 3 of them for the sdk to decide first",
			posted: []string{
				"3 the sdk decides (",
				"  - GET /network/clients/legacy Client\n  + POST /network/admin/block-client AppAdmin\n  ~ POST /network/remove-client Client -> Network\n22 other:\n",
				"  + GET /network/new-16 Client\n  ... and 5 more, in the build log\ndecide each administration route's credential",
			},
			absent: []string{"GET /network/new-17 "},
		},
		{
			name:    "long routes",
			decide:  []string{"+ POST " + longRoute + "/0 AppAdmin", "+ POST " + longRoute + "/1 AppAdmin"},
			other:   []string{"+ GET " + longRoute + "/2 Client", "+ GET " + longRoute + "/3 Client", "+ GET " + longRoute + "/4 Client", "+ GET " + longRoute + "/5 Client", "+ GET " + longRoute + "/6 Client", "+ GET " + longRoute + "/7 Client", "+ GET " + longRoute + "/8 Client", "+ GET " + longRoute + "/9 Client"},
			summary: "Differences: 10 (10 added, 0 removed, 0 reclassified), 2 of them for the sdk to decide first",
			posted:  []string{"  + POST " + longRoute + "/0 AppAdmin\n", "... cut here; the whole output is in the build log"},
			absent:  []string{longRoute + "/9"},
		},
	}
	for _, c := range cases {
		report := sdkRoutePinReport(c.decide, c.other)
		result := runSdkRoutePin(t, "ROUTE_PIN_EXIT=1", "ROUTE_PIN_OUTPUT="+report)
		want := "route-pin-build\nroute-pin-check\nmessage\nrelease-continued\n"
		if result.exitCode != 0 || result.events != want {
			t.Errorf("%s: result = %+v, want exit 0 and events %q", c.name, result, want)
			continue
		}
		if !strings.Contains(result.output, report+"\n") {
			t.Errorf("%s: the build log does not hold the whole report:\n%s", c.name, result.output)
		}
		messages := sdkRoutePinMessages(result.output)
		if len(messages) != 1 {
			t.Errorf("%s: posts = %q, want one", c.name, messages)
			continue
		}
		message := messages[0]
		if !strings.HasPrefix(message, "sdk server route pin: server main has moved past the sdk's pin. "+c.summary+".") {
			t.Errorf("%s: the post does not start with the summary %q:\n%s", c.name, c.summary, message)
		}
		for _, posted := range c.posted {
			if !strings.Contains(message, posted) {
				t.Errorf("%s: the post does not hold %q:\n%s", c.name, posted, message)
			}
		}
		for _, absent := range c.absent {
			if strings.Contains(message, absent) {
				t.Errorf("%s: the post holds %q:\n%s", c.name, absent, message)
			}
		}
		// what Slack shows: builder_message's echo turns each \n into a line
		// break, and a section's text is at most 3000 characters
		if shown := strings.ReplaceAll(message, `\n`, "\n"); 3000 < len(shown) {
			t.Errorf("%s: the post is %d characters, over Slack's 3000", c.name, len(shown))
		}
	}
}

// When the check cannot tell (exit 2, or any code but 0 and 1), one post says
// so with the tool's reason, and the release goes on.
func TestSdkRoutePinCannotTellPostsWhy(t *testing.T) {
	why := `the server repository /build/server holds no commit "HEAD" (this never fetches): exit status 128: fatal: not a git repository`
	for _, code := range []string{"2", "134"} {
		result := runSdkRoutePin(t, "ROUTE_PIN_EXIT="+code, "ROUTE_PIN_OUTPUT="+why)
		want := "route-pin-build\nroute-pin-check\nmessage\nrelease-continued\n"
		if result.exitCode != 0 || result.events != want {
			t.Errorf("exit %s: result = %+v, want exit 0 and events %q", code, result, want)
			continue
		}
		messages := sdkRoutePinMessages(result.output)
		if len(messages) != 1 {
			t.Errorf("exit %s: posts = %q, want one", code, messages)
			continue
		}
		start := "sdk server route pin: could not tell whether server main has moved past the sdk's pin (check exit " + code + "). Nothing fails."
		if !strings.HasPrefix(messages[0], start) || !strings.Contains(messages[0], why) {
			t.Errorf("exit %s: the post = %q, want it to start %q and hold %q", code, messages[0], start, why)
		}
	}
}

// A check that does not build is posted as could not tell, with the first 12
// lines of go's output, and the release goes on without running it.
func TestSdkRoutePinBuildFailureDoesNotStopTheRelease(t *testing.T) {
	result := runSdkRoutePin(t, "FAIL_STEP=route-pin-build", "ROUTE_PIN_EXIT=0", "ROUTE_PIN_OUTPUT=unused")
	want := "route-pin-build\nmessage\nrelease-continued\n"
	if result.exitCode != 0 || result.events != want {
		t.Fatalf("result = %+v, want exit 0 and events %q", result, want)
	}
	messages := sdkRoutePinMessages(result.output)
	start := "sdk server route pin: could not tell whether server main has moved past the sdk's pin (the check did not build, go build exit 1). Nothing fails."
	compile := "tools/serverroutepin/main.go:31:1: syntax error: non-declaration statement outside function body"
	if len(messages) != 1 || !strings.HasPrefix(messages[0], start) || !strings.Contains(messages[0], compile) {
		t.Fatalf("posts = %q, want one that starts %q and holds %q", messages, start, compile)
	}
	if !strings.Contains(messages[0], "undefined: x12") || strings.Contains(messages[0], "undefined: x13") {
		t.Errorf("the post does not stop after go's first 12 lines:\n%s", messages[0])
	}
	if !strings.Contains(result.output, "undefined: x14\n") {
		t.Errorf("the build log does not hold go's whole output:\n%s", result.output)
	}
}
