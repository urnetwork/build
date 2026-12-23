// SPDX-License-Identifier: MPL-2.0

// URnetwork for OpenWrt in the nightly: the openwrt submodule is pulled before
// the test loop runs its test.sh, versioned and tagged against the release's
// module tags, built into .apk, .ipk and tarball packages by its
// scripts/build-release.sh, and attached to the release through
// github_release_upload, which lists each file in the signed
// BUILDER-SHA256SUMS.
package allbuild

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const openwrtTestVersion = "2026.1.1-1000000000"

func TestOpenWrtIsABuildSubmodule(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "..", ".gitmodules"))
	if err != nil {
		t.Fatal(err)
	}
	want := "[submodule \"openwrt\"]\n\tpath = openwrt\n\turl = git@github.com:urnetwork/openwrt.git\n"
	if !strings.Contains(string(data), want) {
		t.Fatalf(".gitmodules does not list the openwrt submodule as\n%s", want)
	}
}

// The checkout is pulled with the other app repositories, before the test loop
// runs openwrt/test.sh on main; the release then cuts its version branch,
// requires the URnetwork modules at this release's tags once they exist, and
// commits and tags it before the build repository's release commit pins it.
func TestRunPullsVersionsAndTagsOpenWrt(t *testing.T) {
	script := readRunScript(t)
	index := func(text string) int {
		t.Helper()
		return uniqueIndex(t, script, text)
	}
	reset := index("    (cd $BUILD_HOME && rm -rf openwrt)\n")
	pull := index("(cd $BUILD_HOME/openwrt && git_main)\nerror_trap 'pull openwrt'\n")
	testLoop := index("    for m in `find $BUILD_HOME -type d -d 1 -exec basename {} \\;`; do\n")
	version := index("warpctl stage version next release")
	branch := index("(cd $BUILD_HOME/openwrt && git checkout -b v${EXTERNAL_WARP_VERSION})\nerror_trap 'openwrt prepare version branch'\n")
	edit := index("(cd $BUILD_HOME/openwrt &&\n    go_mod_edit_gvisor &&\n")
	editTrap := index("\nerror_trap 'openwrt edit'\n")
	tag := index("(cd $BUILD_HOME/openwrt &&\n    git_commit &&\n    git_tag)\nerror_trap 'openwrt push branch'\n")
	releaseCommit := index("    git commit -m \"${EXTERNAL_WARP_VERSION}\" &&\n    git_push_generated_paths --main-wins . &&\n    git_tag)\nerror_trap 'push branch'\n")
	if !(reset < pull && pull < testLoop && testLoop < version && version < branch && branch < edit && edit < editTrap && editTrap < tag && tag < releaseCommit) {
		t.Fatalf("openwrt order: reset=%d pull=%d test-loop=%d version=%d branch=%d edit=%d edit-trap=%d tag=%d release-commit=%d",
			reset, pull, testLoop, version, branch, edit, editTrap, tag, releaseCommit)
	}
	for _, module := range []string{"glog", "quic-go", "goidenticons", "connect", "sdk"} {
		if moduleTag := index("error_trap '" + module + " push branch'\n"); moduleTag > edit {
			t.Errorf("openwrt requires %s at this release before its tag is pushed", module)
		}
	}
	region := script[edit:editTrap]
	for _, line := range []string{
		"go_mod_edit_require github.com/urnetwork/connect &&",
		"go_mod_edit_require github.com/urnetwork/glog &&",
		"go_mod_edit_require github.com/urnetwork/quic-go &&",
		"go_mod_edit_require github.com/urnetwork/sdk &&",
		"go_mod_edit_require github.com/urnetwork/goidenticons &&",
		"go mod tidy)",
	} {
		if !strings.Contains(region, "    "+line+"\n") && !strings.HasSuffix(region, "    "+line) {
			t.Errorf("openwrt edit lacks %q", line)
		}
	}
	if strings.Contains(region, "go_mod_edit_module") || strings.Contains(region, "go_mod_fork") {
		t.Error("openwrt is a leaf: nothing imports it, so its module path stays unversioned")
	}

	state, err := os.ReadFile(filepath.Join(rolloutRoot(t), "release-state.py"))
	if err != nil {
		t.Fatal(err)
	}
	tagged := regexp.MustCompile(`(?s)TAGGED_COMPONENTS = \((.*?)\)`).FindSubmatch(state)
	if tagged == nil || !strings.Contains(string(tagged[1]), `"openwrt"`) {
		t.Fatal("release-state.py TAGGED_COMPONENTS lacks openwrt, so a seal or resume does not check its tag")
	}
}

