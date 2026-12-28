// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// A release leg never links the sidecar's pending migration groups (DESIGN.md
// §19.7, D-OPS-6): only local and canary builds set the sidecar_pending tag. A
// binary built with it already panics at start outside local, canary and tests,
// but only once it starts; this holds the release at build time. It reads run.sh
// for the env a release builds under and for every Makefile it builds, and it
// dry-runs each server Makefile's warpctl targets under that env, so a Makefile
// that would set the tag on a main build fails here.

// The tag a release leg must never carry.
const sidecarPendingTag = "sidecar_pending"

// How long one dry run may take before the test calls it hung.
const releaseTagsDryRunTimeout = 2 * time.Minute

// The Makefiles run.sh builds with warpctl, in order, as run.sh names them.
var releaseMakefilePattern = regexp.MustCompile(`(?m)^[^#\n]*warpctl build \$BUILD_ENV "?([^" \n]+/Makefile)"?`)

// What a dry run of one Makefile's warpctl targets, all and warp_build_image,
// prints under the env, with every variable warpctl sets given a synthetic value.
func dryRunWarpTargets(t *testing.T, directory string, env string) string {
	t.Helper()
	output := []byte{}
	for _, target := range []string{"all", "warp_build_image"} {
		ctx, cancel := context.WithTimeout(context.Background(), releaseTagsDryRunTimeout)
		command := exec.CommandContext(ctx, "make", "-n", target)
		command.Dir = directory
		command.Env = append(slices.DeleteFunc(os.Environ(), func(variable string) bool {
			return strings.HasPrefix(variable, "WARP_") || strings.HasPrefix(variable, "GOFLAGS=")
		}),
			"WARP_ENV="+env,
			"WARP_SERVICE="+filepath.Base(directory),
			"WARP_VERSION=2026.11.8-0",
			"WARP_DOCKER_NAMESPACE=example",
			"WARP_DOCKER_IMAGE="+env+"-"+filepath.Base(directory),
			"WARP_DOCKER_VERSION=2026.11.8-0",
			"SOURCE_DATE_EPOCH=1700000000",
		)
		targetOutput, err := command.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("make -n %s in %s under WARP_ENV=%s: %s\n%s", target, directory, env, err, targetOutput)
		}
		output = append(output, targetOutput...)
	}
	return string(output)
}

// Whether a dry run's commands carry the tag.
func dryRunSetsSidecarPending(output string) bool {
	return strings.Contains(output, sidecarPendingTag)
}

// The server checkout the release builds: the build repo's submodule when it is
// checked out, else the monoroot's sibling checkout.
func releaseServerDirectory(t *testing.T) string {
	t.Helper()
	root := rolloutRoot(t)
	for _, candidate := range []string{filepath.Join(root, "..", "server"), filepath.Join(root, "..", "..", "server")} {
		if _, err := os.Stat(filepath.Join(candidate, "cli", "api", "Makefile")); err == nil {
			return candidate
		}
	}
	t.Skip("no server checkout as a submodule or beside this one")
	return ""
}

// run.sh builds its release under BUILD_ENV main and never names the tag, in a
// GOFLAGS or anywhere else.
func TestReleaseBuildsUnderMainWithoutThePendingTag(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	if strings.Contains(runSource, sidecarPendingTag) {
		t.Fatalf("run.sh names %s", sidecarPendingTag)
	}
	envs := regexp.MustCompile(`(?m)^[\t ]*(?:export[\t ]+)?BUILD_ENV=(\S*)`).FindAllStringSubmatch(runSource, -1)
	if len(envs) == 0 {
		t.Fatal("run.sh sets no BUILD_ENV")
	}
	for _, env := range envs {
		if strings.Trim(env[1], `"'`) != "main" {
			t.Errorf("run.sh builds under BUILD_ENV=%s", env[1])
		}
	}
}

// Every server Makefile run.sh builds keeps the tag off under main and every
// env but local and canary, and sets it under those two, which shows the dry run
// sees the tag where it is: its absence under main means something.
func TestEveryReleaseMakefileKeepsThePendingTagOffMain(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	serverDirectory := releaseServerDirectory(t)
	serverMakefiles := 0
	for _, match := range releaseMakefilePattern.FindAllStringSubmatch(string(runData), -1) {
		makefile := match[1]
		relative, isServer := strings.CutPrefix(makefile, "server${GO_MOD_SUFFIX}/")
		if !isServer {
			// another repo's Makefile builds no server binary, so it reads no pending group
			continue
		}
		serverMakefiles += 1
		directory := filepath.Dir(filepath.Join(serverDirectory, relative))
		for _, env := range []string{"main", "community", "beta", ""} {
			if output := dryRunWarpTargets(t, directory, env); dryRunSetsSidecarPending(output) {
				t.Errorf("%s sets %s under WARP_ENV=%q:\n%s", makefile, sidecarPendingTag, env, output)
			}
		}
		for _, env := range []string{"local", "canary"} {
			if output := dryRunWarpTargets(t, directory, env); !dryRunSetsSidecarPending(output) {
				t.Errorf("%s does not set %s under WARP_ENV=%s, so cli/sidecar-tags.mk is not in it", makefile, sidecarPendingTag, env)
			}
		}
	}
	if serverMakefiles < 6 {
		t.Fatalf("run.sh builds %d server Makefiles; the guard expected every one of api, taskworker, connect, mcp, gossip and proxy", serverMakefiles)
	}
}

