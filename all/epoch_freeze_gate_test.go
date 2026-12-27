// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The epoch freeze (epoch-freeze.zsh) runs inside the canonical rollout
// harness (deploy_rollout_test.go): a fake clock that moves only when
// something sleeps, a fake chain that makes a block every 12 fake seconds from
// block 9683512, a fake SN25 coordinator whose settlement epoch 10 ends
// FAKE_SETTLE_END_IN blocks after that (by default 30000, days away), and fake
// taskworkers that commit each ended epoch's root 150 blocks after its
// boundary. The harness records the freeze's reads only with
// FAKE_FREEZE_EVENTS=record, so every other rollout test also runs with the
// freeze read before each promotion, and proves it changes nothing there.

const (
	freezeLiteEvent    = "curl\tfreeze-rpc\tlite"
	freezeArchiveEvent = "curl\tfreeze-rpc\tarchive"
	freezeReportEvent  = "curl\tfreeze-report"
	freezeIdleMessage  = "message\tmain[25%] api: SN25 validator idle: intent 26833 finalized, 42 min to the next boundary (head 9683512)"
)

func withoutFreezeReads(events []string) []string {
	kept := []string{}
	for _, event := range events {
		if event != freezeLiteEvent && event != freezeArchiveEvent && event != freezeReportEvent {
			kept = append(kept, event)
		}
	}
	return kept
}

func requireExit(t *testing.T, result rolloutResult, exitCode int, expected []string) {
	t.Helper()
	if result.exitCode != exitCode {
		t.Fatalf("exit = %d, want %d; events:\n%s\noutput:\n%s", result.exitCode, exitCode, strings.Join(result.events, "\n"), result.output)
	}
	if strings.Join(result.events, "\n") != strings.Join(expected, "\n") {
		t.Fatalf(
			"events differ\ngot:\n%s\nwant:\n%s\noutput:\n%s",
			strings.Join(result.events, "\n"),
			strings.Join(expected, "\n"),
			result.output,
		)
	}
}

// Away from a boundary a healthy chain clears every promotion with its two
// reads, right before the deploy, and nothing else changes: no message, no
// wait, the same deploys in the same order. The epoch-step report is not even
// read there, so a Mimir outage cannot hold the rollout.
func TestEpochFreezeReadsTheChainBeforeEveryPromotionAndChangesNothingAwayFromABoundary(t *testing.T) {
	t.Parallel()
	plain := runRollout(t)
	if plain.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", plain.exitCode, plain.output)
	}
	for _, report := range []string{"fail"} {
		recorded := runRollout(t, "FAKE_FREEZE_EVENTS=record", "FAKE_REPORT="+report)
		if recorded.exitCode != 0 {
			t.Fatalf("report %s: rollout exit = %d; output=%s", report, recorded.exitCode, recorded.output)
		}
		if strings.Join(withoutFreezeReads(recorded.events), "\n") != strings.Join(plain.events, "\n") {
			t.Fatalf("report %s: the freeze changed the rollout\ngot:\n%s\nwant:\n%s", report, strings.Join(withoutFreezeReads(recorded.events), "\n"), strings.Join(plain.events, "\n"))
		}
		gated := 0
		for index, event := range recorded.events {
			if event == freezeReportEvent {
				t.Fatalf("report %s: the epoch-step report was read away from any boundary", report)
			}
			if strings.Contains(event, "epoch freeze") {
				t.Fatalf("report %s: unexpected freeze message %q", report, event)
			}
			fields := strings.Split(event, "\t")
			if len(fields) < 6 || fields[0] != "warpctl" || fields[1] != "deploy" || fields[3] == "config-updater" {
				continue
			}
			if index < 2 || recorded.events[index-2] != freezeLiteEvent || recorded.events[index-1] != freezeLiteEvent {
				t.Fatalf("report %s: %s %s deployed without reading the freeze right before it", report, fields[3], fields[5])
			}
			gated++
		}
		// grafana, the first pass, the staged services in 4 waves, the single pass
		want := 1 + len(rolloutFirstPassServices) + 4*len(rolloutStagedServices) + len(rolloutSinglePassServices)
		if gated != want {
			t.Fatalf("report %s: gated promotions = %d, want %d", report, gated, want)
		}
	}
}

