// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"archive/zip"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A function of the release entrypoint: run.sh, or ip-databases.zsh, which
// run.sh sources. Each name is defined exactly once across both.
func runFunction(t *testing.T, name string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + ` \(\) \{\n.*?^\}\n`)
	matches := []string{}
	for _, file := range []string{"run.sh", "ip-databases.zsh"} {
		data, err := os.ReadFile(filepath.Join(rolloutRoot(t), file))
		if err != nil {
			t.Fatal(err)
		}
		matches = append(matches, pattern.FindAllString(string(data), -1)...)
	}
	if len(matches) != 1 {
		t.Fatalf("run.sh %s function count = %d, want 1", name, len(matches))
	}
	if name == "git_tag" || name == "git_tag_fdroid" {
		helpers, err := os.ReadFile(filepath.Join(rolloutRoot(t), "release-checkpoints.zsh"))
		if err != nil {
			t.Fatal(err)
		}
		return string(helpers) + "\n" + matches[0]
	}
	return matches[0]
}

// A release module points at a private tag pushed moments earlier. Exercise the
// production environment helper itself and prove its settings reach Git while
// preserving configuration supplied by the caller.
func TestConfigurePrivateGoModulesUsesBuildSSHCredentials(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init")
	runGit(t, repository, "remote", "add", "sdk", "https://github.com/urnetwork/sdk")
	runGit(t, repository, "remote", "add", "sn", "https://github.com/urfoundation/sn")

	harness := `
set -eu
eval "$1"
configure_private_go_modules
configure_private_go_modules
print -r -- "$GOPRIVATE"
print -r -- "$GONOPROXY"
print -r -- "$GONOSUMDB"
print -r -- "$GIT_CONFIG_COUNT"
git config --get test.preexisting
git config --get-regexp '^url\..*\.insteadof$' | LC_ALL=C sort
git -C "$2" remote get-url sdk
git -C "$2" remote get-url sn
`
	command := exec.Command("zsh", "-c", harness, "private-go-module-test", runFunction(t, "configure_private_go_modules"), repository)
	command.Env = append(os.Environ(),
		"GOPRIVATE=private.example",
		"GONOPROXY=proxy.example",
		"GONOSUMDB=sum.example",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=test.preexisting",
		"GIT_CONFIG_VALUE_0=preserved",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("private module setup failed: %v\n%s", err, output)
	}
	want := strings.Join([]string{
		"private.example,github.com/urnetwork,github.com/urfoundation",
		"proxy.example,github.com/urnetwork,github.com/urfoundation",
		"sum.example,github.com/urnetwork,github.com/urfoundation",
		"3",
		"preserved",
		"url.ssh://git@github.com/urfoundation/.insteadof https://github.com/urfoundation/",
		"url.ssh://git@github.com/urnetwork/.insteadof https://github.com/urnetwork/",
		"ssh://git@github.com/urnetwork/sdk",
		"ssh://git@github.com/urfoundation/sn",
		"",
	}, "\n")
	if string(output) != want {
		t.Fatalf("private module environment:\n%s\nwant:\n%s", output, want)
	}
}

func TestGoModForkUpdateRunsTidyBeforeGet(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "js"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "js", "go.mod"), []byte("module example.invalid/js\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	harness := `
set -eu
event_log="$1"
go() {
    print -r -- "$*" >> "$event_log"
}
GO_MOD_VERSION=2026
eval "$2"
go_mod_fork_update js
`
	eventLog := filepath.Join(root, "events")
	command := exec.Command("zsh", "-c", harness, "go-module-update-test", eventLog, runFunction(t, "go_mod_fork_update"))
	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("go module update failed: %v\n%s", err, output)
	}
	events, err := os.ReadFile(eventLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(events) != "mod tidy\nget -t ./...\n" {
		t.Fatalf("go module commands = %q, want %q", events, "mod tidy\nget -t ./...\n")
	}
}

// Reproduce the old false success: js sorts before a later non-module entry,
// so the loop used to replace go mod tidy's failure status with zero. The
// release must stop on the original status and must not advance to go get.
func TestGoModForkUpdateReturnsTidyFailure(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "js"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "js", "go.mod"), []byte("module example.invalid/js\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "zz-after-js"), 0o755); err != nil {
		t.Fatal(err)
	}

	harness := `
set -u
event_log="$1"
go() {
    print -r -- "$*" >> "$event_log"
    if [[ "$1 $2" = 'mod tidy' ]]; then
        return 37
    fi
    return 0
}
GO_MOD_VERSION=2026
eval "$2"
go_mod_fork_update js
`
	eventLog := filepath.Join(root, "events")
	command := exec.Command("zsh", "-c", harness, "go-module-update-test", eventLog, runFunction(t, "go_mod_fork_update"))
	command.Dir = root
	output, err := command.CombinedOutput()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || exitError.ExitCode() != 37 {
		t.Fatalf("go_mod_fork_update exit = %v, want 37; output=%s", err, output)
	}
	events, err := os.ReadFile(eventLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(events) != "mod tidy\n" {
		t.Fatalf("go module commands = %q, want %q", events, "mod tidy\n")
	}
}

func TestGoModForkUpdateRejectsMissingModule(t *testing.T) {
	command := exec.Command(
		"zsh", "-c",
		`GO_MOD_VERSION=2026; eval "$1"; go_mod_fork_update missing`,
		"go-module-update-test", runFunction(t, "go_mod_fork_update"),
	)
	command.Dir = t.TempDir()
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "missing forked module: missing/go.mod") {
		t.Fatalf("missing module exit = %v, output=%q", err, output)
	}
}

// The simulator and server fixture need the server under development, whose
// release tag follows SN. Exercise the production fork command with real tidy
// and test dependency resolution: both integration tools must stay in the Git
// release without pulling unpublished server packages into the SN module.
func TestGoModForkPreservesIntegrationToolsOutsidePublishedSNModule(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": `module example.invalid/sn

go 1.26.7

require example.invalid/server v0.0.0

replace example.invalid/server => ./missing-server
`,
		"sn.go":                                "package sn\n",
		"sim-testnet/main.go":                  "package main\nimport _ \"example.invalid/server\"\nfunc main() {}\n",
		"sim-testnet/evidence.txt":             "preserved release evidence\n",
		"scripts/server-fixture/main.go":       "package main\nfunc main() {}\n",
		"scripts/server-fixture/suite_test.go": "package main\nimport _ \"example.invalid/server/geo\"\n",
		"scripts/server-fixture/README.md":     "preserved integration fixture instructions\n",
		"scripts/qualification/main.go":        "package main\nfunc main() {}\n",
	}
	for name, contents := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	snEdit := componentRegion(t, "(cd $BUILD_HOME/sn &&\n    go_mod_edit_module", "error_trap 'sn edit'")
	forkCommand := regexp.MustCompile(`(?m)^    (go_mod_fork [^\n]+)\)$`).FindStringSubmatch(snEdit)
	if len(forkCommand) != 2 {
		t.Fatal("SN release module fork command is missing")
	}

	harness := `
