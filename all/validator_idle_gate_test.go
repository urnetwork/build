// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"slices"
	"strings"
	"testing"
)

// The validator-idle gate runs inside the canonical rollout harness
// (deploy_rollout_test.go): a fake clock that moves only when something
// sleeps, a fake chain that makes a block every 12 fake seconds starting
// FAKE_INTO blocks into native epoch 26833 (boundary block 9683362), and a
// fake validator whose intent for each epoch finalizes FAKE_FINALIZE blocks
// after its boundary. Every sleep is the gate's 60-second poll.

const gateWaitPrefix = "message\tmain[25%] api: waiting for the SN25 validator to go idle: "

func gateMessage(text string) string {
	return "message\t" + text
}

func repeatEvents(count int, events ...string) []string {
	repeated := []string{}
	for index := 0; index < count; index++ {
		repeated = append(repeated, events...)
	}
	return repeated
}

func requireEvents(t *testing.T, result rolloutResult, expected []string) {
	t.Helper()
	if result.exitCode != 0 {
		t.Fatalf("exit = %d, want 0; output=%s", result.exitCode, result.output)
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

func countEvents(events []string, event string) int {
	count := 0
	for _, candidate := range events {
		if candidate == event {
			count++
		}
	}
	return count
}

// An idle validator opens the gate with one reading. The rollout's first
// opening is reported and later quiet ones only logged; the credential reaches
// Grafana on curl's stdin only.
func TestValidatorIdleGateOpensAtOnceWhenTheIntentIsCurrent(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25 connect:25", "FAKE_INTO=150")
	requireEvents(t, result, []string{
		gateRpcEvent,
		gateGrafanaEvent,
		gateMessage("main[25%] api: SN25 validator idle: intent 26833 finalized, 42 min to the next boundary (head 9683512)"),
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
		gateRpcEvent,
		gateGrafanaEvent,
		deployEvent("connect", 25, true),
		deployMessage("connect", 25, true),
	})
	line := "main[25%] connect: SN25 validator idle: intent 26833 finalized, 42 min to the next boundary (head 9683512)"
	if !strings.Contains(result.output, line) {
		t.Fatalf("output lacks %q:\n%s", line, result.output)
	}
	if strings.Contains(result.output, rolloutFixturePassword) || strings.Contains(result.output, rolloutFixtureAuth) {
		t.Fatal("the Grafana credential reached the release output")
	}
}

// A pass in progress holds the deploy until the validator's intent for the
// current epoch finalizes, with one message when the wait starts and one
// when it ends.
func TestValidatorIdleGateWaitsForTheScoringPass(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_INTO=10", "FAKE_FINALIZE=100")
	expected := []string{
		gateRpcEvent,
		gateGrafanaEvent,
		gateWaitPrefix + "validator busy: newest intent 26832 applied, native epoch 26833 began 2 min ago (head 9683372)",
		"sleep\t60",
	}
	expected = append(expected, repeatEvents(17, gateRpcEvent, gateGrafanaEvent, "sleep\t60")...)
	expected = append(
		expected,
		gateRpcEvent,
		gateGrafanaEvent,
		gateMessage("main[25%] api: SN25 validator idle after 18 min: intent 26833 finalized, 52 min to the next boundary (head 9683462)"),
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	)
	requireEvents(t, result, expected)
}

// Within 15 minutes of a boundary the gate waits without reading the intent,
// then waits out the next pass.
func TestValidatorIdleGateHoldsTheLastQuarterHourBeforeABoundary(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_INTO=300", "FAKE_FINALIZE=100")
	expected := []string{
		gateRpcEvent,
		gateWaitPrefix + "12 min to the next native-epoch boundary (native epoch 26833, head 9683662)",
		"sleep\t60",
	}
	// blocks 305..360 of epoch 26833: the boundary margin alone
	expected = append(expected, repeatEvents(12, gateRpcEvent, "sleep\t60")...)
	// blocks 5..95 of epoch 26834: the new pass
	expected = append(expected, repeatEvents(19, gateRpcEvent, gateGrafanaEvent, "sleep\t60")...)
	expected = append(
		expected,
		gateRpcEvent,
		gateGrafanaEvent,
		gateMessage("main[25%] api: SN25 validator idle after 32 min: intent 26834 finalized, 52 min to the next boundary (head 9683822)"),
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	)
	requireEvents(t, result, expected)
}

// Gauges that cannot be read are read again for 10 minutes, then the gate
// falls back to boundary timing: no deploy in the first 45 minutes after a
// boundary. It says so once, and the next deploy goes straight to timing.
func TestValidatorIdleGateFallsBackToBoundaryTimingWithoutTheIntent(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25 connect:25", "FAKE_INTO=10", "FAKE_GRAFANA=fail")
	reason := "the validator's gauges are unreadable (Grafana curl exit 22)"
	expected := []string{
		gateRpcEvent,
		gateGrafanaEvent,
		gateWaitPrefix + reason + "; reading again for up to 10 min before gating on boundary timing alone (native epoch 26833 began 2 min ago, head 9683372)",
		"sleep\t60",
	}
	expected = append(expected, repeatEvents(9, gateRpcEvent, gateGrafanaEvent, "sleep\t60")...)
	expected = append(
		expected,
		gateRpcEvent,
		gateGrafanaEvent,
		gateMessage("warning: the validator-idle gate cannot use the SN25 validator's intent ("+reason+"); it gates on native-epoch timing alone: no deploy in the first 45 min after a boundary or the last 15 min before one"),
		"sleep\t60",
	)
	expected = append(expected, repeatEvents(32, gateRpcEvent, gateGrafanaEvent, "sleep\t60")...)
	expected = append(
		expected,
		gateRpcEvent,
		gateGrafanaEvent,
		gateMessage("main[25%] api: SN25 validator idle after 43 min: "+reason+"; boundary timing: native epoch 26833 began 45 min ago, 27 min to the next boundary (head 9683587)"),
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
		gateRpcEvent,
		gateGrafanaEvent,
		deployEvent("connect", 25, true),
		deployMessage("connect", 25, true),
	)
	requireEvents(t, result, expected)
}

// Gauges that come back within the 10 minutes decide as usual, with no
// fallback: Grafana's own deploy interrupts them for a few minutes.
func TestValidatorIdleGateRidesOutAShortGaugeOutage(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_INTO=150", "FAKE_GRAFANA=fail", "FAKE_GRAFANA_FAIL_CALLS=3")
	expected := []string{
		gateRpcEvent,
		gateGrafanaEvent,
		gateWaitPrefix + "the validator's gauges are unreadable (Grafana curl exit 22); reading again for up to 10 min before gating on boundary timing alone (native epoch 26833 began 30 min ago, head 9683512)",
		"sleep\t60",
	}
	expected = append(expected, repeatEvents(2, gateRpcEvent, gateGrafanaEvent, "sleep\t60")...)
	expected = append(
		expected,
		gateRpcEvent,
		gateGrafanaEvent,
		gateMessage("main[25%] api: SN25 validator idle after 3 min: intent 26833 finalized, 39 min to the next boundary (head 9683527)"),
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	)
	requireEvents(t, result, expected)
}

// Every intent the gate cannot trust is read again for 10 minutes and then
// falls back to boundary timing, which is open 46 minutes after the boundary.
func TestValidatorIdleGateDistrustsUnusableGauges(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		environment []string
		reason      string
		readsGauges bool
	}{
		{"stale sample", []string{"FAKE_GRAFANA=stale"}, "the validator's health sample is 900 s old", true},
		{"progress not fresh", []string{"FAKE_GRAFANA=notok"}, "the validator's progress file is not fresh (progress_ok 0)", true},
		{"no intent", []string{"FAKE_GRAFANA=nointent"}, "the validator reports no intent", true},
		{"two series", []string{"FAKE_GRAFANA=twohosts"}, "the validator's gauges are ambiguous (two intent_status series)", true},
		{"two hosts", []string{"FAKE_GRAFANA=splithosts"}, "the validator's gauges are ambiguous (more than one host reports them)", true},
		{"query error", []string{"FAKE_GRAFANA=error"}, "the validator's gauges are unreadable (not a Prometheus answer)", true},
		{"no credential", []string{"FAKE_VAULT=absent"}, "the Grafana admin credential is unreadable", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			environment := append([]string{"DEPLOYS=api:25", "FAKE_INTO=180"}, test.environment...)
			result := runRollout(t, environment...)
			reading := []string{gateRpcEvent}
			if test.readsGauges {
				reading = append(reading, gateGrafanaEvent)
			}
			expected := append([]string{}, reading...)
			expected = append(
				expected,
				gateWaitPrefix+test.reason+"; reading again for up to 10 min before gating on boundary timing alone (native epoch 26833 began 36 min ago, head 9683542)",
				"sleep\t60",
			)
			expected = append(expected, repeatEvents(9, append(append([]string{}, reading...), "sleep\t60")...)...)
			expected = append(expected, reading...)
			expected = append(
				expected,
				gateMessage("warning: the validator-idle gate cannot use the SN25 validator's intent ("+test.reason+"); it gates on native-epoch timing alone: no deploy in the first 45 min after a boundary or the last 15 min before one"),
				gateMessage("main[25%] api: SN25 validator idle after 10 min: "+test.reason+"; boundary timing: native epoch 26833 began 46 min ago, 26 min to the next boundary (head 9683592)"),
				deployEvent("api", 25, true),
				deployMessage("api", 25, true),
			)
			requireEvents(t, result, expected)
		})
	}
}