// Root cause (epochs 3, 7 and 9; the 12-14 review's C2): the rollout had no
// close freeze. From two hours before a settlement epoch's boundary, plus the
// step's 30 minutes to settle, a promotion waits; past the boundary it waits
// for the ended epoch's root commit (here 150 blocks, 30 min, after the
// boundary), then reads the validator-idle gate again and deploys. A known
// freeze is read every 5 minutes, the minutes after the boundary, before a
// report can confirm anything, every minute.
func TestEpochFreezeHoldsARolloutFromBeforeTheBoundaryUntilTheRootCommits(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=700")
	expected := []string{
		gateRpcEvent,
		gateGrafanaEvent,
		freezeIdleMessage,
		"message\tmain[25%] api: waiting for the SN25 epoch freeze: epoch 10 ends at block 9684212 (~12-09 09:26Z); frozen from 12-09 07:26Z, 120 min before, with 30 min for the step to settle, until its root is committed (head 9683512)",
	}
	expected = append(expected, repeatEvents(28, "sleep\t300")...)
	expected = append(expected, repeatEvents(6, "sleep\t60")...)
	expected = append(expected, repeatEvents(5, "sleep\t300")...)
	expected = append(
		expected,
		"message\tmain[25%] api: the SN25 epoch freeze is over after 171 min: epoch 11 ends at block 9734612 (~12-16 09:26Z); this step may start until 12-16 06:56Z (head 9684367)",
		gateRpcEvent,
		gateGrafanaEvent,
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	)
	requireExit(t, result, 0, expected)
	if !strings.Contains(result.output, "main[25%] api: still waiting for the SN25 epoch freeze (141 min): epoch 10 ended at block 9684212 and no epoch-step report since its boundary can confirm its root commit yet") {
		t.Fatalf("the first minutes after the boundary were not held for a report that postdates it:\n%s", result.output)
	}
	if !strings.Contains(result.output, "main[25%] api: still waiting for the SN25 epoch freeze (166 min): epoch 10 ended at block 9684212 and its root is not committed yet; frozen until it is, or 12-09 13:26Z, when its root commit window closes at the latest (head 9684342)") {
		t.Fatalf("the uncommitted root did not hold the step:\n%s", result.output)
	}
}

// One block outside the span, the same promotion goes at once.
func TestEpochFreezeLetsAStepThatSettlesBeforeTheSpanGo(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=751")
	requireExit(t, result, 0, []string{
		gateRpcEvent,
		gateGrafanaEvent,
		freezeIdleMessage,
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	})
}

// The taskworker runs the close: its span starts four hours before the
// boundary, while every other service may still roll.
func TestEpochFreezeStartsFourHoursBeforeTheBoundaryForTheTaskworker(t *testing.T) {
	t.Parallel()
	api := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=1300")
	requireExit(t, api, 0, []string{
		gateRpcEvent,
		gateGrafanaEvent,
		freezeIdleMessage,
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	})

	taskworker := runRollout(t, "DEPLOYS=taskworker:25", "FAKE_SETTLE_END_IN=1300")
	expected := []string{
		gateRpcEvent,
		gateGrafanaEvent,
		"message\tmain[25%] taskworker: SN25 validator idle: intent 26833 finalized, 42 min to the next boundary (head 9683512)",
		"message\tmain[25%] taskworker: waiting for the SN25 epoch freeze: epoch 10 ends at block 9684812 (~12-09 11:26Z); frozen from 12-09 07:26Z, 240 min before, with 30 min for the step to settle, until its root is committed (head 9683512)",
	}
	expected = append(expected, repeatEvents(52, "sleep\t300")...)
	expected = append(expected, repeatEvents(6, "sleep\t60")...)
	expected = append(expected, repeatEvents(5, "sleep\t300")...)
	expected = append(
		expected,
		"message\tmain[25%] taskworker: the SN25 epoch freeze is over after 291 min: epoch 11 ends at block 9735212 (~12-16 11:26Z); this step may start until 12-16 06:56Z (head 9684967)",
		gateRpcEvent,
		gateGrafanaEvent,
		deployEvent("taskworker", 25, true),
		deployMessage("taskworker", 25, true),
	)
	requireExit(t, taskworker, 0, expected)
}