set -eu
GO_MOD_VERSION=2026
# The fixture has no retract directive, so a no-op keeps this test independent
# of whether GNU sed is named sed or gsed on the test host.
BUILD_SED=true
eval "$1"
eval "$2"
eval "$3"
eval "$4"
eval "$5"
go_mod_drop_require example.invalid/server
eval "$6"
`
	command := exec.Command(
		"zsh", "-c", harness, "go-module-cycle-test",
		runFunction(t, "go_mod_drop_require"),
		runFunction(t, "go_mod_fork_rebase_local_replaces"),
		runFunction(t, "go_mod_fork_prepare"),
		runFunction(t, "go_mod_fork_tidy"),
		runFunction(t, "go_mod_fork"),
		forkCommand[1],
	)
	command.Dir = root
	command.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOWORK=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("SN module fork failed: %v\n%s", err, output)
	}
	for _, name := range []string{"sn.go", "scripts/qualification/main.go"} {
		if _, err := os.Stat(filepath.Join(root, "v2026", name)); err != nil {
			t.Fatalf("forked release lacks %s: %v", name, err)
		}
	}
	for _, name := range []string{"sim-testnet", "scripts/server-fixture"} {
		if _, err := os.Stat(filepath.Join(root, "v2026", name)); !os.IsNotExist(err) {
			t.Fatalf("%s entered the published SN module: %v", name, err)
		}
		for path, contents := range files {
			if strings.HasPrefix(path, name+"/") {
				preserved, err := os.ReadFile(filepath.Join(root, path))
				if err != nil || string(preserved) != contents {
					t.Fatalf("release did not preserve %s: %v", path, err)
				}
			}
		}
	}
	goMod, err := os.ReadFile(filepath.Join(root, "v2026", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(goMod), "example.invalid/server") {
		t.Fatalf("published SN module retained the server edge:\n%s", goMod)
	}
}

// SN replaces modules with the server checkout's third_party copies (pgx,
// go-redis) so that it compiles against server main. The release drops
// SN's server edge, and the server's own fork, which runs after SN's, moves
// third_party into server/vNNNN, so a replacement kept into ../server names a
// directory that is gone when the SN commands are built. Run the production SN
// drops and fork, then the production server fork, and build an SN command as
// sn_cli_release does: the module SN took from the server checkout must come
// from its upstream release, and replacements into other siblings must stay.
func TestSNReleaseDropsReplacementsIntoServerCheckout(t *testing.T) {
	outer := t.TempDir()
	const upstreamModule = "example.invalid/upstreamfork"
	const upstreamVersion = "v1.0.0"
	upstreamGoMod := "module " + upstreamModule + "\n\ngo 1.26.7\n"

	// A file proxy stands in for the module's upstream release.
	proxyDir := filepath.Join(outer, "goproxy", upstreamModule, "@v")
	files := map[string]string{
		filepath.Join(proxyDir, "list"):                                  upstreamVersion + "\n",
		filepath.Join(proxyDir, upstreamVersion+".info"):                 `{"Version":"` + upstreamVersion + `","Time":"2026-01-01T00:00:00Z"}` + "\n",
		filepath.Join(proxyDir, upstreamVersion+".mod"):                  upstreamGoMod,
		filepath.Join(outer, "server", "go.mod"):                         "module github.com/urnetwork/server\n\ngo 1.26.7\n",
		filepath.Join(outer, "server", "server.go"):                      "package server\n",
		filepath.Join(outer, "server", "third_party", "fork", "go.mod"):  upstreamGoMod,
		filepath.Join(outer, "server", "third_party", "fork", "fork.go"): "package upstreamfork\n\nconst Source = \"server copy\"\n",
		filepath.Join(outer, "connect", "sctp", "go.mod"):                "module example.invalid/sctp\n\ngo 1.26.7\n",
		filepath.Join(outer, "connect", "sctp", "sctp.go"):               "package sctp\n\nconst Source = \"connect sibling\"\n",
		filepath.Join(outer, "server-other", "go.mod"):                   "module example.invalid/serverother\n\ngo 1.26.7\n",
		filepath.Join(outer, "server-other", "other.go"):                 "package serverother\n\nconst Source = \"other sibling\"\n",
		filepath.Join(outer, "sn", "go.mod"): `module github.com/urfoundation/sn

go 1.26.7

