// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const rolloutHarness = `
set -u

event_log="$1"
sample_count_file="$2"
build_home="$3"
rollout_source="$4"
: > "$event_log"

record_event() {
    printf '%s' "$1" >> "$event_log"
    shift
    for argument in "$@"; do
        printf '\t%s' "$argument" >> "$event_log"
    done
    printf '\n' >> "$event_log"
}

warpctl() {
    record_event warpctl "$@"

    # the env's services.yml, as warp's loader reads it: CONFIG_SERVICES, in the order given
    if [[ "$1" = ls && "$2" = config-services ]]; then
        if [[ -n "${FAIL_CONFIG_SERVICES:-}" ]]; then
            return "$FAIL_CONFIG_SERVICES"
        fi
        local listed
        for listed in ${(z)CONFIG_SERVICES-api connect dnssigner-edge-b dns dnssigner-edge-a}; do
            printf '%s\n' "$listed"
        done
        return 0
    fi

    if [[ "$1" = ls ]]; then
        local sample_index=0
        if [[ -r "$sample_count_file" ]]; then
            read sample_index < "$sample_count_file"
        fi
        (( sample_index += 1 ))
        printf '%d\n' "$sample_index" > "$sample_count_file"
        if [[ -n "${FAIL_SAMPLE_INDEX:-}" && "$sample_index" = "$FAIL_SAMPLE_INDEX" ]]; then
            return "${FAIL_CODE:-41}"
        fi
        printf 'sample-%d\n' "$sample_index"
        return 0
    fi

    if [[ -n "${FAIL_SERVICE:-}" && "$3" = "$FAIL_SERVICE" && "$5" = "--percent=${FAIL_PERCENT}" ]]; then
        return "${FAIL_CODE:-37}"
    fi
}

builder_message() {
    record_event message "$1"
}

# the burn check: clear unless BURN_AT_CHECK names the call that reports a burn
slo_burn_check() {
    local check_index=0
    if [[ -r "$sample_count_file.burn" ]]; then
        read check_index < "$sample_count_file.burn"
    fi
    (( check_index += 1 ))
    printf '%d\n' "$check_index" > "$sample_count_file.burn"
    record_event check-burn "$@"
    if [[ -n "${BURN_AT_CHECK:-}" && "$check_index" = "$BURN_AT_CHECK" ]]; then
        return 1
    fi
    return 0
}
SLO_BURN_CHECK=${SLO_BURN_CHECK-slo_burn_check}

# Q-OPS-5's stop rule on connect's blocks: clean unless DNS_CHECK_CODE says otherwise, or DNS_CHECK_AT names the
# call that fails
dns_rollout_receipt() {
    printf 'connect serving %s tcp+udp dns-canary clear\n' "${DNS_REPORTED_VERSION:-$WARP_VERSION}"
}
dns_legacy_status_receipt() {
    printf 'dnsedge-1/g1 serving %s tcp+udp dns-canary clear\n' "$WARP_VERSION"
}
dns_rollout_check() {
    local check_index=0
    if [[ -r "$sample_count_file.dns" ]]; then
        read check_index < "$sample_count_file.dns"
    fi
    (( check_index += 1 ))
    printf '%d\n' "$check_index" > "$sample_count_file.dns"
    record_event dns-check "$@"
    if [[ -n "${DNS_CHECK_AT:-}" && "$check_index" = "$DNS_CHECK_AT" ]]; then
        return 1
    fi
    dns_rollout_receipt
    return "${DNS_CHECK_CODE:-0}"
}
DNS_ROLLOUT_CHECK=${DNS_ROLLOUT_CHECK-dns_rollout_check}

sleep() {
    record_event sleep "$1"
}

BUILD_ENV=main
BUILD_HOME="$build_home"
WARP_VERSION=2026.9.3+1036806790
EXTERNAL_WARP_VERSION=2026.9.3-1036806790
STAGE_SECONDS=60

# Execute the exact source command used by run.sh. This catches entrypoint path
# regressions while every external rollout boundary remains a local fake.
eval "$rollout_source"
if [[ -n "${SINGLE_SERVICE:-}" ]]; then
    warp_rollout_deploy "$SINGLE_SERVICE" "${SINGLE_PERCENT:-25}"
else
    warp_rollout
fi
`

type rolloutResult struct {
	exitCode int
	events   []string
	output   string
}

// Resolve files beside this test without depending on the invoking directory.
func rolloutRoot(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate rollout test")
	}
	return filepath.Dir(filename)
}

// Extract the release entrypoint's source command so tests exercise its path,
// rather than bypassing it by sourcing deploy-rollout.zsh directly.
func rolloutSourceCommand(t *testing.T) string {
	t.Helper()
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`(?m)^[\t ]*source "[^"\n]*deploy-rollout\.zsh"[\t ]*$`)
	matches := pattern.FindAllString(string(runData), -1)
	if len(matches) != 1 {
		t.Fatalf("run.sh rollout source command count = %d, want 1", len(matches))
	}
	return strings.TrimSpace(matches[0])
}

// Execute the production source path and shell functions against deterministic
// fake boundaries. No command in this harness reaches a live Warp service.
func runRollout(t *testing.T, environment ...string) rolloutResult {
	t.Helper()
	tempDir := t.TempDir()
	eventLog := filepath.Join(tempDir, "events")
	sampleCountFile := filepath.Join(tempDir, "sample-count")
	command := exec.Command(
		"zsh",
		"-c",
		rolloutHarness,
		"rollout-test",
		eventLog,
		sampleCountFile,
		filepath.Dir(rolloutRoot(t)),
		rolloutSourceCommand(t),
	)
	command.Env = append(os.Environ(), environment...)
	output, err := command.CombinedOutput()
	exitCode := 0
	if err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) {
			t.Fatal(err)
		}
		exitCode = exitError.ExitCode()
	}

	eventData, readErr := os.ReadFile(eventLog)
	if readErr != nil {
		t.Fatalf("read rollout events: %v; output=%s", readErr, output)
	}
	eventText := strings.TrimSuffix(string(eventData), "\n")
	events := []string{}
	if eventText != "" {
		events = strings.Split(eventText, "\n")
	}
	return rolloutResult{exitCode: exitCode, events: events, output: string(output)}
}