// Fail closed on the chain: when no RPC answers, or answers with nothing
// usable, the step waits; after 30 minutes the rollout stops before it and
// deploys nothing. The second RPC stands in for the first.
func TestEpochFreezeFailsClosedWhenTheCoordinatorIsUnreadable(t *testing.T) {
	t.Parallel()
	for _, rpc := range []string{"fail", "garbage"} {
		result := runRollout(t, "DEPLOYS=api:25 connect:25", "FAKE_FREEZE_RPC="+rpc)
		expected := []string{
			gateRpcEvent,
			gateGrafanaEvent,
			freezeIdleMessage,
			"message\tmain[25%] api: waiting for the SN25 epoch freeze: the SN25 coordinator's epoch clock is unreadable (no RPC answered consistently)",
		}
		expected = append(expected, repeatEvents(30, "sleep\t60")...)
		expected = append(expected, "message\terror: main[25%] api does not start: the SN25 epoch freeze has been unreadable for 30 min (the SN25 coordinator's epoch clock is unreadable (no RPC answered consistently)). Nothing more is deployed by this run; deploy by hand once the freeze reads clear, or the owner sets EPOCH_FREEZE_OVERRIDE to a reason.")
		requireExit(t, result, 75, expected)
	}

	fallback := runRollout(t, "DEPLOYS=api:25", "FAKE_FREEZE_RPC=litefail", "FAKE_FREEZE_EVENTS=record")
	requireExit(t, fallback, 0, []string{
		gateRpcEvent,
		gateGrafanaEvent,
		freezeIdleMessage,
		freezeLiteEvent,
		freezeArchiveEvent,
		freezeArchiveEvent,
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	})
}

// Inside an ended epoch's window the step needs the newest report, fresh, to
// confirm the commit; a report that cannot be read, is stale or is not a
// Prometheus answer holds it, and after 30 minutes stops the rollout.
func TestEpochFreezeFailsClosedInsideAWindowWithoutAUsableReport(t *testing.T) {
	t.Parallel()
	tests := []struct {
		report string
		reason string
	}{
		{report: "fail", reason: "the epoch-step report is unreadable (Grafana curl exit 22)"},
		{report: "error", reason: "the epoch-step report is unreadable (not a Prometheus answer)"},
		{report: "stale", reason: "the newest epoch-step report is 1200 s old"},
	}
	for _, test := range tests {
		result := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=-100", "FAKE_REPORT="+test.report)
		wait := "message\tmain[25%] api: waiting for the SN25 epoch freeze: epoch 10 ended at block 9683412 and its root commit cannot be confirmed: " + test.reason + "; frozen until it can be, or 12-09 11:01Z at the latest (head 9683512)"
		if result.exitCode != 75 || len(result.events) < 4 || result.events[3] != wait {
			t.Fatalf("report %s: exit %d, events:\n%s\nwant 75 after:\n%s", test.report, result.exitCode, strings.Join(result.events, "\n"), wait)
		}
		if countEvents(result.events, "sleep\t60") != 30 || !strings.HasPrefix(result.events[len(result.events)-1], "message\terror: main[25%] api does not start: the SN25 epoch freeze has been unreadable for 30 min") {
			t.Fatalf("report %s: did not stop after 30 min unreadable:\n%s", test.report, strings.Join(result.events, "\n"))
		}
		for _, event := range result.events {
			if strings.HasPrefix(event, "warpctl\tdeploy") {
				t.Fatalf("report %s: deployed inside the window: %s", test.report, event)
			}
		}
	}
}

// Inside the window only the newest report decides: an older process that
// still lists the commit outstanding does not hold the step once the newest
// report has it committed (50 blocks after the start here).
func TestEpochFreezeReleasesWhenTheNewestReportHasTheRootCommitted(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=-100", "FAKE_FREEZE_EVENTS=record")
	if result.exitCode != 0 {
		t.Fatalf("exit = %d; output=%s", result.exitCode, result.output)
	}
	if countEvents(result.events, "sleep\t300") != 2 || countEvents(result.events, "sleep\t60") != 0 {
		t.Fatalf("sleeps differ, want two 5-minute polls (the commit 50 blocks in):\n%s", strings.Join(result.events, "\n"))
	}
	if countEvents(result.events, freezeReportEvent) != 4 {
		t.Fatalf("report reads = %d, want 4 (3 in the wait, 1 after the validator gate again)", countEvents(result.events, freezeReportEvent))
	}
	last := result.events[len(result.events)-2:]
	if last[0] != deployEvent("api", 25, true) || last[1] != deployMessage("api", 25, true) {
		t.Fatalf("did not deploy last: %v", last)
	}
}

