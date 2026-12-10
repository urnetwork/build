// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"crypto/sha256"
	"encoding/base64"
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
fake_home="$5"
: > "$event_log"

# The validator-idle gate reads its Grafana credential from WARP_HOME's vault.
# Point it at a fixture so no test can read a deployment vault.
export WARP_HOME="$fake_home"
unset WARP_VAULT_HOME
if [[ "${FAKE_VAULT:-present}" = present ]]; then
    mkdir -p "$fake_home/vault/main"
    print -r -- "grafana:
  admin_password: '$FAKE_PASSWORD'" > "$fake_home/vault/main/grafana.yml"
fi
# This release's image receipts, as release_image_receipt stores them: the
# rollout pins each image to its receipt's SHA-256 (rolloutImageDigest).
# FAKE_MISSING_RECEIPT names a service whose image the release did not record.
receipts="$fake_home/.release-checkpoints/2026.9.3-1036806790"
mkdir -p "$receipts"
for receipt_service in config-updater grafana mmm lb taskworker api connect web app mcp proxy gossip; do
    [[ "$receipt_service" = "${FAKE_MISSING_RECEIPT:-}" ]] && continue
    printf '{"fixture":"image index of %s"}' "$receipt_service" > "$receipts/image-$receipt_service.json"
done

# The build machine's chip signs each image pin (release_image_pin_signatures).
# The fake chip tool counts its signatures, keeps each line it signed, and
# answers with a signature-sized base64 string; FAKE_CHIPSIGN=fail makes it
# fail and FAKE_CHIPSIGN=short answer something too short. FAKE_NO_CHIP=1
# leaves the chip unset. FAKE_SIGNED_PIN names a service whose pin a run
# signed already.
print -r -- 0 > "$fake_home/chipsign-count"
: > "$fake_home/chipsign-statements"
cat > "$fake_home/chipsign" <<'CHIPSIGN'
#!/bin/zsh
home="${0:h}"
read count < "$home/chipsign-count"
print -r -- $(( count + 1 )) > "$home/chipsign-count"
cat >> "$home/chipsign-statements"
if [[ "$*" != "sign --key $home/build.chipkey --key-id f16e7e1d7bd53451 --reason Pin "* ]]; then
    print -u2 -r -- "unexpected chip arguments: $*"
    exit 2
fi
case "${FAKE_CHIPSIGN:-ok}" in
    fail) exit 1 ;;
    short) print -r -- AAAA ;;
    *) printf '%06170d' 0 | tr 0 A; print -r -- '==' ;;
esac
CHIPSIGN
chmod 0700 "$fake_home/chipsign"
if [[ "${FAKE_NO_CHIP:-}" != 1 ]]; then
    export BUILD_CHIPSIGN="$fake_home/chipsign" BUILD_CHIP_KEY="$fake_home/build.chipkey" BUILD_CHIP_KEY_ID=f16e7e1d7bd53451
fi
if [[ -n "${FAKE_SIGNED_PIN:-}" ]]; then
    print -r -- "urnetwork-signatures 1
ml-dsa-87 f16e7e1d7bd53451 signed-by-an-earlier-run" > "$receipts/image-$FAKE_SIGNED_PIN.pin.sigs"
fi

clock_file="$fake_home/clock"
rpc_count_file="$fake_home/rpc-count"
grafana_count_file="$fake_home/grafana-count"
fake_start="${FAKE_CLOCK_START:-1796800000}"
print -r -- "$fake_start" > "$clock_file"
print -r -- 0 > "$rpc_count_file"
print -r -- 0 > "$grafana_count_file"

record_event() {
    printf '%s' "$1" >> "$event_log"
    shift
    for argument in "$@"; do
        printf '\t%s' "$argument" >> "$event_log"
    done
    printf '\n' >> "$event_log"
}