// Format the fake process boundary exactly as the shell harness records it.
func deployEvent(service string, percent int, onlyOlder bool) string {
	event := fmt.Sprintf(
		"warpctl\tdeploy\tmain\t%s\t2026.9.3+1036806790\t--percent=%d\t--timeout\t0",
		service,
		percent,
	)
	if onlyOlder {
		event += "\t--only-older"
	}
	if rolloutInitializesUnset(service) {
		event += "\t--initialize-unset"
	}
	return event
}

// Format the success boundary paired with one successful deploy invocation.
func deployMessage(service string, percent int, onlyOlder bool) string {
	suffix := ""
	if onlyOlder {
		suffix = " (only older)"
	}
	if rolloutInitializesUnset(service) {
		if onlyOlder {
			suffix = " (only older; initialize unset)"
		} else {
			suffix = " (initialize unset)"
		}
	}
	return fmt.Sprintf(
		"message\tmain[%d%%] %s `2026.9.3-1036806790` deployed%s",
		percent,
		service,
		suffix,
	)
}

func rolloutInitializesUnset(service string) bool {
	switch service {
	case "mmm", "dns", "gkm", "evs", "sockets", "tlsedge", "mxedge", "mxedge-platform", "smtpedge":
		return true
	default:
		return strings.HasPrefix(service, "dnssigner-")
	}
}

// §19.11's staged list as each wave deploys it, mmm first, so no lb routes the mmm sites before mmm runs,
// with the sidecar's services in its order and mxedge's platform listener after the router (QD-243).
var rolloutStagedServices = []string{"mmm", "lb", "taskworker", "api", "connect", "web", "app", "mcp", "dns", "gkm", "evs", "sockets", "tlsedge", "mxedge", "mxedge-platform"}

// The staged sidecar services whose SLO burn each wave reads first (D-OPS-9), in the wave's order.
var rolloutBurnGatedServices = []string{"dns", "gkm", "evs", "sockets", "tlsedge", "mxedge", "mxedge-platform"}

// The services each release deploys once, at 100%: those whose running versions cannot be sampled, smtpedge
// on its two sending hosts (D-OPS-11), and each edge host's dns signer, one host at a time in name order, with no NS
// edge named here (owner decision 809).
var rolloutSinglePassServices = []string{"gossip", "alt", "proxy", "smtpedge", "dnssigner-edge-a", "dnssigner-edge-b"}

// The signers' services the harness's services.yml runs by default, in the order it lists them.
var rolloutConfigSigners = []string{"dnssigner-edge-b", "dnssigner-edge-a"}

// The rollout's first event: the signers read from services.yml before anything deploys.
const rolloutConfigServicesEvent = "warpctl\tls\tconfig-services\tmain"

// The single pass's sidecar services whose SLO burn the last wave reads with the staged ones (D-OPS-9).
var rolloutSinglePassBurnGatedServices = []string{"smtpedge"}

// Assert the complete cumulative rollout order, zero convergence timeout on
// every deploy, every only-older boundary, and the single pass for services
// whose running versions cannot be sampled.
func TestRolloutUsesOnlyOlderOnlyForSampleableServicesAcrossEveryWave(t *testing.T) {
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}

	expected := []string{
		rolloutConfigServicesEvent,
		"warpctl\tls\tversions\tmain\t--sample",
		"message\tmain[0%] services: ```sample-1```",
		deployEvent("config-updater", 100, false),
		deployMessage("config-updater", 100, false),
		deployEvent("grafana", 100, true),
		deployMessage("grafana", 100, true),
	}
	for _, percent := range []int{25, 50, 75, 100} {
		// D-OPS-9: each wave reads the sidecar services' burn before it deploys
		for _, service := range rolloutBurnGatedServices {
			expected = append(expected, "check-burn\t--service="+service)
		}
		if percent == 100 {
			// the last wave deploys the single pass too, so it reads that pass's sidecar services
			for _, service := range rolloutSinglePassBurnGatedServices {
				expected = append(expected, "check-burn\t--service="+service)
			}
		}
		for _, service := range rolloutStagedServices {
			onlyOlder := service != "lb"
			expected = append(
				expected,
				deployEvent(service, percent, onlyOlder),
				deployMessage(service, percent, onlyOlder),
			)
		}
		if percent == 100 {
			// with no zone held, no signer waits on the stop rule
			for _, service := range rolloutSinglePassServices {
				expected = append(
					expected,
					deployEvent(service, 100, false),
					deployMessage(service, 100, false),
				)
			}
		}
		sampleIndex := percent/25 + 1
		expected = append(
			expected,
			"warpctl\tls\tversions\tmain\t--sample",
			fmt.Sprintf("message\tmain[%d%%] services: ```sample-%d```", percent, sampleIndex),
		)
		if percent < 100 {
			expected = append(expected, "sleep\t60")
		}
	}

	if strings.Join(result.events, "\n") != strings.Join(expected, "\n") {
		t.Fatalf(
			"rollout events differ\ngot:\n%s\nwant:\n%s",
			strings.Join(result.events, "\n"),
			strings.Join(expected, "\n"),
		)
	}
}