// A root that never commits holds the step until its window closes plus the
// report's 15-minute grace (here 1,175 blocks), not longer: the report then
// calls it missed, and ops must be able to act.
func TestEpochFreezeEndsAtTheWindowCloseWhenTheRootNeverCommits(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=-100", "FAKE_COMMIT_AFTER=100000")
	if result.exitCode != 0 {
		t.Fatalf("exit = %d; output=%s", result.exitCode, result.output)
	}
	if countEvents(result.events, "sleep\t300") != 47 {
		t.Fatalf("sleeps = %d, want 47 5-minute polls", countEvents(result.events, "sleep\t300"))
	}
	if !strings.HasPrefix(result.events[len(result.events)-5], "message\tmain[25%] api: the SN25 epoch freeze is over after 235 min: epoch 11 ends at block") {
		t.Fatalf("no release at the window close:\n%s", strings.Join(result.events[len(result.events)-5:], "\n"))
	}
}

// A freeze that outlasts 10 hours (a two-day window whose root does not
// commit) stops the rollout before the step rather than waiting on.
func TestEpochFreezeStopsTheRolloutAfterTenHoursFrozen(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=-100", "FAKE_SETTLE_WINDOW=14400", "FAKE_COMMIT_AFTER=100000")
	if result.exitCode != 75 {
		t.Fatalf("exit = %d, want 75; output tail=%s", result.exitCode, result.output[max(0, len(result.output)-2000):])
	}
	if countEvents(result.events, "sleep\t300") != 120 {
		t.Fatalf("sleeps = %d, want 120 5-minute polls", countEvents(result.events, "sleep\t300"))
	}
	if !strings.HasPrefix(result.events[len(result.events)-1], "message\terror: main[25%] api does not start: the SN25 epoch freeze still holds after 600 min (epoch 10 ended at block 9683412 and its root is not committed yet;") {
		t.Fatalf("last event = %q", result.events[len(result.events)-1])
	}
}

// The owner's override lets a step into the freeze and says so with its
// reason; an override that gives no reason stops the step.
func TestEpochFreezeOverrideNeedsAReasonAndIsAnnounced(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=700", "EPOCH_FREEZE_OVERRIDE=owner 12-18: the hotfix for the close itself")
	requireExit(t, result, 0, []string{
		gateRpcEvent,
		gateGrafanaEvent,
		freezeIdleMessage,
		"message\twarning: main[25%] api starts inside the SN25 epoch freeze on the owner's override (owner 12-18: the hotfix for the close itself): epoch 10 ends at block 9684212 (~12-09 09:26Z); frozen from 12-09 07:26Z, 120 min before, with 30 min for the step to settle, until its root is committed (head 9683512)",
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	})

	for _, bare := range []string{"1", "yes", "TRUE"} {
		refused := runRollout(t, "DEPLOYS=api:25", "FAKE_SETTLE_END_IN=700", "EPOCH_FREEZE_OVERRIDE="+bare)
		requireExit(t, refused, 64, []string{
			gateRpcEvent,
			gateGrafanaEvent,
			freezeIdleMessage,
			"message\terror: main[25%] api: EPOCH_FREEZE_OVERRIDE must give the reason for overriding the SN25 epoch freeze, not '" + bare + "'; the step does not start",
		})
	}
}

// run.sh's Main migration gate (scope close: four hours) on the same fakes.
func TestEpochFreezeGatesTheMainMigrationFourHoursAhead(t *testing.T) {
	t.Parallel()
	clear := runRollout(t, "FREEZE_GATE=Main db migrate:close", "FAKE_SETTLE_END_IN=1351")
	requireExit(t, clear, 0, []string{"passed"})

	held := runRollout(t, "FREEZE_GATE=Main db migrate:close", "FAKE_SETTLE_END_IN=1350")
	if held.exitCode != 0 || len(held.events) < 2 || held.events[len(held.events)-1] != "passed" {
		t.Fatalf("exit %d events %v", held.exitCode, held.events)
	}
	if held.events[0] != "message\tMain db migrate: waiting for the SN25 epoch freeze: epoch 10 ends at block 9684862 (~12-09 11:36Z); frozen from 12-09 07:36Z, 240 min before, with 30 min for the step to settle, until its root is committed (head 9683512)" {
		t.Fatalf("first event = %q", held.events[0])
	}
}