warpctl() {
    # the line a pin's signature covers, as warpctl image-pin prints it
    if [[ "$1" = image-pin ]]; then
        printf 'urnetwork-image-pin 1 %s %s %s %s\n' "$2" "$3" "$4" "$5"
        return 0
    fi
    record_event warpctl "$@"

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

# The fake clock moves only when something sleeps.
fake_now() {
    local now
    read now < "$clock_file"
    print -r -- "$now"
}

sleep() {
    record_event sleep "$1"
    print -r -- $(( $(fake_now) + $1 )) > "$clock_file"
}

date() {
    if [[ "$*" != "-u +%s" ]]; then
        record_event date "$@"
        return 2
    fi
    fake_now
}

# The fake chain starts FAKE_INTO blocks into native epoch 26833 (whose
# boundary is block 9683362) and makes a block every 12 fake seconds.
fake_head() {
    print -r -- $(( 9423802 + 360 * 721 + ${FAKE_INTO:-150} + ($(fake_now) - fake_start) / 12 ))
}

# The fake validator finalizes each native epoch's intent FAKE_FINALIZE blocks
# after its boundary; before that its newest intent is the previous epoch's,
# applied. FAKE_GRAFANA shapes its health gauges.
fake_gauges() {
    local -i now head offset epoch left into intent_epoch intent_status sample progress=1
    local host=validator-host sample_host=validator-host extra=""
    now=$(fake_now)
    head=$(fake_head)
    offset=$(( head - 9423802 ))
    epoch=$(( 26111 + (offset + 359) / 360 ))
    left=$(( (360 - offset % 360) % 360 ))
    into=$(( 360 - left ))
    if (( into >= ${FAKE_FINALIZE:-100} )); then
        intent_epoch=$epoch
        intent_status=2
    else
        intent_epoch=$(( epoch - 1 ))
        intent_status=3
    fi
    sample=$(( now - 30 ))
    case "${FAKE_GRAFANA:-ok}" in
        stale) sample=$(( now - 900 )) ;;
        twohosts) extra=",{\"metric\":{\"__name__\":\"urnetwork_sn_validator_intent_status\",\"env\":\"main\",\"host\":\"standby-host\"},\"value\":[$now,\"2\"]}" ;;
        splithosts) sample_host=standby-host ;;
    esac
    if [[ "${FAKE_GRAFANA:-ok}" = notok || "${FAKE_GRAFANA:-ok}" = nointent ]]; then
        [[ "${FAKE_GRAFANA:-ok}" = notok ]] && progress=0
        printf '{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"urnetwork_sn_validator_progress_ok","env":"main","host":"%s"},"value":[%d,"%d"]},{"metric":{"__name__":"urnetwork_sn_validator_sample_timestamp_seconds","env":"main","host":"%s"},"value":[%d,"%d.25"]}]}}\n' \
            "$host" "$now" "$progress" "$sample_host" "$now" "$sample"
        return 0
    fi
    printf '{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"urnetwork_sn_validator_intent_status","env":"main","host":"%s","job":"node"},"value":[%d,"%d"]},{"metric":{"__name__":"urnetwork_sn_validator_intent_native_epoch","env":"main","host":"%s","job":"node"},"value":[%d,"%d"]},{"metric":{"__name__":"urnetwork_sn_validator_progress_ok","env":"main","host":"%s","job":"node"},"value":[%d,"%d"]},{"metric":{"__name__":"urnetwork_sn_validator_sample_timestamp_seconds","env":"main","host":"%s","job":"node"},"value":[%d,"%d.388"]}%s]}}\n' \
        "$host" "$now" "$intent_status" "$host" "$now" "$intent_epoch" "$host" "$now" "$progress" "$sample_host" "$now" "$sample" "$extra"
}