// Prove observed and mid-wave deploy failures preserve their code and stop at
// the failed command, before its success message or the next service.
func TestRolloutDeployFailureStopsImmediately(t *testing.T) {
	tests := []struct {
		service  string
		percent  int
		exitCode int
	}{
		{service: "config-updater", percent: 100, exitCode: 37},
		{service: "mmm", percent: 25, exitCode: 43},
		{service: "lb", percent: 50, exitCode: 38},
		{service: "proxy", percent: 100, exitCode: 39},
		{service: "gossip", percent: 100, exitCode: 40},
		{service: "alt", percent: 100, exitCode: 42},
	}
	for _, test := range tests {
		result := runRollout(
			t,
			"FAIL_SERVICE="+test.service,
			fmt.Sprintf("FAIL_PERCENT=%d", test.percent),
			fmt.Sprintf("FAIL_CODE=%d", test.exitCode),
		)
		if result.exitCode != test.exitCode {
			t.Errorf(
				"%s %d%% failure exit = %d, want %d; output=%s",
				test.service,
				test.percent,
				result.exitCode,
				test.exitCode,
				result.output,
			)
			continue
		}
		expectedLast := deployEvent(test.service, test.percent, test.service == "mmm")
		if len(result.events) == 0 {
			t.Errorf("%s %d%% failure recorded no events", test.service, test.percent)
			continue
		}
		if result.events[len(result.events)-1] != expectedLast {
			t.Errorf(
				"%s %d%% failure last event = %q, want %q; all=%v",
				test.service,
				test.percent,
				result.events[len(result.events)-1],
				expectedLast,
				result.events,
			)
		}
	}
}

// Pin both new service images to the versioned Server Makefiles before the
// canonical rollout is entered. The Server repository separately tests that
// those Makefiles produce the binary copied by each Dockerfile.
func TestRunBuildsAltAndGossipContainersBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	if rolloutAt < 0 {
		t.Fatal("run.sh does not enter the canonical rollout")
	}

	for _, service := range []string{"gossip", "alt"} {
		buildBlock := fmt.Sprintf(
			"(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/%s/Makefile)\nerror_trap 'warpctl build %s'",
			service,
			service,
		)
		buildAt := strings.Index(runSource, buildBlock)
		if buildAt < 0 {
			t.Errorf("run.sh is missing the checked %s image build", service)
			continue
		}
		if buildAt > rolloutAt {
			t.Errorf("run.sh builds %s after deployment starts", service)
		}
	}
}

// The manager Makefile is intentionally named after its source directory,
// while the deployment configuration calls that service `app`.  Keep the
// versioned image alias explicit and before rollout so app can never be
// promoted from a nonexistent repository tag.
func TestRunPublishesManagerImageUnderAppServiceNameBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	if rolloutAt < 0 {
		t.Fatal("run.sh does not enter the canonical rollout")
	}

	managerBuild := `(cd $BUILD_HOME && warpctl build $BUILD_ENV web/manager/Makefile)`
	alias := `(cd $BUILD_HOME && warpctl import $BUILD_ENV "bringyour/${BUILD_ENV}-manager:${EXTERNAL_WARP_VERSION}" --service_name=app)`
	managerBuildAt := strings.Index(runSource, managerBuild)
	aliasAt := strings.Index(runSource, alias)
	if managerBuildAt < 0 || aliasAt < 0 {
		t.Fatalf("run.sh is missing manager build or app image alias")
	}
	if aliasAt <= managerBuildAt {
		t.Fatal("run.sh aliases the app image before building manager")
	}
	if aliasAt > rolloutAt {
		t.Fatal("run.sh aliases the app image after rollout starts")
	}
}

// The signers' one image is built, and published under each dnssigner-<host> service the env's services.yml runs,
// as warpctl ls config-services lists them, each import checkpointed under its own name, after the build and before
// the rollout starts, so no signer can be promoted from a tag nothing published; the bare name dnssigner, which no
// rollout class names, is never deployed from it. The dnsedge image and its two NS services are gone.
func TestRunPublishesTheSignerImageUnderEachSignerServiceBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	if rolloutAt < 0 {
		t.Fatal("run.sh does not enter the canonical rollout")
	}
	for _, service := range []string{"dns", "dnssigner"} {
		build := fmt.Sprintf("(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/%s/Makefile)\nerror_trap 'warpctl build %s'", service, service)
		buildAt := strings.Index(runSource, build)
		if buildAt < 0 || rolloutAt < buildAt {
			t.Fatalf("run.sh does not build the %s image before the rollout", service)
		}
	}
	signerBuildAt := strings.Index(runSource, "warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/dnssigner/Makefile")
	loop := "dns_signer_config_services=\"$(cd $BUILD_HOME && warpctl ls config-services $BUILD_ENV)\"\n" +
		"error_trap 'list the dns signers in services.yml'\n" +
		"for dns_signer_service in ${(f)dns_signer_config_services}; do\n" +
		"[[ \"$dns_signer_service\" == dnssigner-?* ]] || continue\n" +
		"if release_build \"image-$dns_signer_service\" \"$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-$dns_signer_service.json\"; then\n"
	loopAt := strings.Index(runSource, loop)
	alias := `(cd $BUILD_HOME && warpctl import $BUILD_ENV "bringyour/${BUILD_ENV}-dnssigner:${EXTERNAL_WARP_VERSION}" --service_name="$dns_signer_service")`
	aliasAt := strings.Index(runSource, alias)
	if loopAt < 0 || aliasAt < 0 {
		t.Fatalf("run.sh does not import the signer image under each signer service services.yml runs")
	}
	if loopAt < signerBuildAt || aliasAt < loopAt || rolloutAt < aliasAt {
		t.Errorf("run.sh imports the signers' image before it is built or after the rollout starts")
	}
	if !strings.Contains(runSource[aliasAt:], `release_image_receipt "$dns_signer_service"`) {
		t.Error("run.sh keeps no receipt of each signer's image")
	}
	services := rolloutImageServices(t)
	for _, service := range []string{"dns", "dnssigner-edge-a"} {
		if !slices.Contains(services, service) {
			t.Errorf("the images run.sh publishes leave out %s: %q", service, services)
		}
	}
	for _, retired := range []string{"dnssigner", "dnsedge", "dnsedge-1", "dnsedge-2"} {
		if slices.Contains(services, retired) {
			t.Errorf("%s counts as a service: %q", retired, services)
		}
	}
	if strings.Contains(runSource, "cli/dnsedge/") || strings.Contains(runSource, "-dnsedge:") {
		t.Error("run.sh still builds or imports the dnsedge image")
	}
}