// Without a chain head the gate cannot place the boundary, so it waits; after
// 80 minutes it gives up loudly, and the next deploy does not wait again.
func TestValidatorIdleGateGivesUpAfterACycleWithoutAChainHead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		rpc    string
		reason string
	}{
		{"fail", "the chain head is unreadable (RPC curl exit 7)"},
		{"garbage", "the chain head is unreadable (no block number in the RPC answer)"},
	} {
		t.Run(test.rpc, func(t *testing.T) {
			result := runRollout(t, "DEPLOYS=api:25 connect:25", "FAKE_RPC="+test.rpc)
			expected := []string{
				gateRpcEvent,
				gateWaitPrefix + test.reason,
				"sleep\t60",
			}
			expected = append(expected, repeatEvents(79, gateRpcEvent, "sleep\t60")...)
			expected = append(
				expected,
				gateRpcEvent,
				gateMessage("warning: the validator-idle gate gave up after 80 min before main[25%] api: "+test.reason+". The rollout goes on, and later deploys do not wait until the validator reads idle again."),
				deployEvent("api", 25, true),
				deployMessage("api", 25, true),
				gateRpcEvent,
				gateMessage("warning: main[25%] connect deploys without the validator-idle gate, which gave up before main[25%] api: "+test.reason),
				deployEvent("connect", 25, true),
				deployMessage("connect", 25, true),
			)
			requireEvents(t, result, expected)
		})
	}
}