// The guard itself: a Makefile that sets the tag unconditionally, or under main,
// is found.
func TestTheReleaseTagGuardFailsOnAMakefileThatSetsTheTag(t *testing.T) {
	for name, makefile := range map[string]string{
		"unconditional": "all:\n\tgo build -trimpath -tags sidecar_pending -o build/planted .\n\nwarp_build_image:\n\t@true\n",
		"under main":    "TAGS :=\nifeq ($(WARP_ENV),main)\nTAGS := -tags sidecar_pending\nendif\n\nall:\n\tgo build $(TAGS) -o build/planted .\n\nwarp_build_image:\n\t@true\n",
		"in the image":  "all:\n\t@true\n\nwarp_build_image:\n\tdocker buildx build --build-arg GOFLAGS=-tags=sidecar_pending .\n",
	} {
		directory := filepath.Join(t.TempDir(), "planted")
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "Makefile"), []byte(makefile), 0o600); err != nil {
			t.Fatal(err)
		}
		if !dryRunSetsSidecarPending(dryRunWarpTargets(t, directory, "main")) {
			t.Errorf("%s: the guard passed a Makefile that sets the tag on a main build", name)
		}
	}

	twin := "TAGS :=\nifneq ($(filter local canary,$(WARP_ENV)),)\nTAGS := -tags sidecar_pending\nendif\n\nall:\n\tgo build $(TAGS) -o build/planted .\n\nwarp_build_image:\n\t@true\n"
	directory := filepath.Join(t.TempDir(), "twin")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "Makefile"), []byte(twin), 0o600); err != nil {
		t.Fatal(err)
	}
	if dryRunSetsSidecarPending(dryRunWarpTargets(t, directory, "main")) {
		t.Error("the guard refused a Makefile that sets the tag only for local and canary")
	}
}

// Who may enroll devices is one line in the server's cli/api/enrollment.mk
// (sidecar DESIGN.md §7.4; owner decisions 45, 328 and 1300): with "open" the api
// is built with the tag sidecar_stage2, with "closed" without it. No other
// release program takes the tag, and run.sh has no say in it.

// The tag that opens enrollment to every network.
const sidecarEnrollmentTag = "sidecar_stage2"

// The api's own check of the programs it built, as both of its targets run it.
const enrollmentCheckCommand = "./check-enrollment.sh build/linux/arm64/api build/linux/amd64/api"

var enrollmentLinePattern = regexp.MustCompile(`(?m)^API_ENROLLMENT := (open|closed)$`)

// The tags of every go build that a dry run prints, one list for each build:
// go build takes its last -tags alone.
func dryRunBuildTags(output string) [][]string {
	builds := [][]string{}
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, "go build ") {
			continue
		}
		tags := []string{}
		fields := strings.Fields(line)
		for index, field := range fields {
			if field == "-tags" && index+1 < len(fields) {
				tags = strings.Split(fields[index+1], ",")
			}
		}
		builds = append(builds, tags)
	}
	return builds
}