// Keep new rollout services fail closed until their observation capability is
// classified explicitly.
func TestRolloutRejectsUnknownServiceBeforeWarpctl(t *testing.T) {
	result := runRollout(t, "SINGLE_SERVICE=unknown-service", "SINGLE_PERCENT=25")
	if result.exitCode != 64 {
		t.Fatalf("unknown service exit = %d, want 64; output=%s", result.exitCode, result.output)
	}
	if len(result.events) != 0 {
		t.Fatalf("unknown service reached an external boundary: %v", result.events)
	}
	if !strings.Contains(result.output, "Unknown rollout service classification: unknown-service") {
		t.Fatalf("unknown service diagnostic missing: %q", result.output)
	}
}

// Prove a failed post-wave observation cannot be labeled successful or allow
// the next wait and deployment wave to start.
func TestRolloutStatusSampleFailureStopsBeforeNextWave(t *testing.T) {
	result := runRollout(t, "FAIL_SAMPLE_INDEX=3", "FAIL_CODE=41")
	if result.exitCode != 41 {
		t.Fatalf("status failure exit = %d, want 41; output=%s", result.exitCode, result.output)
	}

	sampleEvent := "warpctl\tls\tversions\tmain\t--sample"
	sampleCount := 0
	sleepCount := 0
	for _, event := range result.events {
		if event == sampleEvent {
			sampleCount++
		}
		if event == "sleep\t60" {
			sleepCount++
		}
		if strings.HasPrefix(event, "message\tmain[50%] services:") {
			t.Errorf("failed 50%% sample emitted success message %q", event)
		}
		if event == deployEvent("lb", 75, false) {
			t.Errorf("failed 50%% sample advanced into the 75%% wave")
		}
	}
	if sampleCount != 3 || sleepCount != 1 {
		t.Fatalf("failed sample boundaries: samples=%d sleeps=%d, want 3 and 1; events=%v", sampleCount, sleepCount, result.events)
	}
	if result.events[len(result.events)-1] != sampleEvent {
		t.Fatalf("status failure last event = %q, want %q", result.events[len(result.events)-1], sampleEvent)
	}
}

// Pin the release entrypoint to the tested implementation, with immediate
// checks for both loading and invoking it.
func TestRunUsesCanonicalRolloutContract(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	if strings.Contains(runSource, "warpctl deploy") {
		t.Fatal("run.sh contains a deploy outside the canonical rollout wrapper")
	}
	required := `source "$BUILD_HOME/all/deploy-rollout.zsh"
    error_trap 'load warp service rollout'
    warp_rollout
    error_trap 'warp service rollout'`
	if !strings.Contains(runSource, required) {
		t.Fatal("run.sh does not source, invoke, and immediately check the canonical rollout")
	}
}

// Pin assignment before export so zsh preserves a failed Warpctl substitution
// for the immediately following error trap.
func TestRunPreservesWarpVersionLookupFailures(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	for _, masked := range []string{
		"export WARP_VERSION_BASE=`warpctl ls version`",
		"export WARP_VERSION_CODE=`warpctl ls version-code`",
		"export WARP_VERSION_BASE=$(warpctl ls version)",
		"export WARP_VERSION_CODE=$(warpctl ls version-code)",
	} {
		if strings.Contains(runSource, masked) {
			t.Errorf("run.sh masks Warpctl failure with %q", masked)
		}
	}
	for _, required := range []string{
		"WARP_VERSION_BASE=$(warpctl ls version)\nerror_trap 'warpctl version'\nexport WARP_VERSION_BASE",
		"WARP_VERSION_CODE=$(warpctl ls version-code)\nerror_trap 'warpctl version code'\nexport WARP_VERSION_CODE",
	} {
		if !strings.Contains(runSource, required) {
			t.Errorf("run.sh lacks checked Warp version lookup %q", required)
		}
	}
}

// §19.11's classes, ahead of each service's image, so landing an image cannot mean choosing one.
// mxedge's platform listener is staged as mxedge is (QD-243).
func TestRolloutClassesSidecarServices(t *testing.T) {
	for _, service := range []string{"evs", "gkm", "sockets", "dns", "tlsedge", "mxedge", "mxedge-platform"} {
		result := runRollout(t, "SINGLE_SERVICE="+service)
		if want := []string{deployEvent(service, 25, true), deployMessage(service, 25, true)}; result.exitCode != 0 || !slices.Equal(result.events, want) {
			t.Errorf("%s exit = %d, events = %q, want %q; output=%s", service, result.exitCode, result.events, want, result.output)
		}
	}
	result := runRollout(t, "SINGLE_SERVICE=smtpedge", "SINGLE_PERCENT=100")
	if want := []string{deployEvent("smtpedge", 100, false), deployMessage("smtpedge", 100, false)}; result.exitCode != 0 || !slices.Equal(result.events, want) {
		t.Errorf("smtpedge exit = %d, events = %q, want %q; output=%s", result.exitCode, result.events, want, result.output)
	}
}