// A validator that never finishes its pass cannot hold a release: the gate
// gives up after 80 minutes of polls, naming what it last read.
func TestValidatorIdleGateGivesUpOnAValidatorThatNeverFinishes(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "DEPLOYS=api:25", "FAKE_INTO=10", "FAKE_FINALIZE=999")
	if result.exitCode != 0 {
		t.Fatalf("exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	if sleeps := countEvents(result.events, "sleep\t60"); sleeps != 80 {
		t.Fatalf("gate polls = %d, want 80; events=%v", sleeps, result.events)
	}
	tail := []string{
		gateRpcEvent,
		gateGrafanaEvent,
		gateMessage("warning: the validator-idle gate gave up after 80 min before main[25%] api: validator busy: newest intent 26833 applied, native epoch 26834 began 10 min ago (head 9683772). The rollout goes on, and later deploys do not wait until the validator reads idle again."),
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
	}
	if len(result.events) < len(tail) || strings.Join(result.events[len(result.events)-len(tail):], "\n") != strings.Join(tail, "\n") {
		t.Fatalf("events end\n%s\nwant\n%s", strings.Join(result.events, "\n"), strings.Join(tail, "\n"))
	}
	if result.events[2] != gateWaitPrefix+"validator busy: newest intent 26832 applied, native epoch 26833 began 2 min ago (head 9683372)" {
		t.Fatalf("first wait message = %q", result.events[2])
	}
}