require (
	example.invalid/sctp v0.0.0
	example.invalid/serverother v0.0.0
	example.invalid/upstreamfork v1.0.0
	github.com/urnetwork/server v0.0.0
)

replace example.invalid/sctp => ../connect/sctp

replace github.com/urnetwork/server => ../server

replace example.invalid/upstreamfork => ../server/third_party/fork

replace example.invalid/serverother => ../server-other
`,
		filepath.Join(outer, "sn", "cli", "miner", "main.go"): `package main

import (
	"fmt"

	"example.invalid/sctp"
	"example.invalid/serverother"
	"example.invalid/upstreamfork"
)

func main() {
	fmt.Println(upstreamfork.Source + " | " + sctp.Source + " | " + serverother.Source)
}
`,
	}
	for name, contents := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	zipFile, err := os.Create(filepath.Join(proxyDir, upstreamVersion+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(zipFile)
	for _, entry := range []struct{ name, contents string }{
		{"go.mod", upstreamGoMod},
		{"fork.go", "package upstreamfork\n\nconst Source = \"upstream\"\n"},
	} {
		writer, err := archive.Create(upstreamModule + "@" + upstreamVersion + "/" + entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(entry.contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipFile.Close(); err != nil {
		t.Fatal(err)
	}

	snEdit := componentRegion(t, "(cd $BUILD_HOME/sn &&\n    go_mod_edit_module", "error_trap 'sn edit'")
	var drops []string
	for _, match := range regexp.MustCompile(`(?m)^    (go_mod_drop_[a-z_]+ [^\n&]+) &&$`).FindAllStringSubmatch(snEdit, -1) {
		drops = append(drops, match[1])
	}
	if len(drops) == 0 || drops[0] != "go_mod_drop_require github.com/urnetwork/server" {
		t.Fatalf("SN release drops = %q, want the server edge first", drops)
	}
	snFork := regexp.MustCompile(`(?m)^    (go_mod_fork [^\n]+)\)$`).FindStringSubmatch(snEdit)
	serverEdit := componentRegion(t, "(cd $BUILD_HOME/server &&\n    go_mod_edit_module", "error_trap 'server edit'")
	serverFork := regexp.MustCompile(`(?m)^    (go_mod_fork [^\n]+)\)$`).FindStringSubmatch(serverEdit)
	if len(snFork) != 2 || len(serverFork) != 2 {
		t.Fatal("SN or server release module fork command is missing")
	}

	harness := `
set -eu
GO_MOD_VERSION=2026
BUILD_SED=true
eval "$1"
cd "$2/sn"
eval "$3"
eval "$4"
cd "$2/server"
eval "$5"
cd "$2/sn/v2026/cli/miner"
go build -trimpath -o "$2/provider" .
"$2/provider"
`
	command := exec.Command(
		"zsh", "-c", harness, "sn-release-server-replace-test",
		componentFunctions(t,
			"go_mod_drop_require",
			"go_mod_drop_replaces_into",
			"go_mod_fork_rebase_local_replaces",
			"go_mod_fork_prepare",
			"go_mod_fork_tidy",
			"go_mod_fork",
		),
		outer,
		strings.Join(drops, "\n"),
		snFork[1],
		serverFork[1],
	)
	command.Env = append(os.Environ(),
		"GOPROXY=file://"+filepath.ToSlash(filepath.Join(outer, "goproxy")),
		"GOSUMDB=off",
		"GOPRIVATE=",
		"GONOPROXY=",
		"GONOSUMDB=",
		"GOWORK=off",
		"GOTOOLCHAIN=local",
		"GOFLAGS=-modcacherw",
		"GOMODCACHE="+filepath.Join(outer, "modcache"),
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("SN command does not build after the server's release fork: %v\n%s", err, output)
	}
	if got, want := strings.TrimSpace(string(output)), "upstream | connect sibling | other sibling"; !strings.HasSuffix(got, want) {
		t.Fatalf("SN command output = %q, want it to end with %q", got, want)
	}

	goMod, err := os.ReadFile(filepath.Join(outer, "sn", "v2026", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, directive := range []string{
		"replace example.invalid/sctp => ../../connect/sctp",
		"replace example.invalid/serverother => ../../server-other",
	} {
		if !strings.Contains(string(goMod), directive) {
			t.Errorf("published SN go.mod lacks %q:\n%s", directive, goMod)
		}
	}
	for _, retired := range []string{"=> ../../server/", "=> ../../server\n", "github.com/urnetwork/server"} {
		if strings.Contains(string(goMod), retired) {
			t.Errorf("published SN go.mod keeps %q:\n%s", retired, goMod)
		}
	}
}

// The release fork moves go.mod into vNNNN. Replacements whose targets remain
// outside that directory must climb one more level afterward. Targets in an
// earlier sibling fork must follow that move too, including nested modules
// below third_party (the Server/SN layout). Preserved sibling trees and root
// nested modules (the Connect/SCTP layout) must still resolve at their old paths.
func TestGoModForkRebasesLocalReplacementsAcrossReleaseModules(t *testing.T) {
	outer := t.TempDir()
	root := filepath.Join(outer, "server")
	for _, directory := range []string{
		root,
		filepath.Join(root, "release", "local"),
		filepath.Join(root, "sctp"),
		filepath.Join(root, "third_party", "local"),
		filepath.Join(outer, "warp"),
		filepath.Join(outer, "shared"),
		filepath.Join(outer, "sn", "third_party", "substrate"),
		filepath.Join(outer, "sn", "sctp"),
		filepath.Join(outer, "sn", "release", "evidence"),
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(root, "go.mod"): `module example.invalid/server

go 1.26.7