// Each signer deploys its one host in one pass (owner decision 809). An NS edge's signer, one DNS_NS_SIGNERS names,
// waits on Q-OPS-5's stop rule while the release holds the zone (DNSEDGE_ROLLOUT=1): with nothing to read the canary
// and serials, a check that fails, or evidence that is not connect's at the release, it stops with nothing deployed;
// a passing check, or an operator's override by name, deploys it. A signer of an edge holding no NS, and every signer
// while the zone is not held, deploys with no check.
func TestRolloutDeploysEachSignerInOnePassAndHoldsTheNsEdgesOnTheStopRule(t *testing.T) {
	for _, unheld := range [][]string{
		{"SINGLE_SERVICE=dnssigner-edge-a", "DNSEDGE_ROLLOUT=1", "DNS_NS_SIGNERS=dnssigner-edge-b", "DNS_ROLLOUT_CHECK="},
		{"SINGLE_SERVICE=dnssigner-edge-b", "DNS_NS_SIGNERS=dnssigner-edge-b", "DNS_ROLLOUT_CHECK="},
	} {
		result := runRollout(t, append(unheld, "SINGLE_PERCENT=100")...)
		if want := []string{deployEvent(unheldService(unheld), 100, false), deployMessage(unheldService(unheld), 100, false)}; result.exitCode != 0 || !slices.Equal(result.events, want) {
			t.Errorf("%q: exit = %d, events = %q, want %q; output=%s", unheld, result.exitCode, result.events, want, result.output)
		}
	}
	held := []string{"SINGLE_SERVICE=dnssigner-edge-b", "SINGLE_PERCENT=100", "DNSEDGE_ROLLOUT=1", "DNS_NS_SIGNERS=dnssigner-edge-a dnssigner-edge-b"}
	for _, stopped := range [][]string{{"DNS_ROLLOUT_CHECK="}, {"DNS_ROLLOUT_CHECK=false"}, {"DNS_ROLLOUT_CHECK=true"}, {"DNS_ROLLOUT_CHECK=dns_legacy_status_receipt"}, {"DNS_ROLLOUT_CHECK=dns_rollout_receipt", "DNS_REPORTED_VERSION=old"}} {
		result := runRollout(t, append(slices.Clone(held), stopped...)...)
		if result.exitCode != 65 || len(result.events) != 0 {
			t.Errorf("an NS edge's signer with %q: exit = %d, events = %q, want 65 and nothing deployed", stopped, result.exitCode, result.events)
		}
	}
	for _, clean := range []string{"DNS_ROLLOUT_CHECK=dns_rollout_receipt", "ROLLOUT_STOP_OVERRIDE=dnssigner-edge-b"} {
		result := runRollout(t, append(slices.Clone(held), clean)...)
		if want := []string{deployEvent("dnssigner-edge-b", 100, false), deployMessage("dnssigner-edge-b", 100, false)}; result.exitCode != 0 || !slices.Equal(result.events, want) {
			t.Errorf("an NS edge's signer with %s: exit = %d, events = %q, want %q; output=%s", clean, result.exitCode, result.events, want, result.output)
		}
	}
}

// The service a single run deploys.
func unheldService(environment []string) string {
	for _, variable := range environment {
		if service, ok := strings.CutPrefix(variable, "SINGLE_SERVICE="); ok {
			return service
		}
	}
	return ""
}

// A class this function cannot honor fails closed. The bare names dnssigner and dnsedge name no service, since
// each signer is a service of its own, dnssigner-<host>, and dnsedge runs in connect's blocks; the retired dnsedge-1
// and dnsedge-2 are no service either.
func TestRolloutRefusesAServiceWithoutAClass(t *testing.T) {
	for _, service := range []string{"dnssigner", "dnsedge", "dnsedge-1", "dnsedge-2", "not-a-service"} {
		result := runRollout(t, "SINGLE_SERVICE="+service)
		if result.exitCode != 64 || len(result.events) != 0 {
			t.Errorf("%s exit = %d, events = %q, want 64 and nothing deployed", service, result.exitCode, result.events)
		}
		if !strings.Contains(result.output, "Unknown rollout service classification: "+service) {
			t.Errorf("%s output = %q", service, result.output)
		}
	}
}

// The services run.sh publishes images for, by the name warpctl deploys. An image run.sh imports under
// other service names is deployed under those alone: web/manager's as app
// (TestRunPublishesManagerImageUnderAppServiceNameBeforeRollout), and dnssigner's as each dnssigner-<host> service
// services.yml runs, which stand here as the harness's signers
// (TestRunPublishesTheSignerImageUnderEachSignerServiceBeforeRollout).
func rolloutImageServices(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	imported := map[string][]string{}
	for _, match := range regexp.MustCompile(`(?m)^[^#\n]*warpctl import \$BUILD_ENV "bringyour/\$\{BUILD_ENV\}-([^:"]+):\$\{EXTERNAL_WARP_VERSION\}" --service_name=([^ )\n]+)`).FindAllStringSubmatch(string(data), -1) {
		if match[2] == `"$dns_signer_service"` {
			// imported under each signer services.yml runs
			imported[match[1]] = append(imported[match[1]], slices.Sorted(slices.Values(rolloutConfigSigners))...)
			continue
		}
		imported[match[1]] = append(imported[match[1]], match[2])
	}
	services := []string{}
	for _, match := range regexp.MustCompile(`(?m)^[^#\n]*warpctl build \$BUILD_ENV [^ ]*/([^/ ]+)/Makefile`).FindAllStringSubmatch(string(data), -1) {
		if names, ok := imported[match[1]]; ok {
			services = append(services, names...)
		} else {
			services = append(services, match[1])
		}
	}
	if len(services) == 0 {
		t.Fatal("run.sh builds no images, so this test reads nothing")
	}
	return services
}

// An image with no class would exit 64 in the middle of a production rollout, after every build
// has passed. This stops it at the change that adds the image.
func TestEveryImageRunShBuildsHasARolloutClass(t *testing.T) {
	for _, service := range rolloutImageServices(t) {
		// an NS edge's signer's stop rule reads clean here, so the run shows its class alone
		if result := runRollout(t, "SINGLE_SERVICE="+service, "DNS_ROLLOUT_CHECK=dns_rollout_receipt"); result.exitCode != 0 {
			t.Errorf("%s has an image and no class: exit %d; output=%s", service, result.exitCode, result.output)
		}
	}
}

// A service named in a wave with no image fails every release at that service, so a class landing
// early must not bring its name into the lists with it.
func TestRolloutDeploysOnlyServicesWithImages(t *testing.T) {
	images := rolloutImageServices(t)
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	for _, event := range result.events {
		fields := strings.Split(event, "\t")
		if len(fields) > 3 && fields[0] == "warpctl" && fields[1] == "deploy" && !slices.Contains(images, fields[3]) {
			t.Errorf("the rollout deploys %s, and run.sh builds no image for it", fields[3])
		}
	}
}