// Pin the release entrypoint's migration to the freeze: the gate runs before
// the preflight that precedes the migration, inside the deploying branch.
func TestRunGatesTheMainMigrationOnTheEpochFreeze(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	gate := `    source "$BUILD_HOME/all/epoch-freeze.zsh"
    error_trap 'load epoch freeze'
    epoch_freeze_gate 'Main db migrate' close
    error_trap 'SN25 epoch freeze before the Main migration'

    release_preflight "$MAIN_BRINGYOURCTL_DIR" "$MAIN_BRINGYOURCTL_BINARY" future
    error_trap 'dynamic preflight immediately before Main mutations'
`
	gateAt := strings.Index(runSource, gate)
	deployAt := strings.Index(runSource, `if [ "$WARP_SKIP_DEPLOY" = "" ]; then`+"\n    # Apply the exact Server release's schema")
	migrateAt := strings.Index(runSource, `"$MAIN_BRINGYOURCTL_DIR/run-main-lan.sh" db migrate`)
	if gateAt < 0 || deployAt < 0 || migrateAt < 0 || !(deployAt < gateAt && gateAt < migrateAt) {
		t.Fatalf("run.sh does not gate the Main migration on the epoch freeze (deploy %d, gate %d, migrate %d)", deployAt, gateAt, migrateAt)
	}
	if strings.Count(runSource, `run-main-lan.sh" db migrate`) != 1 {
		t.Fatalf("run.sh migrates Main in more than one place")
	}
}

// The release's deploying branch of run.sh: from its WARP_SKIP_DEPLOY test to
// its closing fi.
func runDeployBlock(t *testing.T) (string, int, int) {
	t.Helper()
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	start := strings.Index(runSource, "\nif [ \"$WARP_SKIP_DEPLOY\" = \"\" ]; then\n    # Apply the exact Server release's schema")
	if start < 0 {
		t.Fatal("run.sh has no deploying branch")
	}
	start++
	end := strings.Index(runSource[start:], "\nfi\n")
	if end < 0 {
		t.Fatal("run.sh's deploying branch does not close")
	}
	end = start + end + len("\nfi\n")
	return runSource, start, end
}

// A publish-only release (WARP_SKIP_DEPLOY set, as the builder runs until
// after 2026-12-18) never sources the freeze or the rollout: every line that
// names either sits inside the deploying branch, and running that branch with
// WARP_SKIP_DEPLOY=1 calls nothing at all. With deployment on, the freeze is
// loaded and read first, and a freeze that stops (75) ends the release before
// the preflight and the Main migration.
func TestRunReadsTheEpochFreezeOnlyWhenItDeploys(t *testing.T) {
	runSource, start, end := runDeployBlock(t)
	for index, line := range strings.Split(runSource, "\n") {
		if !strings.Contains(line, "epoch-freeze.zsh") && !strings.Contains(line, "epoch_freeze_") && !strings.Contains(line, "deploy-rollout.zsh") {
			continue
		}
		offset := len(strings.Join(strings.Split(runSource, "\n")[:index], "\n"))
		if offset < start || offset > end {
			t.Fatalf("run.sh line %d names the freeze or the rollout outside the deploying branch: %s", index+1, line)
		}
	}
	block := runSource[start:end]
	harness := `
record="$1"
: > "$record"
source() { print -r -- "source $*" >> "$record"; }
.() { print -r -- ". $*" >> "$record"; }
go() { print -r -- "go $*" >> "$record"; print -r -- fake; }
curl() { print -r -- "curl" >> "$record"; return 7; }
python3() { print -r -- "python3" >> "$record"; return 1; }
sleep() { print -r -- "sleep $*" >> "$record"; }
release_preflight() { print -r -- "preflight $3" >> "$record"; }
epoch_freeze_gate() { print -r -- "gate $*" >> "$record"; return "${GATE_EXIT:-0}"; }
release_hold_check() { print -r -- "hold $*" >> "$record"; return "${HOLD_EXIT:-0}"; }
builder_message() { print -r -- "message $*" >> "$record"; }
error_trap() {
    local code=$?
    if (( code != 0 )); then
        print -r -- "error_trap $1 $code" >> "$record"
        exit $code
    fi
}
BUILD_HOME=/nonexistent-build-home
eval "$2"
print -r -- done >> "$record"
`
	run := func(environment ...string) (int, string) {
		record := filepath.Join(t.TempDir(), "record")
		command := exec.Command("zsh", "-f", "-c", harness, "deploy-block", record, block)
		command.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}, environment...)
		output, err := command.CombinedOutput()
		code := 0
		if err != nil {
			var exitError *exec.ExitError
			if !errors.As(err, &exitError) {
				t.Fatal(err)
			}
			code = exitError.ExitCode()
		}
		data, readErr := os.ReadFile(record)
		if readErr != nil {
			t.Fatalf("%v; output=%s", readErr, output)
		}
		return code, string(data)
	}

	code, record := run("WARP_SKIP_DEPLOY=1")
	if code != 0 || record != "done\n" {
		t.Fatalf("publish-only: exit %d, calls:\n%s", code, record)
	}

	code, record = run("WARP_SKIP_DEPLOY=", "GATE_EXIT=75")
	want := "go env GOOS\ngo env GOARCH\nsource /nonexistent-build-home/all/epoch-freeze.zsh\ngate Main db migrate close\nerror_trap SN25 epoch freeze before the Main migration 75\n"
	if code != 75 || record != want {
		t.Fatalf("frozen deploy: exit %d, calls:\n%s\nwant:\n%s", code, record, want)
	}

	// the release hold is the last check before the migration
	code, record = run("WARP_SKIP_DEPLOY=", "HOLD_EXIT=75")
	want = "go env GOOS\ngo env GOARCH\nsource /nonexistent-build-home/all/epoch-freeze.zsh\ngate Main db migrate close\npreflight future\nhold Main db migrate\nerror_trap release hold before the Main migration 75\n"
	if code != 75 || record != want {
		t.Fatalf("held deploy: exit %d, calls:\n%s\nwant:\n%s", code, record, want)
	}

	code, record = run("WARP_SKIP_DEPLOY=")
	want = "go env GOOS\ngo env GOARCH\nsource /nonexistent-build-home/all/epoch-freeze.zsh\ngate Main db migrate close\npreflight future\nhold Main db migrate\nerror_trap Main database migration before service rollout 127\n"
	if code != 127 || record != want {
		t.Fatalf("clear deploy: exit %d, calls:\n%s\nwant:\n%s", code, record, want)
	}
}