require (
	example.invalid/evidence v0.0.0
	example.invalid/local v0.0.0
	example.invalid/obsolete v0.0.0
	example.invalid/preserved v0.0.0
	example.invalid/retained v0.0.0
	example.invalid/sctp v0.0.0
	example.invalid/shared v0.0.0
	example.invalid/sn v0.0.0
	example.invalid/substrate v0.0.0
	example.invalid/warp v0.0.0
)

replace example.invalid/evidence => ../sn/release/evidence

replace example.invalid/local => ./third_party/local

replace example.invalid/obsolete => ../obsolete

replace example.invalid/preserved => ./release/local

replace example.invalid/retained => ../sn/sctp

replace example.invalid/sctp => ./sctp

replace example.invalid/shared v0.0.0 => ../shared

replace example.invalid/sn => ../sn

replace example.invalid/substrate v0.0.0 => ../sn/third_party/substrate

replace example.invalid/versioned => example.invalid/versioned-fork v1.2.3

replace example.invalid/warp => ../warp
`,
		filepath.Join(root, "server.go"): `package server

import (
	"example.invalid/evidence"
	"example.invalid/local"
	"example.invalid/preserved"
	"example.invalid/retained"
	"example.invalid/sctp"
	"example.invalid/shared"
	"example.invalid/sn"
	"example.invalid/substrate"
	"example.invalid/warp"
)

const Value = evidence.Value + local.Value + preserved.Value + retained.Value + sctp.Value + shared.Value + sn.Value + substrate.Value + warp.Value
`,
		filepath.Join(root, "release", "local", "go.mod"):                      "module example.invalid/preserved\n\ngo 1.26.7\n",
		filepath.Join(root, "release", "local", "preserved.go"):                "package preserved\n\nconst Value = 5\n",
		filepath.Join(root, "sctp", "go.mod"):                                  "module example.invalid/sctp\n\ngo 1.26.7\n",
		filepath.Join(root, "sctp", "sctp.go"):                                 "package sctp\n\nconst Value = 4\n",
		filepath.Join(root, "third_party", "local", "go.mod"):                  "module example.invalid/local\n\ngo 1.26.7\n",
		filepath.Join(root, "third_party", "local", "local.go"):                "package local\n\nconst Value = 1\n",
		filepath.Join(outer, "warp", "go.mod"):                                 "module example.invalid/warp\n\ngo 1.26.7\n",
		filepath.Join(outer, "warp", "warp.go"):                                "package warp\n\nconst Value = 2\n",
		filepath.Join(outer, "shared", "go.mod"):                               "module example.invalid/shared\n\ngo 1.26.7\n",
		filepath.Join(outer, "shared", "shared.go"):                            "package shared\n\nconst Value = 3\n",
		filepath.Join(outer, "sn", "go.mod"):                                   "module example.invalid/sn\n\ngo 1.26.7\n",
		filepath.Join(outer, "sn", "sn.go"):                                    "package sn\n\nconst Value = 6\n",
		filepath.Join(outer, "sn", "third_party", "substrate", "go.mod"):       "module example.invalid/substrate\n\ngo 1.26.7\n",
		filepath.Join(outer, "sn", "third_party", "substrate", "substrate.go"): "package substrate\n\nconst Value = 7\n",
		filepath.Join(outer, "sn", "sctp", "go.mod"):                           "module example.invalid/retained\n\ngo 1.26.7\n",
		filepath.Join(outer, "sn", "sctp", "sctp.go"):                          "package retained\n\nconst Value = 8\n",
		filepath.Join(outer, "sn", "release", "evidence", "go.mod"):            "module example.invalid/evidence\n\ngo 1.26.7\n",
		filepath.Join(outer, "sn", "release", "evidence", "evidence.go"):       "package evidence\n\nconst Value = 9\n",
	}
	for name, contents := range files {
		if err := os.WriteFile(name, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	harness := `