// §19.11's staged list, which each sidecar service joins with its image and block (plan-OPS-small-readings
// #12): the services each wave deploys keep that list's order, and with every block of §19.11's list landed,
// the waves deploy the list whole, mxedge's platform listener after the router (QD-243).
func TestRolloutStagesServicesInTheDesignOrder(t *testing.T) {
	designOrder := []string{"mmm", "lb", "taskworker", "api", "connect", "web", "app", "mcp", "dns", "gkm", "evs", "sockets", "tlsedge", "mxedge", "mxedge-platform"}
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	for _, percent := range []int{25, 50, 75, 100} {
		wave := []string{}
		for _, event := range result.events {
			fields := strings.Split(event, "\t")
			if len(fields) > 5 && fields[1] == "deploy" && fields[5] == fmt.Sprintf("--percent=%d", percent) && slices.Contains(designOrder, fields[3]) {
				wave = append(wave, fields[3])
			}
		}
		next := 0
		for _, service := range wave {
			index := slices.Index(designOrder, service)
			if index < next {
				t.Errorf("the %d%% wave deploys %q, out of §19.11's order %q", percent, wave, designOrder)
				break
			}
			next = index + 1
		}
		if !slices.Equal(wave, designOrder) {
			t.Errorf("the %d%% wave deploys %q, want §19.11's whole list %q", percent, wave, designOrder)
		}
	}
}

// A full release deploys the signers once, at its end, one host at a time: the edges holding no NS first, in name
// order, then the NS edges' in DNS_NS_SIGNERS's order, each after the stop rule reads clean while the zone is held;
// a check that fails before an NS edge's signer stops the release there, everything before it deployed.
func TestRolloutDeploysTheSignersLastAndTheNsEdgesAfterTheStopRule(t *testing.T) {
	held := []string{"DNSEDGE_ROLLOUT=1", "CONFIG_SERVICES=api connect dnssigner-edge-d dnssigner-edge-b dns dnssigner-edge-a dnssigner-edge-c", "DNS_NS_SIGNERS=dnssigner-edge-c dnssigner-edge-a"}
	result := runRollout(t, held...)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	signers := []string{}
	checks := 0
	lastWaveCheck := -1
	for index, event := range result.events {
		fields := strings.Split(event, "\t")
		if fields[0] == "dns-check" {
			checks++
			if want := "dns-check\t--service=connect\t--expected-version=2026.9.3+1036806790"; event != want {
				t.Errorf("the stop rule ran as %q, want %q", event, want)
			}
			lastWaveCheck = index
		}
		if len(fields) > 3 && fields[0] == "warpctl" && fields[1] == "deploy" && strings.HasPrefix(fields[3], "dnssigner-") {
			signers = append(signers, fields[3])
			ns := fields[3] == "dnssigner-edge-c" || fields[3] == "dnssigner-edge-a"
			if ns != (lastWaveCheck == index-1) {
				t.Errorf("%s deploys at %d, the stop rule last read at %d", fields[3], index, lastWaveCheck)
			}
		}
	}
	if want := []string{"dnssigner-edge-b", "dnssigner-edge-d", "dnssigner-edge-c", "dnssigner-edge-a"}; !slices.Equal(signers, want) {
		t.Errorf("the signers deploy in the order %q, want %q", signers, want)
	}
	// three connect waves after the first, then the two NS edges' signers
	if checks != 5 {
		t.Errorf("the stop rule read %d times, want 5", checks)
	}
	// the check before the second NS edge's signer fails: the first stands, the second waits
	stopped := runRollout(t, append(slices.Clone(held), "DNS_CHECK_AT=5")...)
	if stopped.exitCode != 65 || !slices.Contains(stopped.events, deployEvent("dnssigner-edge-c", 100, false)) || slices.Contains(stopped.events, deployEvent("dnssigner-edge-a", 100, false)) {
		t.Errorf("a failed check before the second NS edge's signer: exit = %d, events %q", stopped.exitCode, stopped.events)
	}
	for _, event := range stopped.events {
		if strings.HasPrefix(event, "message\tmain[100%] services:") {
			t.Errorf("the release went on past the stop: %s", event)
		}
	}
}

