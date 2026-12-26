package allbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const releaseHoldText = "26 December, the owner: this release goes out by hand"

// The one message of a run that the hold stopped before a step.
func requireHeld(t *testing.T, result rolloutResult, label string) {
	t.Helper()
	if result.exitCode != 75 {
		t.Fatalf("exit = %d, want 75; output=%s", result.exitCode, result.output)
	}
	held := messagesContaining(result, "the release is held by ")
	if len(held) != 1 || !strings.HasPrefix(held[0], "message\terror: "+label+" does not start: ") || !strings.Contains(held[0], releaseHoldText) {
		t.Fatalf("held messages %q; output=%s", held, result.output)
	}
}

// How many promotions of a run reached warpctl.
func promotions(result rolloutResult) int {
	count := 0
	for _, event := range result.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\t") && !strings.Contains(event, "--preflight") {
			count++
		}
	}
	return count
}

// The hold stops every class of promotion before warpctl, and a preflight, which changes nothing, still reads.
func TestReleaseHoldStopsEveryPromotion(t *testing.T) {
	result := runRollout(t, "FAKE_HOLD="+releaseHoldText)
	requireHeld(t, result, "main[100%] config-updater")
	if promotions(result) != 0 {
		t.Errorf("a held rollout deployed: %q", result.events)
	}
	for _, service := range []string{"config-updater", "grafana", "lb", "api", "evs", "compute", "feedback", "smtpedge", "searchsigner", "dnssigner-edge-a"} {
		result := runRollout(t, "FAKE_HOLD="+releaseHoldText, "DEPLOYS="+service+":100")
		requireHeld(t, result, "main[100%] "+service)
		if promotions(result) != 0 {
			t.Errorf("%s deployed under a hold: %q", service, result.events)
		}
	}
	if result := runRollout(t, "FAKE_HOLD="+releaseHoldText, "DEPLOYS=api:100:preflight:images"); result.exitCode != 0 {
		t.Errorf("the hold stopped a preflight: exit %d; output=%s", result.exitCode, result.output)
	}
}

// A hold that comes between two waves stops the next one before any of it deploys. The daily job's environment can't
// pass it: only the scripts that a person runs set the mark, after they load the check.
func TestReleaseHoldThatComesDuringARolloutStopsTheNextWave(t *testing.T) {
	result := runRollout(t, "FAKE_HOLD="+releaseHoldText, "FAKE_HOLD_AT=60", "RELEASE_BY_HAND=1")
	requireHeld(t, result, "main[50%] mmm")
	if !slices.Contains(result.events, deployEvent("proxy", 25, false)) {
		t.Errorf("the first wave did not finish: %q", result.events)
	}
	for _, event := range result.events {
		if strings.Contains(event, "--percent=50") {
			t.Errorf("the held wave deployed: %s", event)
		}
	}
}

// Connect's own waves call warpctl themselves, so they read the hold themselves. The script that a person runs to
// finish them goes on.
func TestReleaseHoldStopsConnectsWavesAndNotThePerson(t *testing.T) {
	result := runRollout(t, "FAKE_HOLD="+releaseHoldText, "FAKE_WARP_VERSION="+connectWavesVersion, "CONNECT_ONLY=1")
	if result.exitCode != 75 || promotions(result) != 0 || len(messagesContaining(result, "connect does not start: the release is held by ")) != 1 {
		t.Errorf("held connect: exit %d, events %q; output=%s", result.exitCode, result.events, result.output)
	}
	finished := runRollout(t, "FAKE_HOLD="+releaseHoldText, "FAKE_WARP_VERSION="+connectWavesVersion, "FINISH_CONNECT=1")
	if finished.exitCode != 0 || promotions(finished) == 0 {
		t.Errorf("finished by hand: exit %d, events %q; output=%s", finished.exitCode, finished.events, finished.output)
	}
}