set -eu
GO_MOD_VERSION=2026
BUILD_SED=true
eval "$1"
eval "$2"
eval "$3"
eval "$4"
eval "$5"
go_mod_drop_require example.invalid/obsolete
(cd ../sn && go_mod_fork 'release/evidence')
go_mod_fork 'release/local'
`
	command := exec.Command(
		"zsh", "-c", harness, "go-module-relative-replace-test",
		runFunction(t, "go_mod_drop_require"),
		runFunction(t, "go_mod_fork_rebase_local_replaces"),
		runFunction(t, "go_mod_fork_prepare"),
		runFunction(t, "go_mod_fork_tidy"),
		runFunction(t, "go_mod_fork"),
	)
	command.Dir = root
	command.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("server module fork failed: %v\n%s", err, output)
	}

	goMod, err := os.ReadFile(filepath.Join(root, "v2026", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	wantDirectives := []string{
		"replace example.invalid/evidence => ../../sn/release/evidence",
		"replace example.invalid/local => ./third_party/local",
		"replace example.invalid/preserved => ../release/local",
		"replace example.invalid/retained => ../../sn/sctp",
		"replace example.invalid/sctp => ../sctp",
		"replace example.invalid/shared v0.0.0 => ../../shared",
		"replace example.invalid/sn => ../../sn/v2026",
		"replace example.invalid/substrate v0.0.0 => ../../sn/v2026/third_party/substrate",
		"replace example.invalid/versioned => example.invalid/versioned-fork v1.2.3",
		"replace example.invalid/warp => ../../warp",
	}
	for _, directive := range wantDirectives {
		if !strings.Contains(string(goMod), directive) {
			t.Errorf("forked go.mod lacks %q:\n%s", directive, goMod)
		}
	}
	if strings.Contains(string(goMod), "example.invalid/obsolete") {
		t.Errorf("forked go.mod restored dropped dependency:\n%s", goMod)
	}

	testCommand := exec.Command("go", "test", "./...")
	testCommand.Dir = filepath.Join(root, "v2026")
	testCommand.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off")
	if output, err := testCommand.CombinedOutput(); err != nil {
		t.Fatalf("forked module does not resolve its replacements: %v\n%s", err, output)
	}
}

// Public Go module versions are content-addressed by go.sum and the checksum
// database. Deleting and recreating a tag can make a consumer retain the first
// archive forever, so release choreography must be append-only even when a
// later commit only updates a nested build module.
func TestRunPublishesImmutableAcyclicGoModuleTags(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(runData)
	for _, forbidden := range []string{
		"git push --delete origin",
		"git_tag recreate",
		"git tag -d v${EXTERNAL_WARP_VERSION}",
		"sn bootstrap push branch",
		"sn finalize branch",
	} {
		if strings.Contains(source, forbidden) {
			t.Errorf("run.sh can move a published module tag through %q", forbidden)
		}
	}

	snFork := strings.Index(source, "go_mod_fork 'sim-testnet'")
	snTag := strings.Index(source, "error_trap 'sn push branch'")
	serverFork := strings.Index(source, "go_mod_fork 'connect/sim-latency/baseline'")
	serverTag := strings.Index(source, "error_trap 'server push branch'")
	if snFork < 0 || snTag < 0 || serverFork < 0 || serverTag < 0 || !(snFork < snTag && snTag < serverFork && serverFork < serverTag) {
		t.Fatalf("immutable module order is sn-fork=%d sn-tag=%d server-fork=%d server-tag=%d", snFork, snTag, serverFork, serverTag)
	}
	if got := strings.Count(source, "(cd $BUILD_HOME/sn &&\n    git_commit &&\n    git_tag)"); got != 1 {
		t.Fatalf("SN root tag publication count = %d, want 1", got)
	}
	snStart := strings.Index(source, "(cd $BUILD_HOME/sn &&\n    go_mod_edit_module")
	if snStart < 0 {
		t.Fatal("SN release edit block is missing")
	}
	snEndOffset := strings.Index(source[snStart:], "error_trap 'sn edit'")
	if snEndOffset < 0 {
		t.Fatal("SN release edit block has no checked terminal stage")
	}
	snBlock := source[snStart : snStart+snEndOffset]
	if strings.Contains(snBlock, "go_mod_edit_require github.com/urnetwork/server") {
		t.Fatal("SN release publishes a server requirement before the server tag exists")
	}
	serverDrop := strings.Index(snBlock, "go_mod_drop_require github.com/urnetwork/server")
	serverRewrite := strings.Index(snBlock, "go_edit_require_subpackages github.com/urnetwork/server")
	simulatorFork := strings.Index(snBlock, "go_mod_fork 'sim-testnet'")
	if serverDrop < 0 || serverRewrite < 0 || simulatorFork < 0 || !(serverDrop < serverRewrite && serverRewrite < simulatorFork) {
		t.Fatalf("SN server-edge order is drop=%d rewrite=%d fork=%d", serverDrop, serverRewrite, simulatorFork)
	}
	sdkStart := strings.Index(source, "(cd $BUILD_HOME/sdk &&\n    git_commit &&\n    sdk_tagged_module_tree=")
	if sdkStart < 0 {
		t.Fatal("SDK release does not record its root module tree before publication")
	}
	sdkEndOffset := strings.Index(source[sdkStart:], "error_trap 'sdk push branch'")
	if sdkEndOffset < 0 {
		t.Fatal("SDK release block has no checked terminal stage")
	}
	sdkBlock := source[sdkStart : sdkStart+sdkEndOffset]
	if got := strings.Count(sdkBlock, "git_tag"); got != 1 {
		t.Fatalf("SDK public tag publication count = %d, want 1", got)
	}
	if !strings.Contains(sdkBlock, `test "$sdk_tagged_module_tree" = `+"`"+`git rev-parse HEAD:v${GO_MOD_VERSION}`+"`"+`)`) {
		t.Fatal("SDK release does not prove nested lock commits preserve the tagged root module tree")
	}

	// sidecar publishes two tags, each before the module that tidies against it, and proves the
	// later commits left both tagged trees alone
	publish := runFunction(t, "sidecar_release_publish")
	if got := strings.Count(publish, "\n    git_tag &&"); got != 1 {
		t.Fatalf("sidecar root tag publication count = %d, want 1", got)
	}
	if got := strings.Count(publish, "smtpproof_git_tag"); got != 1 {
		t.Fatalf("smtpproof tag publication count = %d, want 1", got)
	}
	rootTag := strings.Index(publish, "\n    git_tag &&")
	smtpproofEdit := strings.Index(publish, "smtpproof_release_edit")
	smtpproofTag := strings.Index(publish, "smtpproof_git_tag")
	cliEdit := strings.Index(publish, "sidecar_cli_release_edit")
	if smtpproofEdit < 0 || cliEdit < 0 || !(rootTag < smtpproofEdit && smtpproofEdit < smtpproofTag && smtpproofTag < cliEdit) {
		t.Fatalf("sidecar module order is root-tag=%d smtpproof-edit=%d smtpproof-tag=%d cli-edit=%d", rootTag, smtpproofEdit, smtpproofTag, cliEdit)
	}
	for _, proof := range []string{`test "$root_tree" = `, `test "$smtpproof_tree" = `} {
		if index := strings.Index(publish, proof); index < cliEdit {
			t.Fatalf("sidecar release does not prove %q after its untagged commit", proof)
		}
	}
}

// The release versions URnetwork's Go modules in dependency order,
// breadth-first from the leaves. A leaf is a module whose release edit
// requires no URnetwork module: glog, quic-go, userwireguard and goidenticons.
// Each is edited and tagged before connect, the first module edit that
// requires another module, so the leaf layer is versioned before any module
// above it.
func TestRunTagsLeafModulesBeforeConnect(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(runData)

	type moduleEdit struct {
		name       string
		start, end int
		leaf       bool
	}
	edits := []moduleEdit{}
	for _, match := range regexp.MustCompile(`(?m)^\(cd \$BUILD_HOME/([a-z-]+) &&\n    go_mod_edit_module `).FindAllStringSubmatchIndex(source, -1) {
		name := source[match[2]:match[3]]
		terminal := "\nerror_trap '" + name + " edit'\n"
		length := strings.Index(source[match[0]:], terminal)
		if length < 0 {
			t.Fatalf("%s release edit has no checked terminal stage", name)
		}
		edits = append(edits, moduleEdit{
			name:  name,
			start: match[0],
			end:   match[0] + length + len(terminal),
			leaf:  !strings.Contains(source[match[0]:match[0]+length], "go_mod_edit_require "),
		})
	}

	leaves := []string{}
	var firstRequiring *moduleEdit
	for i := range edits {
		if edits[i].leaf {
			leaves = append(leaves, edits[i].name)
		} else if firstRequiring == nil {
			firstRequiring = &edits[i]
		}
	}
	wantLeaves := []string{"glog", "quic-go", "userwireguard", "goidenticons"}
	if strings.Join(leaves, " ") != strings.Join(wantLeaves, " ") {
		t.Fatalf("leaf module edits = %v, want %v", leaves, wantLeaves)
	}
	if firstRequiring == nil || firstRequiring.name != "connect" {
		t.Fatalf("connect must be the first module edit that requires another module: %+v", edits)
	}
	for _, edit := range edits {
		if !edit.leaf {
			continue
		}
		name := regexp.QuoteMeta(edit.name)
		tag := regexp.MustCompile(`(?m)^\(cd \$BUILD_HOME/` + name + ` && ?\n    git_commit &&\n    git_tag\)\nerror_trap '` + name + ` push branch'$`)
		tags := tag.FindAllStringIndex(source, -1)
		if len(tags) != 1 {
			t.Errorf("%s tag publication count = %d, want 1", edit.name, len(tags))
			continue
		}
		if !(edit.end <= tags[0][0] && tags[0][1] < firstRequiring.start) {
			t.Errorf("leaf module %s must be edited and tagged before connect's edit: edit=%d-%d tag=%d connect-edit=%d", edit.name, edit.start, edit.end, tags[0][0], firstRequiring.start)
		}
	}
}

// SDK commits its nested build-module locks after its root module tag has been
// published. The release branch and tag deliberately have the same name, so
// the production commit helper must push an explicit heads ref instead of an
// ambiguous short refname.
func TestGitCommitPushesBranchWhenReleaseTagHasSameName(t *testing.T) {
	tempDir := t.TempDir()
	remote := filepath.Join(tempDir, "remote.git")
	repository := filepath.Join(tempDir, "release")
	version := "2026.9.7-9999999999"
	releaseRef := "v" + version

	runGit(t, tempDir, "init", "--bare", remote)
	runGit(t, tempDir, "init", "-b", releaseRef, repository)
	runGit(t, repository, "config", "user.name", "Build Harness Test")
	runGit(t, repository, "config", "user.email", "build-harness-test@example.invalid")
	taggedCommit := commitTestFile(t, repository, "root", "root module\n", "root release tree")
	runGit(t, repository, "remote", "add", "origin", remote)
	runGit(t, repository, "push", "-u", "origin", "HEAD:refs/heads/"+releaseRef)
	runGit(t, repository, "tag", "-a", releaseRef, "-m", version)
	runGit(t, repository, "push", "origin", "refs/tags/"+releaseRef)

	if err := os.WriteFile(filepath.Join(repository, "go.sum"), []byte("nested module lock\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	harness := `
set -eu
EXTERNAL_WARP_VERSION="$1"
eval "$2"
git_commit
`
	command := exec.Command("zsh", "-c", harness, "branch-tag-collision-test", version, runFunction(t, "git_commit"))
	command.Dir = repository
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("post-tag branch commit failed: %v\n%s", err, output)
	}

	head := runGit(t, repository, "rev-parse", "HEAD")
	remoteBranch := runGit(t, tempDir, "--git-dir", remote, "rev-parse", "refs/heads/"+releaseRef)
	if remoteBranch != head {
		t.Fatalf("remote release branch = %s, want post-tag commit %s", remoteBranch, head)
	}
	remoteTag := runGit(t, tempDir, "--git-dir", remote, "rev-parse", "refs/tags/"+releaseRef+"^{}")
	if remoteTag != taggedCommit {
		t.Fatalf("immutable release tag moved to %s, want %s", remoteTag, taggedCommit)
	}
	upstream := runGit(t, repository, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}")
	if upstream != "origin/"+releaseRef {
		t.Fatalf("release branch upstream = %q, want %q", upstream, "origin/"+releaseRef)
	}
}

// Exercise the exact production tag helper against a local origin. A second
// publication attempt must fail and leave both the tag object and peeled commit
// unchanged.
func TestGitTagRefusesToMovePublishedVersion(t *testing.T) {
	tempDir := t.TempDir()
	remote := filepath.Join(tempDir, "remote.git")
	repository := filepath.Join(tempDir, "release")
	runGit(t, tempDir, "init", "--bare", remote)
	runGit(t, tempDir, "init", "-b", "release", repository)
	runGit(t, repository, "config", "user.name", "Build Harness Test")
	runGit(t, repository, "config", "user.email", "build-harness-test@example.invalid")
	commitTestFile(t, repository, "first", "first\n", "first release tree")
	runGit(t, repository, "remote", "add", "origin", remote)
	runGit(t, repository, "push", "-u", "origin", "release")

	harness := `
set -u
EXTERNAL_WARP_VERSION=2026.9.7-9999999999
builder_message() { print -r -- "$*" }
eval "$1"
git_tag
`
	first := exec.Command("zsh", "-c", harness, "immutable-tag-test", runFunction(t, "git_tag"))
	first.Dir = repository
	if output, err := first.CombinedOutput(); err != nil {
		t.Fatalf("first tag publication failed: %v\n%s", err, output)
	}
	tagRef := "refs/tags/v2026.9.7-9999999999"
	before := runGit(t, repository, "ls-remote", "--tags", "origin", tagRef, tagRef+"^{}")
	commitTestFile(t, repository, "second", "second\n", "later release tree")

	second := exec.Command("zsh", "-c", harness, "immutable-tag-test", runFunction(t, "git_tag"))
	second.Dir = repository
	output, err := second.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "refusing to overwrite") {
		t.Fatalf("second tag publication exit = %v, output=%q", err, output)
	}
	after := runGit(t, repository, "ls-remote", "--tags", "origin", tagRef, tagRef+"^{}")
	if after != before {
		t.Fatalf("published tag moved:\nbefore: %s\nafter:  %s", before, after)
	}
}

// URnetwork's quic-go is a module of its own (github.com/urnetwork/quic-go)
// that connect and the server import, so a release publishes it the way it
// publishes glog: pulled, branched, renamed to its versioned path and tagged
// before connect's edit resolves it, and required at that version, with no
// replace, by every published module that requires glog. operator-core is there
// twice, for its coretest module. The build repository carries quic-go as a
// submodule beside glog.
func TestRunReleasesQuicGoLikeGlog(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(runData)
	for _, want := range []string{
		"(cd $BUILD_HOME && rm -rf quic-go)",
		"(cd $BUILD_HOME/quic-go && git_main)",
		"(cd $BUILD_HOME/quic-go && git checkout -b v${EXTERNAL_WARP_VERSION})",
	} {
		if strings.Count(source, want) != 1 {
			t.Errorf("run.sh must run %q once", want)
		}
	}
	edit := strings.Index(source, "(cd $BUILD_HOME/quic-go &&\n    go_mod_edit_module github.com/urnetwork/quic-go &&\n    go_edit_require_subpackages github.com/urnetwork/quic-go)\nerror_trap 'quic-go edit'")
	tag := strings.Index(source, "(cd $BUILD_HOME/quic-go && \n    git_commit &&\n    git_tag)\nerror_trap 'quic-go push branch'")
	glogTag := strings.Index(source, "error_trap 'glog push branch'")
	connectEdit := strings.Index(source, "error_trap 'connect edit'")
	if edit < 0 || tag < 0 || glogTag < 0 || connectEdit < 0 || !(glogTag < edit && edit < tag && tag < connectEdit) {
		t.Fatalf("quic-go must be edited and tagged after glog and before connect's edit: glog-tag=%d edit=%d tag=%d connect-edit=%d", glogTag, edit, tag, connectEdit)
	}

	blocks := regexp.MustCompile(`(?ms)^\(cd \$BUILD_HOME/([a-z/-]+) &&\n(.*?)\nerror_trap '`).FindAllStringSubmatch(source, -1)
	published := []string{}
	for _, block := range blocks {
		if !strings.Contains(block[2], "go_mod_edit_require github.com/urnetwork/glog &&") {
			continue
		}
		published = append(published, block[1])
		if !strings.Contains(block[2], "go_mod_edit_require github.com/urnetwork/quic-go &&") {
			t.Errorf("%s requires the released glog but not the released quic-go", block[1])
		}
	}
	// operator-core comes twice: its own module in its edit, and coretest, the
	// module nested in it, in its push once the root's tag is up
	wantPublished := []string{"connect", "operator-core", "operator-core", "proxy", "sdk/build", "sdk/cgo", "sdk/js", "sdk", "sn", "server", "openwrt"}
	if strings.Join(published, " ") != strings.Join(wantPublished, " ") {
		t.Errorf("published module edits = %v, want %v", published, wantPublished)
	}

	gitmodules, err := os.ReadFile(filepath.Join(rolloutRoot(t), "..", ".gitmodules"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gitmodules), "[submodule \"quic-go\"]\n\tpath = quic-go\n\turl = git@github.com:urnetwork/quic-go.git\n") {
		t.Errorf("the build repository does not carry quic-go as a submodule:\n%s", gitmodules)
	}
}

// The release's dependency vulnerability gate runs osv-scanner over each
// checkout it names, reading every go.mod and lockfile under it. URnetwork's
// quic-go is a checkout of its own, so the gate names it with warp, sdk and
// server, and scans it after the release pulls it.
func TestRunScansQuicGoForVulnerabilities(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(runData)
	loops := regexp.MustCompile(`(?m)^    for scan_dir in ([a-z -]+); do\n        scan_vulnerabilities "\$scan_dir"\n    done$`).FindAllStringSubmatchIndex(source, -1)
	if len(loops) != 1 {
		t.Fatalf("run.sh must run scan_vulnerabilities over one list of checkouts, found %d", len(loops))
	}
	list := source[loops[0][2]:loops[0][3]]
	scanned := map[string]bool{}
	for _, dir := range strings.Fields(list) {
		scanned[dir] = true
	}
	for _, want := range []string{"warp", "sdk", "server", "quic-go"} {
		if !scanned[want] {
			t.Errorf("the vulnerability scan does not cover %s: it scans %q", want, list)
		}
	}
	pull := strings.Index(source, "(cd $BUILD_HOME/quic-go && git_main)")
	if pull < 0 || loops[0][0] < pull {
		t.Errorf("the vulnerability scan must run after the release pulls quic-go: pull=%d scan=%d", pull, loops[0][0])
	}
}

// buildSed is the GNU sed run.sh exports as BUILD_SED (gsed on macOS).
func buildSed(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"gsed", "sed"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		output, err := exec.Command(path, "--version").CombinedOutput()
		if err == nil && strings.Contains(string(output), "GNU") {
			return path
		}
	}
	t.Skip("GNU sed (gsed) is not installed")
	return ""
}