# The gate's two external reads. Grafana must receive the credential on
# stdin as curl config, never in an argument.
curl() {
    local url="${@[-1]}" argument config
    local -i calls
    case "$url" in
        https://lite.chain.opentensor.ai)
            record_event curl rpc
            read calls < "$rpc_count_file"
            (( calls += 1 ))
            print -r -- "$calls" > "$rpc_count_file"
            if [[ "${FAKE_RPC:-ok}" = fail ]] && (( calls <= ${FAKE_RPC_FAIL_CALLS:-1000000} )); then
                return 7
            fi
            if [[ "${FAKE_RPC:-ok}" = garbage ]]; then
                print -r -- '{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"busy"}}'
                return 0
            fi
            printf '{"jsonrpc":"2.0","result":"0x%x","id":1}\n' "$(fake_head)"
            ;;
        https://main-grafana.bringyour.com/api/datasources/proxy/uid/warp-mimir/api/v1/query)
            config=$(cat)
            for argument in "$@"; do
                if [[ "$argument" = *"$FAKE_PASSWORD"* || "$argument" = *"$FAKE_AUTH"* ]]; then
                    record_event curl grafana credential-in-argument
                    return 22
                fi
            done
            if [[ "$config" != "header = \"Authorization: Basic $FAKE_AUTH\"" ]]; then
                record_event curl grafana bad-auth
                return 22
            fi
            if [[ "$*" != *'query={__name__=~"urnetwork_sn_validator_(intent_status|intent_native_epoch|progress_ok|sample_timestamp_seconds)",env="main"}'* ]]; then
                record_event curl grafana bad-query
                return 22
            fi
            record_event curl grafana
            read calls < "$grafana_count_file"
            (( calls += 1 ))
            print -r -- "$calls" > "$grafana_count_file"
            case "${FAKE_GRAFANA:-ok}" in
                fail)
                    if (( calls <= ${FAKE_GRAFANA_FAIL_CALLS:-1000000} )); then
                        return 22
                    fi
                    ;;
                error)
                    print -r -- '{"status":"error","errorType":"bad_data","error":"parse error"}'
                    return 0
                    ;;
            esac
            fake_gauges
            ;;
        *)
            record_event curl unexpected "$url"
            return 2
            ;;
    esac
}

BUILD_ENV=main
BUILD_HOME="$build_home"
WARP_VERSION=2026.9.3+1036806790
EXTERNAL_WARP_VERSION=2026.9.3-1036806790
STAGE_SECONDS=60

# Execute the exact source command used by run.sh. This catches entrypoint path
# regressions while every external rollout boundary remains a local fake.
eval "$rollout_source"
if [[ -n "${DEPLOYS:-}" ]]; then
    # service:percent[:preflight[:phase]] steps, in order
    for deploy in ${(s: :)DEPLOYS}; do
        warp_rollout_deploy "${(@s.:.)deploy}" || exit $?
    done
elif [[ -n "${SINGLE_SERVICE:-}" ]]; then
    warp_rollout_deploy "$SINGLE_SERVICE" "${SINGLE_PERCENT:-25}"
else
    warp_rollout