// After a give-up, the first idle reading arms the gate again; later deploys
// open quietly.
func TestValidatorIdleGateArmsAgainWhenTheValidatorReadsIdle(t *testing.T) {
	t.Parallel()
	result := runRollout(
		t,
		"DEPLOYS=api:25 connect:25 web:25",
		"FAKE_INTO=150",
		"FAKE_RPC=fail",
		"FAKE_RPC_FAIL_CALLS=81",
	)
	reason := "the chain head is unreadable (RPC curl exit 7)"
	expected := []string{gateRpcEvent, gateWaitPrefix + reason, "sleep\t60"}
	expected = append(expected, repeatEvents(79, gateRpcEvent, "sleep\t60")...)
	expected = append(
		expected,
		gateRpcEvent,
		gateMessage("warning: the validator-idle gate gave up after 80 min before main[25%] api: "+reason+". The rollout goes on, and later deploys do not wait until the validator reads idle again."),
		deployEvent("api", 25, true),
		deployMessage("api", 25, true),
		gateRpcEvent,
		gateGrafanaEvent,
		gateMessage("main[25%] connect: the validator-idle gate is armed again: intent 26834 finalized, 34 min to the next boundary (head 9683912)"),
		deployEvent("connect", 25, true),
		deployMessage("connect", 25, true),
		gateRpcEvent,
		gateGrafanaEvent,
		deployEvent("web", 25, true),
		deployMessage("web", 25, true),
	)
	requireEvents(t, result, expected)
}

// config-updater restarts no block, and preflight changes nothing: neither
// reads the gate, so the preflight keeps its own deadline.
func TestValidatorIdleGateSkipsConfigUpdaterAndPreflight(t *testing.T) {
	t.Parallel()
	result := runRollout(
		t,
		"DEPLOYS=config-updater:100 api:100:preflight:images grafana:100:preflight:future",
		"FAKE_INTO=10",
	)
	requireEvents(t, result, []string{
		deployEvent("config-updater", 100, false),
		deployMessage("config-updater", 100, false),
		deployEvent("api", 100, true) + "\t--preflight",
		deployEvent("grafana", 100, true) + "\t--preflight\t--allow-missing-image",
	})
}

// Every service the rollout restarts is gated, in each wave and in the single
// pass.
func TestValidatorIdleGateCoversEveryRestartingService(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "FAKE_INTO=150")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	gated := map[string]int{}
	for index, event := range result.events {
		fields := strings.Split(event, "\t")
		if len(fields) < 6 || fields[0] != "warpctl" || fields[1] != "deploy" {
			continue
		}
		service := fields[3]
		// the gate's reports sit between its reads and the deploy
		before := index - 1
		for before >= 0 && strings.HasPrefix(result.events[before], "message\tmain[") && strings.Contains(result.events[before], ": SN25 validator idle") {
			before--
		}
		if before >= 1 && result.events[before-1] == gateRpcEvent && result.events[before] == gateGrafanaEvent {
			gated[service]++
		} else if service != "config-updater" {
			t.Errorf("%s %s deployed without the gate", service, fields[5])
		}
	}
	for _, service := range rolloutStagedServices {
		if gated[service] != 4 {
			t.Errorf("%s gated %d times, want once per wave", service, gated[service])
		}
	}
	for _, service := range slices.Concat([]string{"grafana"}, rolloutFirstPassServices, rolloutSinglePassServices) {
		if gated[service] != 1 {
			t.Errorf("%s gated %d times, want 1", service, gated[service])
		}
	}
	if gated["config-updater"] != 0 {
		t.Errorf("config-updater gated %d times", gated["config-updater"])
	}
	// grafana, the first pass, the staged services in 4 waves and the single
	// pass, less the first opening, which is reported
	want := 1 + len(rolloutFirstPassServices) + 4*len(rolloutStagedServices) + len(rolloutSinglePassServices) - 1
	if lines := strings.Count(result.output, ": SN25 validator idle: intent 26833 finalized"); lines != want {
		t.Errorf("logged idle lines = %d, want %d after the reported first:\n%s", lines, want, result.output)
	}
}