// A release by hand under the hold: the named services in their order, in the four waves, through the same gates and
// with the same flags as in a release's own rollout, their class and image read before the first one changes.
func TestDeployByHandRollsTheNamedServicesInWaves(t *testing.T) {
	result := runRollout(t, "FAKE_HOLD="+releaseHoldText, "BY_HAND=taskworker api evs")
	if result.exitCode != 0 {
		t.Fatalf("exit %d; output=%s", result.exitCode, result.output)
	}
	deploys, preflights := []string{}, []string{}
	for index, event := range result.events {
		if !strings.HasPrefix(event, "warpctl\tdeploy\t") {
			continue
		}
		if strings.Contains(event, "--preflight") {
			preflights = append(preflights, strings.Split(event, "\t")[3])
			if len(deploys) != 0 {
				t.Errorf("a preflight after a deploy: %s", event)
			}
			continue
		}
		deploys = append(deploys, event)
		if !slices.Contains(result.events[:index], gateGrafanaEvent) {
			t.Errorf("deployed with no gate read: %s", event)
		}
	}
	want := []string{}
	for _, percent := range []int{25, 50, 75, 100} {
		for _, service := range []string{"taskworker", "api", "evs"} {
			want = append(want, deployEvent(service, percent, true))
		}
	}
	if !slices.Equal(deploys, want) {
		t.Errorf("deploys:\n%s\nwant:\n%s", strings.Join(deploys, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(preflights, []string{"taskworker", "api", "evs"}) {
		t.Errorf("preflights %q", preflights)
	}
	burns := 0
	for _, event := range result.events {
		if strings.HasPrefix(event, "check-burn\t") {
			burns++
			if event != "check-burn\t--service=evs" {
				t.Errorf("unexpected burn read: %s", event)
			}
		}
	}
	if burns != 4 {
		t.Errorf("evs's burn was read %d times, want 4", burns)
	}
}

// The steps of their own, and what stops a step before anything is deployed.
func TestDeployByHandSteps(t *testing.T) {
	for _, service := range []string{"grafana", "gossip", "smtpedge", "searchsigner", "dnssigner-edge-a", "config-updater"} {
		result := runRollout(t, "BY_HAND="+service)
		if result.exitCode != 0 || promotions(result) != 1 || !slices.Contains(result.events, deployEvent(service, 100, service == "grafana")) {
			t.Errorf("%s: exit %d, events %q; output=%s", service, result.exitCode, result.events, result.output)
		}
	}
	connect := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "BY_HAND=connect")
	if connect.exitCode != 0 || promotions(connect) == 0 || strings.Contains(strings.Join(connect.events, "\n"), "--percent=25") {
		t.Errorf("connect: exit %d, events %q; output=%s", connect.exitCode, connect.events, connect.output)
	}
	for _, c := range []struct {
		step string
		env  string
		exit int
	}{
		{"api connect", "", 64},
		{"config-updater api", "", 64},
		{"database api", "", 64},
		{"api database", "", 64},
		{"alt", "", 64},
		// no server of this release is checked out here
		{"database", "", 66},
		// a sidecar service whose burn nothing reads, until it is named
		{"api evs", "SLO_BURN_CHECK=", 65},
		{"smtpedge", "SLO_BURN_CHECK=", 65},
	} {
		environment := []string{"BY_HAND=" + c.step}
		if c.env != "" {
			environment = append(environment, c.env)
		}
		if result := runRollout(t, environment...); result.exitCode != c.exit || promotions(result) != 0 {
			t.Errorf("%q %s: exit %d, want %d, events %q; output=%s", c.step, c.env, result.exitCode, c.exit, result.events, result.output)
		}
	}
	if result := runRollout(t, "BY_HAND=evs", "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE=evs"); result.exitCode != 0 || promotions(result) != 4 {
		t.Errorf("overridden by name: exit %d, events %q; output=%s", result.exitCode, result.events, result.output)
	}
}

// The database step runs the release's own control program, once for the migration and once for Grafana's defaults,
// after the epoch freeze and the preflight. A server of another release, a held freeze or a failed preflight stops it
// before the migration, and a failed migration before the defaults.
func TestDeployByHandDatabaseStep(t *testing.T) {
	const version = "2026.9.3+1036806790"
	for _, c := range []struct {
		name string
		env  []string
		exit int
		want []string
	}{
		{"clear", nil, 0, []string{"preflight future 2026.9.3+1036806790", "main-lan db migrate", "main-lan grafana load-defaults"}},
		{"another release's server", []string{"SERVER_VERSION=2026.9.2-1036000000"}, 66, nil},
		{"the freeze's override is no reason", []string{"EPOCH_FREEZE_OVERRIDE=1"}, 64, nil},
		{"a failed preflight", []string{"PREFLIGHT_EXIT=43"}, 43, []string{"preflight future 2026.9.3+1036806790"}},
		{"a failed migration", []string{"MIGRATE_EXIT=9"}, 9, []string{"preflight future 2026.9.3+1036806790", "main-lan db migrate"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := t.TempDir()
			build := filepath.Join(top, "build")
			server := filepath.Join(build, "server", "v2026")
			for _, directory := range []string{filepath.Join(build, "all"), filepath.Join(server, "bringyourctl"), filepath.Join(top, "tools")} {
				if err := os.MkdirAll(directory, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"deploy-by-hand.zsh", "deploy-rollout.zsh", "epoch-freeze.zsh", "release-hold.zsh"} {
				data, err := os.ReadFile(filepath.Join(rolloutRoot(t), name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(build, "all", name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			serverVersion := "2026.9.3-1036806790"
			for _, entry := range c.env {
				if value, found := strings.CutPrefix(entry, "SERVER_VERSION="); found {
					serverVersion = value
				}
			}
			record := filepath.Join(top, "record")
			for path, content := range map[string]string{
				filepath.Join(top, ".release-hold"):                      releaseHoldText + "\n",
				filepath.Join(server, "go.mod"):                          "module github.com/urnetwork/server/v2026\n\nrequire github.com/urnetwork/connect/v2026 v" + serverVersion + "\n",
				filepath.Join(build, "all", "release-preflight.zsh"):     "release_preflight() { print -r -- \"preflight $3 $WARP_VERSION\" >> \"$RECORD\"; [[ \"$2\" = \"$BUILD_HOME/server/v2026/bringyourctl/build/fake/fake/bringyourctl\" ]] || return 99; return ${PREFLIGHT_EXIT:-0}; }\n",
				filepath.Join(server, "bringyourctl", "run-main-lan.sh"): "#!/bin/sh\n[ \"$WARP_VERSION\" = " + version + " ] && [ \"$BRINGYOURCTL_BINARY\" = \"$BUILD_HOME/server/v2026/bringyourctl/build/fake/fake/bringyourctl\" ] || exit 98\necho \"main-lan $*\" >> \"$RECORD\"\n[ \"$1\" != db ] || exit ${MIGRATE_EXIT:-0}\n",
				filepath.Join(top, "tools", "go"):                        "#!/bin/sh\necho fake\n",
				filepath.Join(top, "tools", "curl"):                      "#!/bin/sh\nexit 7\n",
				filepath.Join(top, "tools", "warpctl"):                   "#!/bin/sh\necho warpctl >> \"$RECORD\"\nexit 97\n",
			} {
				if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			command := exec.Command("zsh", "-f", filepath.Join(build, "all", "deploy-by-hand.zsh"), version, "database")
			command.Env = append([]string{"PATH=" + filepath.Join(top, "tools") + ":/usr/bin:/bin", "HOME=" + top, "RECORD=" + record,
				"EPOCH_FREEZE_OVERRIDE=a test of the steps by hand", "WARP_SKIP_DEPLOY=1"}, c.env...)
			output, err := command.CombinedOutput()
			if code := command.ProcessState.ExitCode(); code != c.exit {
				t.Fatalf("exit %d (%v), want %d; output=%s", code, err, c.exit, output)
			}
			data, _ := os.ReadFile(record)
			got := []string{}
			if len(data) != 0 {
				got = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			}
			if fmt.Sprint(got) != fmt.Sprint(append([]string{}, c.want...)) {
				t.Errorf("calls %q, want %q; output=%s", got, c.want, output)
			}
		})
	}
	output, err := exec.Command("zsh", "-f", filepath.Join(rolloutRoot(t), "deploy-by-hand.zsh"), "2026.9.3-1036806790", "api").CombinedOutput()
	if err == nil || !strings.HasPrefix(string(output), "usage: ") {
		t.Errorf("a version that isn't one: %v, %s", err, output)
	}
}