// Exercise the production quic-go edit on a toy of its layout: the release
// renames the module in place to its versioned path and rewrites the root
// and subpackage imports, and the tagged tree builds under that path.
func TestQuicGoReleaseEditRenamesTheModuleInPlace(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":                        "module github.com/urnetwork/quic-go\n\ngo 1.26.7\n",
		"quic.go":                       "package quic\n\nimport \"github.com/urnetwork/quic-go/internal/protocol\"\n\nconst Value = protocol.Value\n\n// Path is the module path debug.BuildInfo reports.\nconst Path = \"github.com/urnetwork/quic-go\"\n",
		"internal/protocol/protocol.go": "package protocol\n\nconst Value = 1\n",
		"http3/http3.go":                "package http3\n\nimport (\n\tquic \"github.com/urnetwork/quic-go\"\n\t\"github.com/urnetwork/quic-go/internal/protocol\"\n)\n\nconst Value = quic.Value + protocol.Value\n",
	}
	for name, contents := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	quicEdit := componentRegion(t, "(cd $BUILD_HOME/quic-go &&\n    go_mod_edit_module", "error_trap 'quic-go edit'")
	editCommand := regexp.MustCompile(`(?s)\(cd \$BUILD_HOME/quic-go &&\n(.*)\)\n$`).FindStringSubmatch(quicEdit)
	if len(editCommand) != 2 {
		t.Fatalf("quic-go release edit is missing:\n%s", quicEdit)
	}
	harness := `
set -eu
GO_MOD_SUFFIX=/v2026
BUILD_SED="$1"
eval "$2"
eval "$3"
eval "$4"
eval "$5"
eval "$6"
`
	command := exec.Command(
		"zsh", "-c", harness, "quic-go-release-edit-test",
		buildSed(t),
		runFunction(t, "go_edit_require"),
		runFunction(t, "go_edit_require_subpackages"),
		runFunction(t, "go_mod_edit_module"),
		"true",
		editCommand[1],
	)
	command.Dir = root
	command.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("quic-go release edit failed: %v\n%s", err, output)
	}
	for name, want := range map[string]string{
		"go.mod":         "module github.com/urnetwork/quic-go/v2026\n",
		"quic.go":        "import \"github.com/urnetwork/quic-go/v2026/internal/protocol\"",
		"http3/http3.go": "quic \"github.com/urnetwork/quic-go/v2026\"\n\t\"github.com/urnetwork/quic-go/v2026/internal/protocol\"",
	} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), want) {
			t.Errorf("%s lacks %q after the release edit:\n%s", name, want, data)
		}
	}
	quic, err := os.ReadFile(filepath.Join(root, "quic.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(quic), "const Path = \"github.com/urnetwork/quic-go/v2026\"") {
		t.Errorf("the module path string was not versioned:\n%s", quic)
	}
	build := exec.Command("go", "vet", "./...")
	build.Dir = root
	build.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("the released quic-go tree does not build: %v\n%s", err, output)
	}
}