// Loading epoch-freeze.zsh only defines its constants and functions: under a
// bare zsh with set -u nothing is read, run, printed or waited for.
func TestEpochFreezeSourcingHasNoSideEffects(t *testing.T) {
	script := `
set -u
record="$1"
: > "$record"
for name in curl jq python3 date sleep warpctl builder_message logger; do
    eval "$name() { print -r -- \"$name \$*\" >> \"\$record\"; return 1; }"
done
source "$2"
print -r -- "loaded $(( ${+functions[epoch_freeze_gate]} + ${+functions[epoch_freeze_check]} ))"
`
	record := filepath.Join(t.TempDir(), "record")
	command := exec.Command("zsh", "-f", "-c", script, "source-test", record, filepath.Join(rolloutRoot(t), "epoch-freeze.zsh"))
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	output, err := command.CombinedOutput()
	if err != nil || string(output) != "loaded 2\n" {
		t.Fatalf("sourcing: err %v, output %q", err, output)
	}
	if data, _ := os.ReadFile(record); len(data) != 0 {
		t.Fatalf("sourcing called:\n%s", data)
	}
}

// The freeze's times are UTC by arithmetic, whatever the builder's TZ.
func TestEpochFreezeTimeIsUTC(t *testing.T) {
	stamps := []int64{0, 951782400, 951868799, 1709164800, 1797316192, 1797628680, 1798761599, 1798761600, 4107542400}
	script := `source "$1"; shift; for stamp in "$@"; do epoch_freeze_time "$stamp"; print -r -- "$REPLY"; done`
	args := []string{"-f", "-c", script, "time-test", filepath.Join(rolloutRoot(t), "epoch-freeze.zsh")}
	want := []string{}
	for _, stamp := range stamps {
		args = append(args, fmt.Sprint(stamp))
		want = append(want, time.Unix(stamp, 0).UTC().Format("01-02 15:04Z"))
	}
	for _, zone := range []string{"UTC", "America/Chicago", "Asia/Kolkata"} {
		command := exec.Command("zsh", args...)
		command.Env = []string{"PATH=/usr/bin:/bin", "TZ=" + zone}
		output, err := command.CombinedOutput()
		if err != nil || strings.TrimSpace(string(output)) != strings.Join(want, "\n") {
			t.Fatalf("TZ=%s: err %v\ngot:\n%s\nwant:\n%s", zone, err, output, strings.Join(want, "\n"))
		}
	}
}