// A copy of the api's Makefile, of what it includes and of its check, in a
// folder like the server's, with the enrollment line as given.
func plantApiMakefile(t *testing.T, serverDirectory string, line string) string {
	t.Helper()
	root := t.TempDir()
	directory := filepath.Join(root, "cli", "api")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sidecar-tags.mk", "api/Makefile", "api/enrollment.mk", "api/check-enrollment.sh"} {
		data, err := os.ReadFile(filepath.Join(serverDirectory, "cli", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if name == "api/enrollment.mk" {
			data = enrollmentLinePattern.ReplaceAll(data, []byte(line))
			if !strings.Contains(string(data), line) {
				t.Fatalf("%s holds no line that says open or closed", name)
			}
		}
		if err := os.WriteFile(filepath.Join(root, "cli", filepath.FromSlash(name)), data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

// The api's build carries sidecar_stage2 exactly when its line says open, and
// both of its targets check the programs.
func TestTheApiReleaseIsBuiltAsItsEnrollmentLineSays(t *testing.T) {
	serverDirectory := releaseServerDirectory(t)
	apiDirectory := filepath.Join(serverDirectory, "cli", "api")
	data, err := os.ReadFile(filepath.Join(apiDirectory, "enrollment.mk"))
	if err != nil {
		t.Fatal(err)
	}
	lines := enrollmentLinePattern.FindAllStringSubmatch(string(data), -1)
	if len(lines) != 1 {
		t.Fatalf("enrollment.mk holds %d lines that say open or closed, not one", len(lines))
	}
	for _, test := range []struct {
		directory string
		open      bool
	}{
		{apiDirectory, lines[0][1] == "open"},
		{plantApiMakefile(t, serverDirectory, "API_ENROLLMENT := open"), true},
		{plantApiMakefile(t, serverDirectory, "API_ENROLLMENT := closed"), false},
	} {
		for env, pending := range map[string]bool{"main": false, "community": false, "": false, "local": true, "canary": true} {
			output := dryRunWarpTargets(t, test.directory, env)
			builds := dryRunBuildTags(output)
			if len(builds) != 2 {
				t.Fatalf("under WARP_ENV=%q the api's Makefile builds %d programs, not 2:\n%s", env, len(builds), output)
			}
			for _, tags := range builds {
				if slices.Contains(tags, sidecarEnrollmentTag) != test.open || slices.Contains(tags, sidecarPendingTag) != pending {
					t.Errorf("open %t, WARP_ENV=%q: the api is built with the tags %v", test.open, env, tags)
				}
			}
			if checks := strings.Count(output, enrollmentCheckCommand); checks != 2 {
				t.Errorf("open %t, WARP_ENV=%q: the build and the image check the programs %d times, not once each", test.open, env, checks)
			}
		}
	}
	// a word that is neither builds nothing
	command := exec.Command("make", "-n", "all")
	command.Dir = plantApiMakefile(t, serverDirectory, "API_ENROLLMENT := opened")
	if output, err := command.CombinedOutput(); err == nil || strings.Contains(string(output), "go build") {
		t.Errorf("a line that says neither open nor closed builds:\n%s", output)
	}
}

// No other release program is built with sidecar_stage2, and run.sh names
// neither the tag nor the line.
func TestOnlyTheApiTakesTheEnrollmentTag(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{sidecarEnrollmentTag, "API_ENROLLMENT"} {
		if strings.Contains(string(runData), name) {
			t.Errorf("run.sh names %s; the line in the server's cli/api/enrollment.mk decides", name)
		}
	}
	serverDirectory := releaseServerDirectory(t)
	others := 0
	for _, match := range releaseMakefilePattern.FindAllStringSubmatch(string(runData), -1) {
		relative, isServer := strings.CutPrefix(match[1], "server${GO_MOD_SUFFIX}/")
		if !isServer || relative == "cli/api/Makefile" {
			continue
		}
		others += 1
		output := dryRunWarpTargets(t, filepath.Dir(filepath.Join(serverDirectory, relative)), "main")
		if strings.Contains(output, sidecarEnrollmentTag) {
			t.Errorf("%s names %s:\n%s", match[1], sidecarEnrollmentTag, output)
		}
	}
	if others < 5 {
		t.Fatalf("run.sh builds %d server Makefiles beside the api's; the guard expected taskworker, connect, mcp, gossip and proxy", others)
	}
}

// The api's check refuses a program that wasn't built as the line says,
// whichever way round, and one that can't say how it was built.
func TestTheEnrollmentCheckReadsTheBuiltProgram(t *testing.T) {
	serverDirectory := releaseServerDirectory(t)
	source := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":  "module example.com/planted\n\ngo 1.24\n",
		"main.go": "package main\n\nfunc main() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	build := func(tags string) string {
		program := filepath.Join(source, "program-"+tags)
		command := exec.Command("go", "build", "-trimpath", "-tags", tags, "-o", program, ".")
		command.Dir = source
		command.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("a program with the tags %q: %s\n%s", tags, err, output)
		}
		return program
	}
	check := func(line string, arguments ...string) (string, error) {
		command := exec.Command(filepath.Join(plantApiMakefile(t, serverDirectory, line), "check-enrollment.sh"), arguments...)
		output, err := command.CombinedOutput()
		return string(output), err
	}
	const open, closed = "API_ENROLLMENT := open", "API_ENROLLMENT := closed"
	for tags, isOpen := range map[string]bool{
		"":                               false,
		"sidecar_pending":                false,
		"sidecar_stage20":                false,
		"sidecar_stage2":                 true,
		"sidecar_pending,sidecar_stage2": true,
		"sidecar_stage2,sidecar_pending": true,
	} {
		program := build(tags)
		if output, err := check(open, program); (err == nil) != isOpen {
			t.Errorf("open, a program with the tags %q: %v\n%s", tags, err, output)
		}
		if output, err := check(closed, program); (err == nil) == isOpen {
			t.Errorf("closed, a program with the tags %q: %v\n%s", tags, err, output)
		}
	}
	for name, call := range map[string][]string{
		"the second program wrong": {open, filepath.Join(source, "program-sidecar_stage2"), filepath.Join(source, "program-")},
		"no program":               {closed},
		"no such program":          {closed, filepath.Join(source, "missing")},
		"not a program":            {closed, filepath.Join(source, "main.go")},
		"no line":                  {"# nothing", filepath.Join(source, "program-")},
	} {
		if output, err := check(call[0], call[1:]...); err == nil {
			t.Errorf("%s: the check passed\n%s", name, output)
		}
	}
}