// A published module that builds connect requires the released quic-go and
// keeps no replace for it, so its consumers resolve the fork from the tag with
// no replace of their own. Exercise the production require edit on a toy
// connect that imports the fork and one of its subpackages.
func TestReleaseRequireEditLeavesNoQuicGoReplace(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":     "module github.com/urnetwork/connect\n\ngo 1.26.7\n\nrequire github.com/urnetwork/quic-go v0.0.0\n\nreplace github.com/urnetwork/quic-go => ../quic-go\n",
		"connect.go": "package connect\n\nimport (\n\tquic \"github.com/urnetwork/quic-go\"\n\t\"github.com/urnetwork/quic-go/http3\"\n)\n\nvar _ = quic.Value + http3.Value\n",
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	harness := `
set -eu
GO_MOD_SUFFIX=/v2026
EXTERNAL_WARP_VERSION=2026.11.21-1104000000
BUILD_SED="$1"
eval "$2"
eval "$3"
eval "$4"
eval "$5"
go_mod_edit_require github.com/urnetwork/quic-go
go_edit_require_subpackages github.com/urnetwork/quic-go
`
	command := exec.Command(
		"zsh", "-c", harness, "quic-go-require-edit-test",
		buildSed(t),
		runFunction(t, "go_edit_require"),
		runFunction(t, "go_edit_require_subpackages"),
		runFunction(t, "go_mod_drop_require"),
		runFunction(t, "go_mod_edit_require"),
	)
	command.Dir = root
	command.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("release require edit failed: %v\n%s", err, output)
	}
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(goMod), "replace") || strings.Contains(string(goMod), "github.com/urnetwork/quic-go v0.0.0") ||
		!strings.Contains(string(goMod), "require github.com/urnetwork/quic-go/v2026 v2026.11.21-1104000000") {
		t.Fatalf("released go.mod must require the tagged quic-go with no replace:\n%s", goMod)
	}
	connect, err := os.ReadFile(filepath.Join(root, "connect.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(connect), "quic \"github.com/urnetwork/quic-go/v2026\"\n\t\"github.com/urnetwork/quic-go/v2026/http3\"") {
		t.Fatalf("released connect still imports the unversioned quic-go:\n%s", connect)
	}
}
