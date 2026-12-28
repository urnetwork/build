// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The fake modules a go link fixture can import, by module path: glog at its
// unversioned path and at two major version paths, each registering glog's
// log_dir flag in its init as github.com/urnetwork/glog does, and a third
// party module at two major version paths.
var goLinkFixtureModules = []struct {
	path      string
	directory string
	version   string
	glog      bool
}{
	{path: "github.com/urnetwork/glog", directory: "glog", version: "v1.2.9", glog: true},
	{path: "github.com/urnetwork/glog/v2025", directory: "glog-v2025", version: "v2025.12.1", glog: true},
	{path: "github.com/urnetwork/glog/v2026", directory: "glog-v2026", version: "v2026.12.6", glog: true},
	{path: "example.com/lib", directory: "lib", version: "v1.0.0"},
	{path: "example.com/lib/v2", directory: "lib-v2", version: "v2.0.0"},
}

// buildGoLinkFixture builds a small Go program that imports, and so links, the
// named fake modules, each replaced by a local directory. target is "host"
// (a host executable), "linux/arm64" (built like libgojni.so's arm64-v8a ABI,
// without cgo, as the F-Droid tests do), "js/wasm", or "c-archive" (a host
// c-archive, as gomobile builds the apple frameworks).
func buildGoLinkFixture(t *testing.T, importPaths []string, target string) []byte {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{}
	require := []string{}
	replace := []string{}
	for _, importPath := range importPaths {
		found := false
		for _, module := range goLinkFixtureModules {
			if module.path != importPath {
				continue
			}
			found = true
			packageName := "glog"
			if !module.glog {
				packageName = "lib"
			}
			source := "package " + packageName + "\n\n"
			if module.glog {
				source += "import \"flag\"\n\n// registered in init, as glog registers its flags\nvar logDir = flag.String(\"log_dir\", \"\", \"log directory\")\n\n"
			}
			source += "func Name() string { return \"" + module.path + "\" }\n"
			files[filepath.Join(module.directory, "go.mod")] = "module " + module.path + "\n\ngo 1.22\n"
			files[filepath.Join(module.directory, packageName+".go")] = source
			require = append(require, "\t"+module.path+" "+module.version+"\n")
			replace = append(replace, "replace "+module.path+" => ../"+module.directory+"\n")
		}
		if !found {
			t.Fatalf("no fake module %s", importPath)
		}
	}
	imports := []string{}
	names := []string{}
	for i, importPath := range importPaths {
		imports = append(imports, fmt.Sprintf("\tm%d %q\n", i, importPath))
		names = append(names, fmt.Sprintf("m%d.Name()", i))
	}
	files[filepath.Join("program", "go.mod")] = "module example.com/program\n\ngo 1.22\n\nrequire (\n" + strings.Join(require, "") + ")\n\n" + strings.Join(replace, "")
	files[filepath.Join("program", "main.go")] = "package main\n\nimport (\n" + strings.Join(imports, "") + ")\n\nfunc main() {\n\tprintln(" + strings.Join(names, ", ") + ")\n}\n"
	// a binding exports to c; cgo builds only
	files[filepath.Join("program", "export.go")] = "package main\n\nimport \"C\"\n\n//export Loaded\nfunc Loaded() int { return 1 }\n"
	writeFixtureFiles(t, root, files)

	output := filepath.Join(root, "program.out")
	arguments := []string{"build", "-trimpath", "-o", output, "."}
	environment := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOTOOLCHAIN=local")
	switch target {
	case "host":
		environment = append(environment, "CGO_ENABLED=0")
	case "linux/arm64":
		environment = append(environment, "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	case "js/wasm":
		environment = append(environment, "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
	case "c-archive":
		out, err := exec.Command("go", "env", "CC").Output()
		if err != nil {
			t.Fatal(err)
		}
		compiler := strings.Fields(string(out))
		if len(compiler) == 0 {
			compiler = []string{"cc"}
		}
		if _, err := exec.LookPath(compiler[0]); err != nil {
			t.Skipf("no C compiler for a c-archive: %v", err)
		}
		environment = append(environment, "CGO_ENABLED=1")
		arguments = []string{"build", "-trimpath", "-buildmode=c-archive", "-o", output, "."}
	default:
		t.Fatalf("unknown fixture target %s", target)
	}
	command := exec.Command("go", arguments...)
	command.Dir = filepath.Join(root, "program")
	command.Env = environment
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build go link fixture %v for %s: %v\n%s", importPaths, target, err, out)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// runGoLinkCheck runs run.sh's go_link_check, which runs this repository's
// all/golinkcheck, in directory with the given artifact arguments.
func runGoLinkCheck(t *testing.T, directory string, artifactPaths ...string) (string, error) {
	t.Helper()
	harness := `
set -u
BUILD_HOME="$1"
eval "$2"
shift 2
go_link_check "$@"
`
	arguments := append([]string{"-c", harness, "go-link-check-test", filepath.Dir(rolloutRoot(t)), runFunction(t, "go_link_check")}, artifactPaths...)
	command := exec.Command("zsh", arguments...)
	command.Dir = directory
	// a caller's GOFLAGS and GOWORK would break the check's own build; it clears both
	command.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-no-such-flag", "GOWORK="+filepath.Join(directory, "missing", "go.work"))
	output, err := command.CombinedOutput()
	return string(output), err
}

func writeGoLinkFile(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// From 2026.12.5 on, libgojni.so linked the module proxy's
// github.com/urnetwork/glog beside the release's github.com/urnetwork/glog/v2026,
// and the second glog's flag registration panicked as the library loaded. The
// check refuses such a program however it ships: the library itself, inside an
// aar (jni/<abi>) or an apk (lib/<abi>), or in a directory.
func TestGoLinkCheckRefusesTwoGlogModules(t *testing.T) {
	twoGlogs := []string{"github.com/urnetwork/glog", "github.com/urnetwork/glog/v2026"}

	// the fixture fails the way the release did
	program := writeGoLinkFile(t, filepath.Join(t.TempDir(), "program"), buildGoLinkFixture(t, twoGlogs, "host"))
	if err := os.Chmod(program, 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(program).CombinedOutput(); err == nil || !strings.Contains(string(output), "flag redefined: log_dir") {
		t.Fatalf("a program linking both glogs should panic at init with flag redefined: log_dir, got %v:\n%s", err, output)
	}

	library := buildGoLinkFixture(t, twoGlogs, "linux/arm64")
	root := t.TempDir()
	aar := filepath.Join(root, "URnetworkSdk.aar")
	writeFdroidTestApk(t, aar, map[string][]byte{
		"classes.jar":                 []byte("jar"),
		"jni/arm64-v8a/libgojni.so":   library,
		"jni/armeabi-v7a/libgojni.so": library,
	})
	apk := filepath.Join(root, "apk", "release", "app-play-universal-release.apk")
	if err := os.MkdirAll(filepath.Dir(apk), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFdroidTestApk(t, apk, map[string][]byte{
		"classes.dex":               []byte("dex"),
		"lib/arm64-v8a/libgojni.so": library,
	})
	bare := writeGoLinkFile(t, filepath.Join(root, "linux", "arm64", "libgojni.so"), library)

	for _, artifactPath := range []string{aar, filepath.Join(root, "apk"), bare, program} {
		output, err := runGoLinkCheck(t, root, artifactPath)
		if err == nil {
			t.Errorf("%s: the check passed a program that links two glogs:\n%s", artifactPath, output)
			continue
		}
		for _, want := range []string{"github.com/urnetwork/glog v1.2.9", "github.com/urnetwork/glog/v2026 v2026.12.6", "links one module at 2 paths"} {
			if !strings.Contains(output, want) {
				t.Errorf("%s: the refusal does not name %q:\n%s", artifactPath, want, output)
			}
		}
	}

	// one bad ABI fails the aar even beside a good one
	good := buildGoLinkFixture(t, []string{"github.com/urnetwork/glog/v2026"}, "linux/arm64")
	mixed := filepath.Join(root, "mixed.aar")
	writeFdroidTestApk(t, mixed, map[string][]byte{
		"jni/arm64-v8a/libgojni.so": good,
		"jni/x86_64/libgojni.so":    library,
	})
	output, err := runGoLinkCheck(t, root, mixed)
	if err == nil || !strings.Contains(output, "mixed.aar!jni/x86_64/libgojni.so links one module at 2 paths") {
		t.Errorf("an aar with one bad ABI passed, or the refusal does not name the ABI: %v\n%s", err, output)
	}
}

// A program that links each URnetwork module once passes, and every program
// found is reported. Relative arguments name files in the caller's directory,
// although the check runs its program from all/.
func TestGoLinkCheckAcceptsOneGlogModule(t *testing.T) {
	library := buildGoLinkFixture(t, []string{"github.com/urnetwork/glog/v2026"}, "linux/arm64")
	root := t.TempDir()
	writeFdroidTestApk(t, filepath.Join(root, "URnetworkSdk.aar"), map[string][]byte{
		"classes.jar":                 []byte("jar"),
		"jni/arm64-v8a/libgojni.so":   library,
		"jni/armeabi-v7a/libgojni.so": library,
		"jni/x86_64/libgojni.so":      library,
	})
	writeGoLinkFile(t, filepath.Join(root, "linux", "arm64", "libURnetworkSdk.so"), library)
	writeGoLinkFile(t, filepath.Join(root, "linux", "arm64", "urnetwork_sdk.h"), []byte("/* header */\n"))

	output, err := runGoLinkCheck(t, root, "URnetworkSdk.aar", "linux")
	if err != nil {
		t.Fatalf("the check refused a program that links one glog: %v\n%s", err, output)
	}
	if got := strings.Count(output, "each URnetwork module linked once"); got != 4 {
		t.Errorf("reported programs = %d, want the 3 ABIs and the linux library:\n%s", got, output)
	}
}

// Two different major version paths of one module are two copies as well.
func TestGoLinkCheckRefusesTwoMajorVersionPaths(t *testing.T) {
	root := t.TempDir()
	program := writeGoLinkFile(t, filepath.Join(root, "program"), buildGoLinkFixture(t, []string{"github.com/urnetwork/glog/v2025", "github.com/urnetwork/glog/v2026"}, "linux/arm64"))
	output, err := runGoLinkCheck(t, root, program)
	if err == nil || !strings.Contains(output, "github.com/urnetwork/glog/v2025 v2025.12.1") || !strings.Contains(output, "github.com/urnetwork/glog/v2026 v2026.12.6") {
		t.Fatalf("the check passed glog at /v2025 and /v2026, or does not name both: %v\n%s", err, output)
	}
}

// Go allows one module at two major versions, and third party modules do
// that (yaml.v2 and yaml.v3, jwt/v4 and jwt/v5). Only URnetwork modules,
// which the release renames, are held to one path.
func TestGoLinkCheckAllowsThirdPartyMajorVersions(t *testing.T) {
	root := t.TempDir()
	program := writeGoLinkFile(t, filepath.Join(root, "program"), buildGoLinkFixture(t, []string{"github.com/urnetwork/glog/v2026", "example.com/lib", "example.com/lib/v2"}, "linux/arm64"))
	if output, err := runGoLinkCheck(t, root, program); err != nil {
		t.Fatalf("the check refused a third party module at two major versions: %v\n%s", err, output)
	}
}

// gomobile builds the apple frameworks as c-archives, whose module info `go
// version -m` cannot read. The check reads it from the raw bytes, through an
// xcframework's directories.
func TestGoLinkCheckReadsCArchives(t *testing.T) {
	root := t.TempDir()
	framework := filepath.Join(root, "URnetworkSdk.xcframework")
	writeGoLinkFile(t, filepath.Join(framework, "ios-arm64", "URnetworkSdk.framework", "URnetworkSdk"), buildGoLinkFixture(t, []string{"github.com/urnetwork/glog", "github.com/urnetwork/glog/v2026"}, "c-archive"))
	writeGoLinkFile(t, filepath.Join(framework, "Info.plist"), []byte("<plist/>\n"))
	output, err := runGoLinkCheck(t, root, framework)
	if err == nil || !strings.Contains(output, "URnetworkSdk.framework/URnetworkSdk links one module at 2 paths") {
		t.Fatalf("the check passed a c-archive that links two glogs: %v\n%s", err, output)
	}

	good := filepath.Join(root, "Good.xcframework")
	writeGoLinkFile(t, filepath.Join(good, "ios-arm64", "URnetworkSdk.framework", "URnetworkSdk"), buildGoLinkFixture(t, []string{"github.com/urnetwork/glog/v2026"}, "c-archive"))
	if output, err := runGoLinkCheck(t, root, good); err != nil {
		t.Fatalf("the check refused a c-archive that links one glog: %v\n%s", err, output)
	}
}

// The js sdk's wasm, which the extension loads and npm publishes, is a Go
// program `go version -m` cannot read either.
func TestGoLinkCheckReadsWasm(t *testing.T) {
	root := t.TempDir()
	bad := writeGoLinkFile(t, filepath.Join(root, "bad", "sdk.wasm"), buildGoLinkFixture(t, []string{"github.com/urnetwork/glog", "github.com/urnetwork/glog/v2026"}, "js/wasm"))
	output, err := runGoLinkCheck(t, root, filepath.Dir(bad))
	if err == nil || !strings.Contains(output, "sdk.wasm links one module at 2 paths") {
		t.Fatalf("the check passed a wasm that links two glogs: %v\n%s", err, output)
	}
	good := writeGoLinkFile(t, filepath.Join(root, "good", "sdk.wasm"), buildGoLinkFixture(t, []string{"github.com/urnetwork/glog/v2026"}, "js/wasm"))
	if output, err := runGoLinkCheck(t, root, filepath.Dir(good)); err != nil {
		t.Fatalf("the check refused a wasm that links one glog: %v\n%s", err, output)
	}
}

// An argument without a Go program fails, so a moved artifact, a wrong path
// or a format the check cannot read never passes as checked.
func TestGoLinkCheckRefusesArtifactsWithoutGoPrograms(t *testing.T) {
	root := t.TempDir()
	noLibrary := filepath.Join(root, "no-library.aar")
	writeFdroidTestApk(t, noLibrary, map[string][]byte{"classes.jar": []byte("jar")})
	text := writeGoLinkFile(t, filepath.Join(root, "notes.txt"), []byte("github.com/urnetwork/glog\n"))
	empty := filepath.Join(root, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	good := writeGoLinkFile(t, filepath.Join(root, "good"), buildGoLinkFixture(t, []string{"github.com/urnetwork/glog/v2026"}, "linux/arm64"))
	for _, artifactPaths := range [][]string{
		{noLibrary},
		{text},
		{empty},
		{filepath.Join(root, "missing.aar")},
		{good, filepath.Join(root, "missing.aar")},
		{},
	} {
		if output, err := runGoLinkCheck(t, root, artifactPaths...); err == nil {
			t.Errorf("%v: the check passed without a Go program to check:\n%s", artifactPaths, output)
		}
	}
}

// Every Go artifact the release publishes is checked right after its stage
// (built or retained), and a refusal stops the run before the artifact is
// uploaded, published, packaged or deployed.
func TestRunChecksGoLinksBeforePublishing(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(runData)
	checks := []struct {
		after  string
		check  string
		before []string
	}{
		{
			// npm publishes the wasm during source preparation, before any stage
			after: "make package check-package &&\n",
			check: "    go_link_check \"$BUILD_HOME/sdk/js/wasm\" &&\n    make publish)\nerror_trap 'js-sdk publish'\n",
		},
		{
			after: "release_complete sdk \"$BUILD_HOME/sdk/build/android\"",
			check: "go_link_check \"$BUILD_HOME/sdk/build/android/URnetworkSdk.aar\" \\\n" +
				"    \"$BUILD_HOME/sdk/build/apple/URnetworkSdk.xcframework\" \\\n" +
				"    \"$BUILD_HOME/sdk/build/apple/URnetworkExtensionSdk.xcframework\" \\\n" +
				"    \"$BUILD_HOME/sdk/build/apple/URnetworkFillSdk.xcframework\" \\\n" +
				"    \"$BUILD_HOME/sdk/js/wasm\" \\\n" +
				"    \"$BUILD_HOME/sdk/cgo/build/linux\"\nerror_trap 'sdk Go module link check'\n",
			before: []string{"sdk_package_stage mobile", "github_release_upload \"URnetworkSdk-${EXTERNAL_WARP_VERSION}.aar\"", "github_release_upload \"URnetworkSdk-${EXTERNAL_WARP_VERSION}.xcframework.zip\"", "release_build extension", "release_build ios "},
		},
		{
			after:  "error_trap 'build provider (sn miner)'\n",
			check:  "go_link_check \"$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/miner/build\"\nerror_trap 'provider (sn miner) Go module link check'\n",
			before: []string{"github_release_upload \"urnetwork-provider-", "$BUILD_HOME/all/cli-packages.zsh"},
		},
		{
			after:  "error_trap 'build validator'\n",
			check:  "go_link_check \"$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/validator/build\"\nerror_trap 'validator Go module link check'\n",
			before: []string{"github_release_upload \"urnetwork-validator-"},
		},
		{
			after:  "error_trap 'build snclaim'\n",
			check:  "go_link_check \"$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/snclaim/build\"\nerror_trap 'snclaim Go module link check'\n",
			before: []string{"github_release_upload \"urnetwork-snclaim-"},
		},
		{
			after:  "release_complete bringyourctl ",
			check:  "fi\ngo_link_check \"$BUILD_HOME/server${GO_MOD_SUFFIX}/bringyourctl/build\"\nerror_trap 'bringyourctl Go module link check'\n",
			before: []string{"MAIN_BRINGYOURCTL_DIR="},
		},
		{
			after:  "release_complete sidecarctl ",
			check:  "fi\ngo_link_check \"$BUILD_HOME/server${GO_MOD_SUFFIX}/sidecarctl/build\"\nerror_trap 'sidecarctl Go module link check'\n",
			before: []string{"release_build proxy-socks "},
		},
		{
			after:  "error_trap \"retained proxy socks $proxy_socks_arch softfloat\"\n",
			check:  "go_link_check \"$BUILD_HOME/proxy${GO_MOD_SUFFIX}/socks/build\"\nerror_trap 'proxy socks Go module link check'\n",
			before: []string{"github_release_upload \"urnetwork-proxy-socks-"},
		},
		{
			// the OpenWrt binaries the packages hold, built or retained
			after:  "release_complete openwrt ",
			check:  "fi\ngo_link_check \"$openwrt_out/bin\"\nerror_trap 'openwrt Go module link check'\n",
			before: []string{"github_release_upload \"${openwrt_bundle:t}\" \"$openwrt_bundle\""},
		},
		{
			after:  "error_trap 'retained required windows artifacts'\n",
			check:  "go_link_check \"$BUILD_HOME/sdk/cgo/build/URnetworkSdkWindows.zip\"\nerror_trap 'windows Go module link check'\n",
			before: []string{"github_release_upload \"URnetworkSdkWindows-", "github_release_upload \"$(basename \"$msi\")\""},
		},
		{
			after:  "release_complete linux ",
			check:  "go_link_check \"$BUILD_HOME/sdk/cgo/build/linux\" \"$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip\"\nerror_trap 'linux Go module link check'\n",
			before: []string{"github_release_upload \"URnetworkSdkLinux-", "sdk_package_stage desktop", "release_build flatpak "},
		},
		{
			after: "release_complete android ",
			check: "go_link_check \"$BUILD_HOME/android/app/app/build/outputs/apk/play\" \\\n" +
				"    \"$BUILD_HOME/android/app/app/build/outputs/apk/solana_dapp\" \\\n" +
				"    \"$BUILD_HOME/android/app/app/build/outputs/bundle/playRelease\"\nerror_trap 'android Go module link check'\n",
			before: []string{"\"com.bringyour.network-${EXTERNAL_WARP_VERSION}-play-release.apk\"", "\"com.bringyour.network-${EXTERNAL_WARP_VERSION}-play-release.aab\"", "\"com.bringyour.network-${EXTERNAL_WARP_VERSION}-solana_dapp-release.apk\""},
		},
		{
			after:  "release_complete fdroid ",
			check:  "go_link_check \"$BUILD_HOME/android/app/app/build/outputs/apk/github/release\"\nerror_trap 'android github Go module link check'\n",
			before: []string{"\"com.bringyour.network-${EXTERNAL_WARP_VERSION}.apk\"", "if fdroid_build_path_check \\\n"},
		},
	}
	for _, c := range checks {
		if got := strings.Count(source, c.check); got != 1 {
			t.Errorf("run.sh has %d of the check, want 1:\n%s", got, c.check)
			continue
		}
		checkIndex := strings.Index(source, c.check)
		if afterIndex := strings.Index(source, c.after); afterIndex < 0 || checkIndex < afterIndex {
			t.Errorf("the check does not follow %q:\n%s", c.after, c.check)
		}
		for _, before := range c.before {
			if beforeIndex := strings.Index(source, before); beforeIndex < 0 || beforeIndex < checkIndex {
				t.Errorf("%q is not after the check:\n%s", before, c.check)
			}
		}
	}
	calls := regexp.MustCompile(`(?m)^\s*go_link_check "`).FindAllStringIndex(source, -1)
	if len(calls) != len(checks) {
		t.Errorf("run.sh calls go_link_check %d times, want the %d checked here", len(calls), len(checks))
	}
}
