// SPDX-License-Identifier: MPL-2.0

// The signed list of model and computer providers that every app and ur carry in them: run.sh starts no release without
// it (compute_policy_preflight) and goes on with none that a device would refuse (compute_policy_check).

package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// run.sh's own sentence on what to do, and its two functions, over home, with call as the last command.
func runComputePolicyStep(t *testing.T, home string, call string, overrides ...string) (string, error) {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	step := regexp.MustCompile(`(?m)^compute_policy_step=".*"$`).FindString(string(source))
	functions := componentFunctions(t, "compute_policy_preflight", "compute_policy_check")
	if step == "" || !strings.Contains(functions, call) {
		t.Fatalf("run.sh has no %s, or no sentence for it", call)
	}
	command := exec.Command("zsh", "-c", `builder_message() { print -r -- "$1" }
eval "$1"
`+call, "policy", step+"\n"+functions)
	command.Env = environmentWith(append([]string{"BUILD_HOME=" + home}, overrides...)...)
	output, err := command.CombinedOutput()
	return string(output), err
}

// A release starts only with a list and its signature that sidecar's checkout has committed; what is missing is named,
// with the step that makes it.
func TestRunRefusesAReleaseWithoutTheSignedList(t *testing.T) {
	const directory, document = "attest_policy_release", "compute-policy.json"
	for _, test := range []struct {
		name string
		// what is committed, and then what is done to the checkout
		committed []string
		change    func(t *testing.T, folder string)
		want      string
	}{
		{name: "a signed list", committed: []string{document, document + ".sig"}},
		{name: "no list", want: directory + "/" + document + ", the signed list of providers that the apps carry, is missing or empty"},
		{name: "no signature", committed: []string{document}, want: document + ".sig, the signed list of providers that the apps carry, is missing or empty"},
		{name: "an empty list", committed: []string{document, document + ".sig"}, want: document + ", the signed list of providers that the apps carry, is missing or empty",
			change: func(t *testing.T, folder string) { copyTestContent(t, filepath.Join(folder, document), "") }},
		{name: "an empty signature", committed: []string{document, document + ".sig"}, want: document + ".sig, the signed list of providers that the apps carry, is missing or empty",
			change: func(t *testing.T, folder string) { copyTestContent(t, filepath.Join(folder, document+".sig"), "") }},
		{name: "a link in the list's place", committed: []string{document + ".sig"}, want: document + ", the signed list of providers that the apps carry, is missing or empty",
			change: func(t *testing.T, folder string) {
				if err := os.Symlink(document+".sig", filepath.Join(folder, document)); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a list that nobody committed", want: document + ", the signed list of providers that the apps carry, is not the one on sidecar's main",
			change: func(t *testing.T, folder string) {
				copyTestContent(t, filepath.Join(folder, document), "synthetic list")
				copyTestContent(t, filepath.Join(folder, document+".sig"), "synthetic signature")
			}},
		{name: "a signature changed since", committed: []string{document, document + ".sig"}, want: document + ".sig, the signed list of providers that the apps carry, is not the one on sidecar's main",
			change: func(t *testing.T, folder string) {
				copyTestContent(t, filepath.Join(folder, document+".sig"), "another signature")
			}},
	} {
		home := t.TempDir()
		sidecar := filepath.Join(home, "sidecar")
		folder := filepath.Join(sidecar, directory)
		// what a checkout has before any list is signed
		copyTestContent(t, filepath.Join(folder, "compute-policy_json"), "")
		copyTestContent(t, filepath.Join(folder, "compute-policy_json.sig"), "")
		for _, name := range test.committed {
			copyTestContent(t, filepath.Join(folder, name), "synthetic "+name)
		}
		runGit(t, sidecar, "init", "--quiet")
		runGit(t, sidecar, "add", "--all")
		runGit(t, sidecar, "-c", "user.name=release", "-c", "user.email=release@example.test", "commit", "--quiet", "-m", "Start")
		if test.change != nil {
			test.change(t, folder)
		}
		output, err := runComputePolicyStep(t, home, "compute_policy_preflight")
		if test.want == "" {
			if err != nil || output != "" {
				t.Errorf("%s: %v\n%s", test.name, err, output)
			}
			continue
		}
		if err == nil || !strings.Contains(output, test.want) || !strings.Contains(output, "go run . compute-policy run --apply") || strings.Count(output, "\n") != 1 {
			t.Errorf("%s: %v, want one line with %q and the step:\n%s", test.name, err, test.want, output)
		}
	}
}

// The list is held to the device's own check, by the release's server and sidecar and not by the environment's go settings.
func TestRunChecksTheSignedListAsADeviceDoes(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "server", "sidecarctl"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestScript(t, filepath.Join(bin, "go"), "#!/bin/sh\nprintf '%s|%s|%s|%s|%s\\n' \"$(basename \"$PWD\")\" \"$GOWORK\" \"$GOFLAGS\" \"$CGO_ENABLED\" \"$*\"\nexit \"$FIXTURE_STATUS\"\n")
	list := filepath.Join(home, "sidecar", "attest_policy_release", "compute-policy.json")
	asked := "sidecarctl|off||0|run -trimpath . compute policy verify " + list + "\n"
	for status, refused := range map[string]bool{"0": false, "1": true} {
		output, err := runComputePolicyStep(t, home, "compute_policy_check", "PATH="+bin+":"+os.Getenv("PATH"), "GOFLAGS=-mod=mod", "GOWORK=elsewhere", "FIXTURE_STATUS="+status)
		rest, found := strings.CutPrefix(output, asked)
		if !found || (err != nil) != refused || (rest != "") != refused || refused && !(strings.Contains(rest, "no device would take") && strings.Contains(rest, "go run . compute-policy run --apply")) {
			t.Errorf("the check that answers %s: %v\n%s", status, err, output)
		}
	}
}

// The list is asked for as soon as sidecar is here, and checked before a version is allocated.
func TestRunAsksForTheSignedListBeforeAnyWork(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source, last := string(data), -1
	for _, line := range []string{
		"error_trap 'pull sidecar'",
		"compute_policy_preflight\nerror_trap 'the signed list of providers: preflight'",
		"(cd $BUILD_HOME/server && git_main)",
		"compute_policy_check\nerror_trap 'the signed list of providers: check'",
		"warpctl stage version",
	} {
		at := strings.Index(source, "\n"+line)
		if at <= last {
			t.Errorf("%q stands at %d of run.sh, want it after %d", line, at, last)
		}
		last = at
	}
}