// writeProxyModule writes one module version into a file:// GOPROXY.
func writeProxyModule(t *testing.T, proxy, module, version string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(proxy, module, "@v")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"list":            version + "\n",
		version + ".info": `{"Version":"` + version + `","Time":"2026-01-01T00:00:00Z"}` + "\n",
		version + ".mod":  files["go.mod"],
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	zipFile, err := os.Create(filepath.Join(dir, version+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(zipFile)
	for name, contents := range files {
		writer, err := archive.Create(module + "@" + version + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipFile.Close(); err != nil {
		t.Fatal(err)
	}
}

// The release edit of openwrt, run on a toy of the build workspace: sibling
// checkouts on main beside a module proxy that serves the release's tagged
// modules. After the edit the program builds from the tagged modules alone,
// except connect's sctp, which every release module takes from the sibling.
func TestOpenWrtReleaseEditBuildsAgainstTheTaggedModules(t *testing.T) {
	outer := t.TempDir()
	proxy := filepath.Join(outer, "goproxy")
	version := "v" + openwrtTestVersion
	release := func(name string) string { return "github.com/urnetwork/" + name + "/v2026" }
	writeProxyModule(t, proxy, release("glog"), version, map[string]string{
		"go.mod":  "module " + release("glog") + "\n\ngo 1.26.7\n",
		"glog.go": "package glog\n\nconst Source = \"glog release\"\n",
	})
	writeProxyModule(t, proxy, release("connect"), version, map[string]string{
		"go.mod": "module " + release("connect") + "\n\ngo 1.26.7\n\nrequire (\n\tgithub.com/pion/sctp v1.12.2\n\t" + release("glog") + " " + version + "\n)\n",
		"connect.go": "package connect\n\nimport (\n\t\"github.com/pion/sctp\"\n\t\"" + release("glog") + "\"\n)\n\n" +
			"const Source = \"connect release, \" + glog.Source + \", \" + sctp.Source\n",
	})
	writeProxyModule(t, proxy, release("sdk"), version, map[string]string{
		"go.mod": "module " + release("sdk") + "\n\ngo 1.26.7\n\nrequire " + release("connect") + " " + version + "\n",
		"sdk.go": "package sdk\n\nimport \"" + release("connect") + "\"\n\nconst Source = \"sdk release on \" + connect.Source\n",
	})
	for _, name := range []string{"quic-go", "goidenticons"} {
		writeProxyModule(t, proxy, release(name), version, map[string]string{
			"go.mod": "module " + release(name) + "\n\ngo 1.26.7\n",
			"doc.go": "package unused\n",
		})
	}
	writeFixtureFiles(t, outer, map[string]string{
		// the siblings on main, which a release build must not use
		"connect/go.mod":       "module github.com/urnetwork/connect\n\ngo 1.26.7\n",
		"connect/connect.go":   "package connect\n\nconst Source = \"connect sibling\"\n",
		"connect/sctp/go.mod":  "module github.com/pion/sctp\n\ngo 1.26.7\n",
		"connect/sctp/sctp.go": "package sctp\n\nconst Source = \"sctp sibling\"\n",
		"sdk/go.mod":           "module github.com/urnetwork/sdk\n\ngo 1.26.7\n",
		"sdk/sdk.go":           "package sdk\n\nconst Source = \"sdk sibling\"\n",
		"glog/go.mod":          "module github.com/urnetwork/glog\n\ngo 1.26.7\n",
		"glog/glog.go":         "package glog\n\nconst Source = \"glog sibling\"\n",
		"quic-go/go.mod":       "module github.com/urnetwork/quic-go\n\ngo 1.26.7\n",
		"goidenticons/go.mod":  "module github.com/urnetwork/goidenticons\n\ngo 1.26.7\n",
		"openwrt/router/router.go": "package router\n\nimport (\n\t\"github.com/urnetwork/connect\"\n\t\"github.com/urnetwork/sdk\"\n)\n\n" +
			"func Source() string { return sdk.Source + \" | \" + connect.Source }\n",
		"openwrt/cmd/urnetwork/main.go": "package main\n\nimport (\n\t\"fmt\"\n\n\t\"github.com/urnetwork/openwrt/router\"\n)\n\n" +
			"func main() { fmt.Println(router.Source()) }\n",
		"openwrt/go.mod": `module github.com/urnetwork/openwrt

go 1.26.7

require (
	github.com/urnetwork/connect v0.0.0
	github.com/urnetwork/sdk v0.0.0
)

require (
	github.com/pion/sctp v1.12.2 // indirect
	github.com/urnetwork/glog v0.0.0 // indirect
	github.com/urnetwork/goidenticons v0.0.0 // indirect
	github.com/urnetwork/quic-go v0.0.0 // indirect
)

replace github.com/urnetwork/sdk => ../sdk

replace github.com/urnetwork/connect => ../connect

replace github.com/pion/sctp => ../connect/sctp

replace github.com/urnetwork/glog => ../glog

replace github.com/urnetwork/quic-go => ../quic-go

replace github.com/urnetwork/goidenticons => ../goidenticons

replace gvisor.dev/gvisor => ../gvisor
`,
	})

	harness := `
set -eu
GO_MOD_SUFFIX=/v2026
EXTERNAL_WARP_VERSION=` + openwrtTestVersion + `
GVISOR_GO_VERSION=v0.0.0-20261206164923-0e19706f06fb
BUILD_SED="$1"
BUILD_HOME="$2"
eval "$3"
eval "$4"
cd "$BUILD_HOME/openwrt"
go build -trimpath -o "$BUILD_HOME/urnetwork" ./cmd/urnetwork
"$BUILD_HOME/urnetwork"
`
	command := exec.Command("zsh", "-c", harness, "openwrt-release-edit-test",
		buildSed(t),
		outer,
		componentFunctions(t, "go_mod_edit_require", "go_mod_edit_gvisor", "go_mod_drop_require", "go_edit_require", "go_edit_require_subpackages"),
		componentRegion(t, "(cd $BUILD_HOME/openwrt &&\n    go_mod_edit_gvisor", "\nerror_trap 'openwrt edit'"),
	)
	command.Env = environmentWith(
		"GOPROXY=file://"+filepath.ToSlash(proxy),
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
		t.Fatalf("openwrt does not build after its release edit: %v\n%s", err, output)
	}
	want := "sdk release on connect release, glog release, sctp sibling | connect release, glog release, sctp sibling"
	if got := strings.TrimSpace(string(output)); !strings.HasSuffix(got, want) {
		t.Fatalf("openwrt built from %q, want %q", got, want)
	}

	goMod := readFixtureFile(t, filepath.Join(outer, "openwrt", "go.mod"))
	for _, directive := range []string{
		"module github.com/urnetwork/openwrt\n",
		release("sdk") + " " + version,
		release("connect") + " " + version,
		"replace github.com/pion/sctp => ../connect/sctp",
		"replace gvisor.dev/gvisor => github.com/urnetwork/gvisor v0.0.0-20261206164923-0e19706f06fb",
	} {
		if !strings.Contains(goMod, directive) {
			t.Errorf("released openwrt go.mod lacks %q:\n%s", directive, goMod)
		}
	}
	for _, retired := range []string{"=> ../sdk", "=> ../connect\n", "=> ../glog", "=> ../quic-go", "=> ../goidenticons", "=> ../gvisor", " v0.0.0\n", " v0.0.0 // indirect"} {
		if strings.Contains(goMod, retired) {
			t.Errorf("released openwrt go.mod keeps %q:\n%s", retired, goMod)
		}
	}
	router := readFixtureFile(t, filepath.Join(outer, "openwrt", "router", "router.go"))
	for _, path := range []string{`"` + release("connect") + `"`, `"` + release("sdk") + `"`} {
		if !strings.Contains(router, path) {
			t.Errorf("router.go does not import %s:\n%s", path, router)
		}
	}
}

// The stage between the draft and the release: build-release.sh's files are
// bundled and link checked, then only the bundle goes through
// github_release_upload. A failed build stops the release with its own exit
// status, before any upload.
func TestRunPublishesOpenWrtPackagesBeforeTheRelease(t *testing.T) {
	script := readRunScript(t)
	draft := uniqueIndex(t, script, "\ngithub_create_draft_release\n")
	start := uniqueIndex(t, script, "openwrt_out=\"$BUILD_HOME/openwrt/build/release\"\n")
	published := uniqueIndex(t, script, "\ngithub_create_release\n")
	if !(draft < start && start < published) {
		t.Fatalf("openwrt stage at %d is not between the draft (%d) and the release (%d)", start, draft, published)
	}
	stage := componentRegion(t, "openwrt_out=\"$BUILD_HOME/openwrt/build/release\"\n", "\nbuilder_message \"openwrt ")

	harness := `
BUILD_HOME="$1"
EXTERNAL_WARP_VERSION=` + openwrtTestVersion + `
events="$BUILD_HOME/events"
builder_message () { print -r -- "message: $1" >> "$events" }
release_build () { print -r -- "release_build $*" >> "$events"; return 0 }
release_complete () { print -r -- "release_complete $*" >> "$events" }
go_link_check () { print -r -- "go_link_check $*" >> "$events" }
github_release_upload () { print -r -- "upload $1 ${2:t}" >> "$events" }
eval "$2"
eval "$3"
eval "$4"
print -r -- "stage finished" >> "$events"
`
	run := func(buildScript string) (int, string, string) {
		t.Helper()
		home := t.TempDir()
		writeFixtureFiles(t, home, map[string]string{"openwrt/scripts/build-release.sh": buildScript})
		if err := os.Chmod(filepath.Join(home, "openwrt", "scripts", "build-release.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		command := exec.Command("zsh", "-f", "-c", harness, "openwrt-stage-test", home,
			runFunction(t, "error_trap"), runFunction(t, "require_build_artifacts"), stage)
		output, err := command.CombinedOutput()
		code := 0
		if exitError, ok := err.(*exec.ExitError); ok {
			code = exitError.ExitCode()
		} else if err != nil {
			t.Fatalf("stage harness: %v\n%s", err, output)
		}
		events, _ := os.ReadFile(filepath.Join(home, "events"))
		return code, string(events), home
	}

	code, events, home := run(`#!/bin/sh
set -eu
[ "$VERSION" = "` + openwrtTestVersion + `" ] || exit 9
mkdir -p "$OUT_DIR/bin/linux/arm64"
for f in bin/linux/arm64/urnetwork urnetwork-openwrt-${VERSION}-linux-arm64.tar.gz urnetwork_${VERSION}_aarch64_generic.apk urnetwork_${VERSION}_aarch64_generic.ipk; do
  echo "$f" > "$OUT_DIR/$f"
done
`)
	if code != 0 {
		t.Fatalf("openwrt stage exited %d:\n%s", code, events)
	}
	out := filepath.Join(home, "openwrt", "build", "release")
	bundle := "urnetwork-openwrt-" + openwrtTestVersion + "-packages.tar.gz"
	want := strings.Join([]string{
		"release_build openwrt " + out,
		"release_complete openwrt " + out,
		"go_link_check " + out + "/bin",
		"upload " + bundle + " " + bundle,
		"stage finished",
	}, "\n") + "\n"
	if events != want {
		t.Fatalf("openwrt stage events:\n%s\nwant:\n%s", events, want)
	}
	members, err := exec.Command("tar", "-tzf", filepath.Join(out, bundle)).CombinedOutput()
	if err != nil {
		t.Fatalf("list OpenWrt bundle: %v\n%s", err, members)
	}
	wantMembers := "urnetwork-openwrt-" + openwrtTestVersion + "-linux-arm64.tar.gz\n" +
		"urnetwork_" + openwrtTestVersion + "_aarch64_generic.apk\n" +
		"urnetwork_" + openwrtTestVersion + "_aarch64_generic.ipk\n"
	if string(members) != wantMembers {
		t.Fatalf("OpenWrt bundle members:\n%s\nwant:\n%s", members, wantMembers)
	}

	code, events, _ = run("#!/bin/sh\necho 'synthetic build failure' >&2\nexit 3\n")
	if code != 3 {
		t.Fatalf("a failed openwrt build exited %d, want 3:\n%s", code, events)
	}
	if strings.Contains(events, "upload ") || strings.Contains(events, "stage finished") || !strings.Contains(events, "message: error(3): build openwrt packages") {
		t.Fatalf("a failed openwrt build went on:\n%s", events)
	}
}