// Every connect wave holds on Q-OPS-5's stop rule while the release holds the zone (owner decision 810; QD-1458's
// twelfth answer): before the first wave the canary alone, connect's whole check, through SLO_BURN_CHECK, since no
// block is at the release yet; before each later wave the release's blocks serving clean, through DNS_ROLLOUT_CHECK.
// A hold stops its wave before any of it deploys, the waves before it standing; an override by name passes it; and
// with the zone not held no connect wave reads either.
func TestRolloutHoldsEveryConnectWaveWhileTheZoneIsHeld(t *testing.T) {
	held := []string{"DNSEDGE_ROLLOUT=1", "DNS_NS_SIGNERS=dnssigner-edge-b"}
	result := runRollout(t, held...)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	firstWave := slices.Index(result.events, deployEvent("mmm", 25, true))
	connectCanary := slices.Index(result.events, "check-burn\t--service=connect")
	if connectCanary < 0 || firstWave < connectCanary {
		t.Errorf("the first wave deploys at %d, connect's canary is read at %d", firstWave, connectCanary)
	}
	for _, percent := range []int{50, 75, 100} {
		waveAt := slices.Index(result.events, deployEvent("mmm", percent, true))
		previousConnect := slices.Index(result.events, deployEvent("connect", percent-25, true))
		check := -1
		for index := previousConnect; 0 <= index && index < waveAt; index++ {
			if result.events[index] == "dns-check\t--service=connect\t--expected-version=2026.9.3+1036806790" {
				check = index
			}
		}
		if check < 0 {
			t.Errorf("the %d%% wave deploys at %d with no stop rule read since connect's last wave", percent, waveAt)
		}
	}
	// a hold before the 50% wave stops it whole
	stopped := runRollout(t, append(slices.Clone(held), "DNS_CHECK_AT=1")...)
	if stopped.exitCode != 65 || !strings.Contains(stopped.output, "the 50% wave stops: connect") || !slices.Contains(stopped.events, deployEvent("connect", 25, true)) {
		t.Fatalf("a hold before the 50%% wave: exit = %d; output=%s", stopped.exitCode, stopped.output)
	}
	for _, event := range stopped.events {
		if strings.Contains(event, "--percent=50") {
			t.Errorf("the held wave deployed: %s", event)
		}
	}
	// connect's canary unreadable stops the first wave, nothing deployed
	unread := runRollout(t, append(slices.Clone(held), "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(rolloutBurnGatedServices, " "))...)
	if unread.exitCode != 65 || !strings.Contains(unread.output, "connect waits: no SLO_BURN_CHECK reads its SLO burn") {
		t.Fatalf("connect's canary unread: exit = %d; output=%s", unread.exitCode, unread.output)
	}
	for _, event := range unread.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tmmm") {
			t.Errorf("a wave deployed with connect's canary unread: %s", event)
		}
	}
	overridden := runRollout(t, append(slices.Clone(held), "DNS_ROLLOUT_CHECK=", "ROLLOUT_STOP_OVERRIDE=connect dnssigner-edge-b")...)
	if overridden.exitCode != 0 || !slices.Contains(overridden.events, deployEvent("connect", 100, true)) {
		t.Errorf("connect overridden: exit = %d; output=%s", overridden.exitCode, overridden.output)
	}
	plain := runRollout(t)
	for _, event := range plain.events {
		if strings.HasPrefix(event, "dns-check") || event == "check-burn\t--service=connect" {
			t.Errorf("a release not holding the zone read %s", event)
		}
	}
}

// The signers' list is read and trusted before anything deploys: a services.yml that cannot be listed stops the
// release with its code, a DNS_NS_SIGNERS name services.yml does not run, or one given twice, fails closed with 64,
// and a release holding the zone with signers and no DNS_NS_SIGNERS waits with 65, since an NS edge's signer would
// deploy unheld.
func TestRolloutRefusesASignerListItCannotTrust(t *testing.T) {
	for _, c := range []struct {
		environment []string
		code        int
	}{
		{environment: []string{"FAIL_CONFIG_SERVICES=43"}, code: 43},
		{environment: []string{"DNS_NS_SIGNERS=dnssigner-edge-z"}, code: 64},
		{environment: []string{"DNS_NS_SIGNERS=dnssigner-edge-a dnssigner-edge-a"}, code: 64},
		{environment: []string{"DNSEDGE_ROLLOUT=1"}, code: 65},
	} {
		result := runRollout(t, c.environment...)
		if result.exitCode != c.code {
			t.Errorf("%q: exit = %d, want %d; output=%s", c.environment, result.exitCode, c.code, result.output)
		}
		for _, event := range result.events {
			if strings.HasPrefix(event, "warpctl\tdeploy") || strings.HasPrefix(event, "message") {
				t.Errorf("%q: the release went on: %s", c.environment, event)
			}
		}
	}
	// with no signer in services.yml the zone may be held with no DNS_NS_SIGNERS
	if result := runRollout(t, "DNSEDGE_ROLLOUT=1", "CONFIG_SERVICES=api connect"); result.exitCode != 0 {
		t.Errorf("no signers: exit = %d; output=%s", result.exitCode, result.output)
	}
}

// D-OPS-9's stop: a burn read before a wave stops that wave, and only that, before any of it deploys, the
// waves before it standing.
func TestRolloutBurnStopsTheNextWaveAndOnlyThat(t *testing.T) {
	// the burn read of the 50% wave's third gated service, evs
	result := runRollout(t, fmt.Sprintf("BURN_AT_CHECK=%d", len(rolloutBurnGatedServices)+3))
	if result.exitCode != 65 {
		t.Fatalf("rollout exit = %d, want 65; output=%s", result.exitCode, result.output)
	}
	if !slices.Contains(result.events, deployEvent("mxedge-platform", 25, true)) {
		t.Errorf("the 25%% wave before the burn did not deploy: %q", result.events)
	}
	for _, event := range result.events {
		if strings.Contains(event, "--percent=50") || strings.Contains(event, "--percent=75") {
			t.Errorf("the stopped wave deployed: %s", event)
		}
	}
	if last := result.events[len(result.events)-1]; last != "check-burn\t--service=evs" {
		t.Errorf("the rollout went on past the burn: %s", last)
	}
	if !strings.Contains(result.output, "the 50% wave stops: evs") {
		t.Errorf("output = %q", result.output)
	}
}

// A burn nothing can read stops the first wave, nothing deployed; an operator's override by name passes
// the stop and is posted.
func TestRolloutUnknownBurnStopsAndAnOverridePassesLogged(t *testing.T) {
	result := runRollout(t, "SLO_BURN_CHECK=")
	if result.exitCode != 65 || !strings.Contains(result.output, "dns waits: no SLO_BURN_CHECK reads its SLO burn") {
		t.Fatalf("unknown: exit = %d; output=%s", result.exitCode, result.output)
	}
	for _, event := range result.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tmmm") {
			t.Errorf("a wave deployed with its burn unread: %s", event)
		}
	}
	// an override names one service: the others still stop the wave
	result = runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE=dns")
	if result.exitCode != 65 || !strings.Contains(result.output, "gkm waits: no SLO_BURN_CHECK reads its SLO burn") {
		t.Fatalf("one override: exit = %d; output=%s", result.exitCode, result.output)
	}
	result = runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(append(slices.Clone(rolloutBurnGatedServices), rolloutSinglePassBurnGatedServices...), " "))
	if result.exitCode != 0 {
		t.Fatalf("override: exit = %d; output=%s", result.exitCode, result.output)
	}
	for _, service := range rolloutBurnGatedServices {
		overrides := 0
		for _, event := range result.events {
			if event == "message\tmain "+service+": the SLO burn stop is overridden by name" {
				overrides++
			}
		}
		if overrides != 4 || !slices.Contains(result.events, deployEvent(service, 100, true)) {
			t.Errorf("override: %d overrides posted for %s, events %q", overrides, service, result.events)
		}
	}
}