fi
`

// The fixture vault's Grafana admin password, and the basic credential the
// fake Grafana requires on curl's stdin.
const rolloutFixturePassword = "fixture-admin-password"

var rolloutFixtureAuth = base64.StdEncoding.EncodeToString([]byte("admin:" + rolloutFixturePassword))

// Events and output name the harness's home FAKE_HOME.
type rolloutResult struct {
	exitCode int
	events   []string
	output   string
	// the harness's home, where the release checkpoints are
	home string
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
	fakeHome := filepath.Join(tempDir, "home")
	if err := os.Mkdir(fakeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(
		"zsh",
		"-c",
		rolloutHarness,
		"rollout-test",
		eventLog,
		sampleCountFile,
		filepath.Dir(rolloutRoot(t)),
		rolloutSourceCommand(t),
		fakeHome,
	)
	command.Env = append(
		os.Environ(),
		"FAKE_PASSWORD="+rolloutFixturePassword,
		"FAKE_AUTH="+rolloutFixtureAuth,
	)
	command.Env = append(command.Env, environment...)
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
	eventText := strings.ReplaceAll(strings.TrimSuffix(string(eventData), "\n"), fakeHome, "FAKE_HOME")
	events := []string{}
	if eventText != "" {
		events = strings.Split(eventText, "\n")
	}
	return rolloutResult{exitCode: exitCode, events: events, output: strings.ReplaceAll(string(output), fakeHome, "FAKE_HOME"), home: fakeHome}
}

// The digest the rollout pins service's image to: the SHA-256 of the receipt
// the harness writes for it.
func rolloutImageDigest(service string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(fmt.Sprintf(`{"fixture":"image index of %s"}`, service))))
}

// Format the fake process boundary exactly as the shell harness records it,
// pinned to the image's recorded digest with the pin's signature file.
func deployEvent(service string, percent int, onlyOlder bool) string {
	return deployEventUnpinned(service, percent, onlyOlder) +
		"\t--image-digest=" + rolloutImageDigest(service) +
		"\t--image-signatures=FAKE_HOME/.release-checkpoints/2026.9.3-1036806790/image-" + service + ".pin.sigs"
}

// deployEvent without a digest: only the future-image preflight, which runs
// before the images exist, pins none.
func deployEventUnpinned(service string, percent int, onlyOlder bool) string {
	event := fmt.Sprintf(
		"warpctl\tdeploy\tmain\t%s\t2026.9.3+1036806790\t--percent=%d\t--timeout\t0",
		service,
		percent,
	)
	if onlyOlder {
		event += "\t--only-older"
	}
	if service == "mmm" {
		event += "\t--initialize-unset"
	}
	return event
}

// The rollout's first message, as the harness records it: one line per
// service image with the digest the rollout pins it to.
func rolloutDigestsMessageEvents() []string {
	services := []string{"config-updater", "grafana", "mmm", "lb", "taskworker", "api", "connect", "web", "app", "mcp", "proxy", "gossip"}
	lines := []string{}
	for _, service := range services {
		lines = append(lines, service+" "+rolloutImageDigest(service))
	}
	message := "message\tmain `2026.9.3-1036806790` image digests (warpctl deploy --image-digest): ```" + strings.Join(lines, "\n") + "```"
	return strings.Split(message, "\n")
}

// Format the success boundary paired with one successful deploy invocation.
func deployMessage(service string, percent int, onlyOlder bool) string {
	suffix := ""
	if onlyOlder {
		suffix = " (only older)"
	}
	if service == "mmm" {
		suffix = " (only older; initialize unset)"
	}
	return fmt.Sprintf(
		"message\tmain[%d%%] %s `2026.9.3-1036806790` deployed%s",
		percent,
		service,
		suffix,
	)
}

// The validator-idle gate's two reads, as the fake boundaries record them.
const (
	gateRpcEvent     = "curl\trpc"
	gateGrafanaEvent = "curl\tgrafana"
)

// Assert the complete cumulative rollout order, zero convergence timeout on
// every deploy, every only-older boundary, proxy in every wave, and the single
// pass for gossip.
func TestRolloutUsesOnlyOlderOnlyForSampleableServicesAcrossEveryWave(t *testing.T) {
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}

	// Every promotion but config-updater's first reads the validator-idle
	// gate, which the fixture validator opens at once; only the first opening
	// is reported. The rollout first lists every image's pinned digest.
	expected := append(rolloutDigestsMessageEvents(),
		"warpctl\tls\tversions\tmain\t--sample",
		"message\tmain[0%] services: ```sample-1```",
		deployEvent("config-updater", 100, false),
		deployMessage("config-updater", 100, false),
		gateRpcEvent,
		gateGrafanaEvent,
		"message\tmain[100%] grafana: SN25 validator idle: intent 26833 finalized, 42 min to the next boundary (head 9683512)",
		deployEvent("grafana", 100, true),
		deployMessage("grafana", 100, true),
	)
	// mmm leads every wave, so no lb routes the mmm sites before mmm runs,
	// and proxy closes every wave.
	services := []string{"mmm", "lb", "taskworker", "api", "connect", "web", "app", "mcp", "proxy"}
	for _, percent := range []int{25, 50, 75, 100} {
		for _, service := range services {
			onlyOlder := service != "lb" && service != "proxy"
			expected = append(
				expected,
				gateRpcEvent,
				gateGrafanaEvent,
				deployEvent(service, percent, onlyOlder),
				deployMessage(service, percent, onlyOlder),
			)
		}
		if percent == 100 {
			expected = append(
				expected,
				gateRpcEvent,
				gateGrafanaEvent,
				deployEvent("gossip", 100, false),
				deployMessage("gossip", 100, false),
			)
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
		{service: "proxy", percent: 25, exitCode: 44},
		{service: "proxy", percent: 100, exitCode: 39},
		{service: "gossip", percent: 100, exitCode: 40},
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

// Proxy rolls in the cumulative 25/50/75/100% waves (owner, 2026-12-09):
// restarting every proxy block in one pass made their clients reconnect
// together and slowed the api. Each wave promotes proxy last, behind the
// validator-idle gate, and the wave's sample and stage wait separate it from
// the next proxy wave. Gossip stays one pass at 100%.
func TestRolloutStagesProxyWithStageWaitsBetweenWaves(t *testing.T) {
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	proxyAt := []int{}
	gossipAt := []int{}
	for index, event := range result.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tproxy\t") {
			proxyAt = append(proxyAt, index)
		}
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tgossip\t") {
			gossipAt = append(gossipAt, index)
		}
	}
	percents := []int{25, 50, 75, 100}
	if len(proxyAt) != len(percents) {
		t.Fatalf("proxy promotions = %d, want one per wave at %v; events:\n%s", len(proxyAt), percents, strings.Join(result.events, "\n"))
	}
	for wave, index := range proxyAt {
		percent := percents[wave]
		if result.events[index] != deployEvent("proxy", percent, false) {
			t.Fatalf("proxy wave %d = %q, want %q", wave+1, result.events[index], deployEvent("proxy", percent, false))
		}
		if index < 2 || result.events[index-2] != gateRpcEvent || result.events[index-1] != gateGrafanaEvent {
			t.Fatalf("proxy %d%% promoted without the validator-idle gate", percent)
		}
		var after []string
		if percent < 100 {
			// proxy closes its wave: the wave's sample and stage wait follow
			after = []string{
				deployMessage("proxy", percent, false),
				"warpctl\tls\tversions\tmain\t--sample",
				fmt.Sprintf("message\tmain[%d%%] services: ```sample-%d```", percent, percent/25+1),
				"sleep\t60",
			}
		} else {
			after = []string{
				deployMessage("proxy", 100, false),
				gateRpcEvent,
				gateGrafanaEvent,
				deployEvent("gossip", 100, false),
				deployMessage("gossip", 100, false),
				"warpctl\tls\tversions\tmain\t--sample",
			}
		}
		end := index + 1 + len(after)
		if end > len(result.events) || strings.Join(result.events[index+1:end], "\n") != strings.Join(after, "\n") {
			t.Fatalf("after proxy %d%%:\n%s\nwant:\n%s", percent, strings.Join(result.events[index+1:min(end, len(result.events))], "\n"), strings.Join(after, "\n"))
		}
	}
	if len(gossipAt) != 1 || result.events[gossipAt[0]] != deployEvent("gossip", 100, false) || gossipAt[0] < proxyAt[len(proxyAt)-1] {
		t.Fatalf("gossip promotions at %v, want one at 100%% after proxy's last wave", gossipAt)
	}
}

// Pin the gossip image to its versioned Server Makefile before the canonical
// rollout is entered. The Server repository separately tests that the Makefile
// produces the binary copied by its Dockerfile.
func TestRunBuildsGossipContainerBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	if rolloutAt < 0 {
		t.Fatal("run.sh does not enter the canonical rollout")
	}

	buildBlock := "(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/gossip/Makefile)\nerror_trap 'warpctl build gossip'"
	buildAt := strings.Index(runSource, buildBlock)
	if buildAt < 0 {
		t.Fatal("run.sh is missing the checked gossip image build")
	}
	if buildAt > rolloutAt {
		t.Fatal("run.sh builds gossip after deployment starts")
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

// Alt was retired on 2026-11-20: server/LBALT.md D14 made the alt.* names DNS
// aliases of the lb, and production services.yml has no alt blocks, so any
// Warpctl deploy or preflight of alt fails with "No matching blocks." Keep it
// out of the release: the rollout rejects it as unclassified before Warpctl,
// and run.sh builds no image for it.
func TestReleaseOmitsRetiredAltService(t *testing.T) {
	result := runRollout(t, "SINGLE_SERVICE=alt", "SINGLE_PERCENT=100")
	if result.exitCode != 64 {
		t.Fatalf("alt rollout exit = %d, want 64; output=%s", result.exitCode, result.output)
	}
	if len(result.events) != 0 {
		t.Fatalf("alt rollout reached an external boundary: %v", result.events)
	}

	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, retired := range []string{"/cli/alt/", "image-alt", "release_image_receipt alt"} {
		if strings.Contains(string(runData), retired) {
			t.Errorf("run.sh still builds the retired alt image: %q", retired)
		}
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

// Every promotion pins its service's image to the digest the release
// recorded for it (the SHA-256 of the image's receipt).
func TestRolloutPinsEveryDeployToItsRecordedImageDigest(t *testing.T) {
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	deploys := 0
	for _, event := range result.events {
		fields := strings.Split(event, "\t")
		if len(fields) < 4 || fields[0] != "warpctl" || fields[1] != "deploy" {
			continue
		}
		deploys++
		if want := "--image-digest=" + rolloutImageDigest(fields[3]); !slices.Contains(fields, want) {
			t.Errorf("deploy %q is not pinned to %s", event, want)
		}
	}
	if deploys == 0 {
		t.Fatal("rollout deployed nothing")
	}
}

// A release that did not record one of its images' digests deploys nothing:
// the rollout stops before its first promotion and says which image.
func TestRolloutWithoutAnImageReceiptDeploysNothing(t *testing.T) {
	result := runRollout(t, "FAKE_MISSING_RECEIPT=proxy")
	if result.exitCode != 65 {
		t.Fatalf("rollout exit = %d, want 65; output=%s", result.exitCode, result.output)
	}
	for _, event := range result.events {
		if strings.HasPrefix(event, "warpctl\t") || strings.HasPrefix(event, "curl\t") {
			t.Fatalf("rollout without the proxy image's digest reached %q", event)
		}
	}
	if !strings.Contains(result.output, "No image receipt for proxy 2026.9.3-1036806790") {
		t.Fatalf("missing receipt not named: %q", result.output)
	}
}

// A single deploy or image preflight of an image whose digest the release did
// not record is refused before Warpctl; the future-image preflight, before the
// images exist, needs none.
func TestRolloutDeployWithoutAnImageReceiptIsRefused(t *testing.T) {
	for _, deploys := range []string{"api:25", "api:100:preflight:images"} {
		result := runRollout(t, "FAKE_MISSING_RECEIPT=api", "DEPLOYS="+deploys)
		if result.exitCode != 65 {
			t.Errorf("%s without a receipt: exit = %d, want 65; output=%s", deploys, result.exitCode, result.output)
		}
		for _, event := range result.events {
			if strings.HasPrefix(event, "warpctl\t") {
				t.Errorf("%s without a receipt reached %q", deploys, event)
			}
		}
	}
	result := runRollout(t, "FAKE_MISSING_RECEIPT=api", "DEPLOYS=api:100:preflight:future")
	requireEvents(t, result, []string{deployEventUnpinned("api", 100, true) + "\t--preflight\t--allow-missing-image"})
}

// The signature-sized base64 string the fake chip answers with.
var rolloutFakeChipSignature = strings.Repeat("A", 6170) + "=="

var rolloutServices = []string{"config-updater", "grafana", "mmm", "lb", "taskworker", "api", "connect", "web", "app", "mcp", "proxy", "gossip"}

// Every image's pin is signed once, before the first promotion, by the build
// machine's chip with its key id, over exactly the line warpctl image-pin
// gives for the env, service, version and recorded digest; the signature file
// is kept beside the receipt and every deploy passes it.
func TestRolloutSignsEveryPinOnceWithTheBuildKey(t *testing.T) {
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	count, err := os.ReadFile(filepath.Join(result.home, "chipsign-count"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(count)) != fmt.Sprint(len(rolloutServices)) {
		t.Fatalf("chip signatures = %s, want one per image (%d)", strings.TrimSpace(string(count)), len(rolloutServices))
	}
	statements, err := os.ReadFile(filepath.Join(result.home, "chipsign-statements"))
	if err != nil {
		t.Fatal(err)
	}
	want := ""
	for _, service := range rolloutServices {
		want += fmt.Sprintf("urnetwork-image-pin 1 main %s 2026.9.3+1036806790 %s\n", service, rolloutImageDigest(service))
		sigs, err := os.ReadFile(filepath.Join(result.home, ".release-checkpoints", "2026.9.3-1036806790", "image-"+service+".pin.sigs"))
		if err != nil {
			t.Fatal(err)
		}
		if string(sigs) != "urnetwork-signatures 1\nml-dsa-87 f16e7e1d7bd53451 "+rolloutFakeChipSignature+"\n" {
			t.Errorf("%s signature file = %.80q", service, sigs)
		}
	}
	if string(statements) != want {
		t.Fatalf("the chip signed:\n%s\nwant:\n%s", statements, want)
	}
	if !strings.HasPrefix(result.events[0], "message\tmain `2026.9.3-1036806790` image digests") {
		t.Fatalf("pins were not signed before the rollout's first step: %q", result.events[0])
	}
}

// A pin a run signed already is kept, not signed again.
func TestRolloutReusesTheSignatureFileOfASignedPin(t *testing.T) {
	result := runRollout(t, "FAKE_SIGNED_PIN=api")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	count, err := os.ReadFile(filepath.Join(result.home, "chipsign-count"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(count)) != fmt.Sprint(len(rolloutServices)-1) {
		t.Fatalf("chip signatures = %s, want every image but api's", strings.TrimSpace(string(count)))
	}
	sigs, err := os.ReadFile(filepath.Join(result.home, ".release-checkpoints", "2026.9.3-1036806790", "image-api.pin.sigs"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sigs), "signed-by-an-earlier-run") {
		t.Fatalf("api's signature file was replaced: %q", sigs)
	}
}

// Without the build machine's chip, or when the chip does not give a
// signature, the release deploys nothing.
func TestRolloutWithoutASignedPinDeploysNothing(t *testing.T) {
	for _, environment := range [][]string{
		{"FAKE_NO_CHIP=1"},
		{"FAKE_CHIPSIGN=fail"},
		{"FAKE_CHIPSIGN=short"},
		{"FAKE_NO_CHIP=1", "DEPLOYS=api:25"},
		{"FAKE_CHIPSIGN=short", "DEPLOYS=api:100:preflight:images"},
	} {
		result := runRollout(t, environment...)
		if result.exitCode != 65 {
			t.Errorf("%v: rollout exit = %d, want 65; output=%s", environment, result.exitCode, result.output)
		}
		for _, event := range result.events {
			if strings.HasPrefix(event, "warpctl\tdeploy") {
				t.Errorf("%v: an unsigned pin reached %q", environment, event)
			}
		}
	}
}