// Only the sidecar's services are gated: a release with none of them in its waves reads no burn.
func TestRolloutGatesOnlyTheSidecarServices(t *testing.T) {
	result := runRollout(t, "SINGLE_SERVICE=api")
	for _, event := range result.events {
		if strings.HasPrefix(event, "check-burn") {
			t.Errorf("a single deploy read a burn: %s", event)
		}
	}
	gated := runRollout(t)
	checks := 0
	for _, event := range gated.events {
		if strings.HasPrefix(event, "check-burn") {
			checks++
			service := strings.TrimPrefix(event, "check-burn\t--service=")
			if !slices.Contains(rolloutBurnGatedServices, service) && !slices.Contains(rolloutSinglePassBurnGatedServices, service) {
				t.Errorf("a burn read for %s", event)
			}
		}
	}
	if want := 4*len(rolloutBurnGatedServices) + len(rolloutSinglePassBurnGatedServices); checks != want {
		t.Errorf("%d burn reads, want %d, each gated service once a wave it is in", checks, want)
	}
}

// smtpedge deploys once, in the last wave's single pass, ahead of the signers, and never in a staged wave
// or with --only-older (D-OPS-11). Its burn is read before the last wave, with the staged services', so a
// burning or unreadable smtpedge stops that wave before any of it deploys, the earlier waves standing
// (D-OPS-9), and an override by name passes it.
func TestRolloutDeploysSmtpEdgeOnceBehindItsBurn(t *testing.T) {
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	deploys := []int{}
	burnReads := []int{}
	firstLastWaveDeploy := -1
	signerAt := -1
	for index, event := range result.events {
		if event == deployEvent("smtpedge", 100, false) {
			deploys = append(deploys, index)
		} else if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tsmtpedge\t") {
			t.Errorf("smtpedge deployed outside its one pass: %s", event)
		}
		if event == "check-burn\t--service=smtpedge" {
			burnReads = append(burnReads, index)
		}
		if firstLastWaveDeploy < 0 && event == deployEvent("mmm", 100, true) {
			firstLastWaveDeploy = index
		}
		if signerAt < 0 && event == deployEvent(rolloutSinglePassServices[4], 100, false) {
			signerAt = index
		}
	}
	if len(deploys) != 1 || len(burnReads) != 1 {
		t.Fatalf("smtpedge deploys at %v, its burn is read at %v, want once each", deploys, burnReads)
	}
	if !(burnReads[0] < firstLastWaveDeploy && firstLastWaveDeploy < deploys[0] && deploys[0] < signerAt) {
		t.Errorf("burn read at %d, the last wave starts at %d, smtpedge deploys at %d, the first signer at %d", burnReads[0], firstLastWaveDeploy, deploys[0], signerAt)
	}

	// its burn is the last read of the last wave
	burning := runRollout(t, fmt.Sprintf("BURN_AT_CHECK=%d", 4*len(rolloutBurnGatedServices)+1))
	if burning.exitCode != 65 || !strings.Contains(burning.output, "the 100% wave stops: smtpedge") {
		t.Fatalf("burning: exit = %d; output=%s", burning.exitCode, burning.output)
	}
	if !slices.Contains(burning.events, deployEvent("mxedge-platform", 75, true)) {
		t.Errorf("the 75%% wave before the burn did not deploy: %q", burning.events)
	}
	for _, event := range burning.events {
		if strings.Contains(event, "--percent=100") && !strings.Contains(event, "\tconfig-updater\t") && !strings.Contains(event, "\tgrafana\t") {
			t.Errorf("the stopped wave deployed: %s", event)
		}
	}

	// an override of every staged service still leaves smtpedge's unread burn to stop the last wave
	unread := runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(rolloutBurnGatedServices, " "))
	if unread.exitCode != 65 || !strings.Contains(unread.output, "smtpedge waits: no SLO_BURN_CHECK reads its SLO burn") {
		t.Fatalf("unread: exit = %d; output=%s", unread.exitCode, unread.output)
	}
	if slices.Contains(unread.events, deployEvent("smtpedge", 100, false)) || slices.Contains(unread.events, deployEvent("mmm", 100, true)) {
		t.Errorf("the last wave deployed with smtpedge's burn unread: %q", unread.events)
	}
	overridden := runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(append(slices.Clone(rolloutBurnGatedServices), rolloutSinglePassBurnGatedServices...), " "))
	if overridden.exitCode != 0 || !slices.Contains(overridden.events, deployEvent("smtpedge", 100, false)) ||
		!slices.Contains(overridden.events, "message\tmain smtpedge: the SLO burn stop is overridden by name") {
		t.Errorf("overridden: exit = %d, events %q; output=%s", overridden.exitCode, overridden.events, overridden.output)
	}
}

// run.sh builds smtpedge's image from server/cli/smtpedge before the rollout starts, so the single pass never
// promotes a tag nothing published.
func TestRunBuildsTheSmtpEdgeImageBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	buildAt := strings.Index(runSource, "(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/smtpedge/Makefile)\nerror_trap 'warpctl build smtpedge'")
	if rolloutAt < 0 || buildAt < 0 || rolloutAt < buildAt {
		t.Fatalf("run.sh does not build the smtpedge image before the rollout: build at %d, rollout at %d", buildAt, rolloutAt)
	}
	if !slices.Contains(rolloutImageServices(t), "smtpedge") {
		t.Error("the images run.sh publishes leave out smtpedge")
	}
}
