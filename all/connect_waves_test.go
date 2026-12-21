// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// A release from 2026.12.18 on rolls connect in waves (CONNECT_WAVES_FROM).
const (
	connectWavesVersion         = "2026.12.18+1127400000"
	connectWavesExternalVersion = "2026.12.18-1127400000"
)

// The fake fleet's blocks and clients (FAKE_CONNECT_CLIENTS's default), as
// connect's blocks held them on 2026-12-17.
var connectWaveBlocks = []string{"beta", "g1", "g2", "g3", "g4"}

var connectWaveClients = map[string]float64{"beta": 2700, "g1": 63000, "g2": 68000, "g3": 68500, "g4": 67000}

func connectWaveShare(block string) float64 {
	total := 0.0
	for _, clients := range connectWaveClients {
		total += clients
	}
	return connectWaveClients[block] / total
}

// One restart of a connect block, as the fake fleet prints it.
type connectWave struct {
	block string
	// seconds since the rollout began
	at int
	// Main's health when the block restarted
	apiSlowPercent    float64
	pgbouncerWaiting  float64
	debitOldest       float64
	dbCpu             float64
	oldClientsPercent float64
	// the share of all clients reconnecting once it had
	pressure float64
}

func connectWaves(t *testing.T, result rolloutResult) []connectWave {
	t.Helper()
	waves := []connectWave{}
	for _, line := range strings.Split(result.output, "\n") {
		if !strings.HasPrefix(line, "SIM\twave\t") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 10 {
			t.Fatalf("bad SIM line %q", line)
		}
		numbers := []float64{}
		for _, field := range fields[3:] {
			number, err := strconv.ParseFloat(field, 64)
			if err != nil {
				t.Fatalf("bad SIM line %q: %v", line, err)
			}
			numbers = append(numbers, number)
		}
		waves = append(waves, connectWave{
			block:             fields[2],
			at:                int(numbers[0]),
			apiSlowPercent:    numbers[1],
			pgbouncerWaiting:  numbers[2],
			debitOldest:       numbers[3],
			dbCpu:             numbers[4],
			oldClientsPercent: numbers[5],
			pressure:          numbers[6],
		})
	}
	return waves
}

func logConnectWaves(t *testing.T, waves []connectWave) {
	t.Helper()
	t.Logf("%-5s %8s %9s %8s %7s %6s %9s %9s", "block", "at", "api>5s%", "pgb wait", "debit", "db cpu", "old cli%", "reconnect")
	for _, wave := range waves {
		t.Logf(
			"%-5s %5d min %9.2f %8.0f %7.0f %6.2f %9.2f %8.0f%%",
			wave.block,
			wave.at/60,
			wave.apiSlowPercent,
			wave.pgbouncerWaiting,
			wave.debitOldest,
			wave.dbCpu,
			wave.oldClientsPercent,
			100*wave.pressure,
		)
	}
}

func connectBlockDeployEvent(block string) string {
	return fmt.Sprintf("warpctl\tdeploy\tmain\tconnect\t%s\t%s\t--timeout\t0\t--only-older", connectWavesVersion, block)
}

func connectBlockDeployMessage(block string) string {
	return fmt.Sprintf("message\tmain[%s] connect `%s` deployed (only older)", block, connectWavesExternalVersion)
}

func deployEventAt(version string, service string, percent int) string {
	event := fmt.Sprintf("warpctl\tdeploy\tmain\t%s\t%s\t--percent=%d\t--timeout\t0", service, version, percent)
	switch service {
	case "config-updater", "lb", "proxy", "gossip":
		// no --only-older
	case "mmm":
		event += "\t--only-older\t--initialize-unset"
	default:
		event += "\t--only-older"
	}
	return event
}

func deployEvents(result rolloutResult) []string {
	deploys := []string{}
	for _, event := range result.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\t") {
			deploys = append(deploys, event)
		}
	}
	return deploys
}

func messagesContaining(result rolloutResult, text string) []string {
	found := []string{}
	for _, event := range result.events {
		if strings.HasPrefix(event, "message\t") && strings.Contains(event, text) {
			found = append(found, event)
		}
	}
	return found
}

// The cumulative waves restart every service but connect; connect follows,
// one block per deploy, each behind a reading of Main's health and the
// promotion gates, each listed again after it.
func TestRolloutRollsConnectOneBlockPerWaveAfterTheOtherServices(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}

	expected := []string{
		deployEventAt(connectWavesVersion, "config-updater", 100),
		deployEventAt(connectWavesVersion, "grafana", 100),
	}
	for _, percent := range []int{25, 50, 75, 100} {
		for _, service := range []string{"mmm", "lb", "taskworker", "api", "web", "app", "mcp", "proxy"} {
			expected = append(expected, deployEventAt(connectWavesVersion, service, percent))
		}
		if percent == 100 {
			expected = append(expected, deployEventAt(connectWavesVersion, "gossip", 100))
		}
	}
	for _, block := range connectWaveBlocks {
		expected = append(expected, connectBlockDeployEvent(block))
	}
	if got := deployEvents(result); strings.Join(got, "\n") != strings.Join(expected, "\n") {
		t.Fatalf("deploys differ\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(expected, "\n"))
	}

	// the 100% wave's sample comes before connect's first wave
	sampleAt := -1
	for index, event := range result.events {
		if strings.HasPrefix(event, "message\tmain[100%] services:") {
			sampleAt = index
		}
	}
	previous := sampleAt
	for _, block := range connectWaveBlocks {
		deployAt := -1
		for index, event := range result.events {
			if event == connectBlockDeployEvent(block) {
				deployAt = index
			}
		}
		if deployAt <= previous {
			t.Fatalf("connect %s deploys at event %d, before the previous step at %d", block, deployAt, previous)
		}
		before := strings.Join(result.events[previous+1:deployAt], "\n")
		for _, read := range []string{"curl\thealth", gateRpcEvent, "message\tmain[" + block + "] connect: wave opens after "} {
			if !strings.Contains(before, read) {
				t.Fatalf("connect %s deploys without %q before it:\n%s", block, read, before)
			}
		}
		after := []string{connectBlockDeployMessage(block), "warpctl\tls\tversions\tmain\tconnect"}
		if deployAt+len(after) >= len(result.events) || strings.Join(result.events[deployAt+1:deployAt+1+len(after)], "\n") != strings.Join(after, "\n") {
			t.Fatalf("after connect %s:\n%s\nwant:\n%s", block, strings.Join(result.events[deployAt+1:min(deployAt+1+len(after), len(result.events))], "\n"), strings.Join(after, "\n"))
		}
		previous = deployAt
	}
	last := result.events[len(result.events)-1]
	if !strings.HasPrefix(last, "message\tmain connect: 5 of 5 blocks restarted, one per wave, in ") {
		t.Fatalf("last event = %q, want the connect summary", last)
	}
}

// Root cause of the 2026-12-13, 12-15 and 12-17 rollout slowdowns: connect's
// blocks restarted a few minutes apart, so their clients' reconnects
// overlapped and Main's database queued until the last old process drained.
// In the simulated rollout every connect wave restarts one block, after the
// previous block's clients have moved and Main reads healthy, so at most one
// block's clients reconnect at a time.
func TestConnectWavesNeverOverlapTheirReconnects(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	if len(waves) != len(connectWaveBlocks) {
		t.Fatalf("connect waves = %d, want one per block (%d)", len(waves), len(connectWaveBlocks))
	}
	for index, wave := range waves {
		if wave.block != connectWaveBlocks[index] {
			t.Fatalf("wave %d restarts %s, want %s", index+1, wave.block, connectWaveBlocks[index])
		}
		// only this block's clients reconnect
		if share := connectWaveShare(wave.block); wave.pressure > share+1e-4 {
			t.Errorf("wave %d (%s): %.0f%% of clients reconnecting, want only its own %.0f%%", index+1, wave.block, 100*wave.pressure, 100*share)
		}
		if wave.apiSlowPercent >= 0.5 || wave.pgbouncerWaiting >= 200 || wave.debitOldest >= 300 || wave.dbCpu >= 0.80 || wave.oldClientsPercent > 1 {
			t.Errorf("wave %d (%s) started on an unhealthy Main: %+v", index+1, wave.block, wave)
		}
		if index > 0 && wave.at-waves[index-1].at < 600 {
			t.Errorf("wave %d (%s) started %d s after the previous one, want at least 600", index+1, wave.block, wave.at-waves[index-1].at)
		}
	}
	// the whole rollout, connect's waves and the validator's waits included,
	// ends within connect's 3 h budget
	if end := waves[len(waves)-1].at; end > 3*3600 {
		t.Errorf("the last connect wave started %d min into the rollout, past the 3 h budget", end/60)
	}
}

// Releases before 2026.12.18 keep connect in the cumulative waves, as the
// 2026.12.17 release rolls on the morning of epoch 10's close: no health
// reading, and the overlapping reconnects the connect waves remove.
func TestRolloutKeepsConnectInTheCumulativeWavesBeforeTheEighteenth(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION=2026.12.17+1127213230")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	connectDeploys := []string{}
	for _, event := range deployEvents(result) {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tconnect\t") {
			connectDeploys = append(connectDeploys, event)
		}
	}
	expected := []string{}
	for _, percent := range []int{25, 50, 75, 100} {
		expected = append(expected, deployEventAt("2026.12.17+1127213230", "connect", percent))
	}
	if strings.Join(connectDeploys, "\n") != strings.Join(expected, "\n") {
		t.Fatalf("connect deploys:\n%s\nwant:\n%s", strings.Join(connectDeploys, "\n"), strings.Join(expected, "\n"))
	}
	for _, event := range result.events {
		if strings.HasPrefix(event, "curl\thealth") || event == "warpctl\tls\tversions\tmain\tconnect" {
			t.Fatalf("a 2026.12.17 rollout read %q", event)
		}
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	peak := 0.0
	for _, wave := range waves {
		peak = max(peak, wave.pressure)
	}
	if peak < 0.75 {
		t.Fatalf("cumulative waves peak at %.0f%% of clients reconnecting, want the overlap they had", 100*peak)
	}
}

// A busy Main holds the next wave until it reads healthy for 5 minutes.
func TestConnectWaveWaitsForMainToRecover(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_DB_BUSY_FOR=2400")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	if len(waves) != len(connectWaveBlocks) || waves[0].at < 2400 {
		t.Fatalf("waves = %+v, want every block, the first after Main recovers at 2400 s", waves)
	}
	waiting := messagesContaining(result, "main[beta] connect: waiting: ")
	if len(waiting) != 1 || !strings.Contains(waiting[0], "api requests over 5 s at or above 0.5%; PgBouncer waiting at or above 200; oldest debit at or above 300 s; database primary CPU at or above 0.80 (api over 5 s 3.00%, PgBouncer waiting 600, oldest debit 400 s, database primary CPU 0.90, 0 of 269200 connect clients (0.0%) still on older processes of the promoted blocks)") {
		t.Fatalf("beta's wait was announced as %q", waiting)
	}
	if opens := messagesContaining(result, "main[beta] connect: wave opens after "); len(opens) != 1 {
		t.Fatalf("beta's opening was announced as %q", opens)
	}
}

// Root cause of the 2026-12-21 stalls: blocks g2 and g4 restarted while the
// database primary was at 0.85-0.90 CPU busy, with api latency, PgBouncer and
// the debits reading healthy, and each block's drain took the primary past
// its knee (0.94-0.97): the api's p95 sat at 2-5 s for about five minutes a
// block. A wave starts only while the primary's 5-minute CPU busy is under
// 0.80: at 0.85 no block restarts and, after the wave's hour, the rest hold;
// at 0.75 every block restarts, one per wave.
func TestConnectWaveStartsABlockOnlyWhileTheDatabasePrimaryCpuIsUnderItsLimit(t *testing.T) {
	cases := []struct {
		dbCpu string
		waves []string
	}{
		{dbCpu: "0.85", waves: []string{}},
		{dbCpu: "0.75", waves: connectWaveBlocks},
	}
	for _, c := range cases {
		result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_DB_CPU="+c.dbCpu)
		if result.exitCode != 0 {
			t.Fatalf("database primary CPU %s: rollout exit = %d, want 0; output=%s", c.dbCpu, result.exitCode, result.output)
		}
		waves := connectWaves(t, result)
		logConnectWaves(t, waves)
		blocks := []string{}
		for _, wave := range waves {
			blocks = append(blocks, wave.block)
			if wave.dbCpu >= 0.80 {
				t.Errorf("database primary CPU %s: %s restarted with the primary at %.2f", c.dbCpu, wave.block, wave.dbCpu)
			}
		}
		if strings.Join(blocks, " ") != strings.Join(c.waves, " ") {
			t.Fatalf("database primary CPU %s: waves restart %q, want %q", c.dbCpu, blocks, c.waves)
		}
		held := messagesContaining(result, "warning: main connect holds ")
		if len(c.waves) == len(connectWaveBlocks) {
			if len(held) != 0 {
				t.Fatalf("database primary CPU %s: unexpected hold %q", c.dbCpu, held)
			}
			continue
		}
		want := "message\twarning: main connect holds beta, g1, g2, g3, g4 on their current build: the wave waited 60 min: database primary CPU at or above 0.80 (api over 5 s 0.01%, PgBouncer waiting 10, oldest debit 120 s, database primary CPU " + c.dbCpu + ", 0 of 269200 connect clients (0.0%) still on older processes of the promoted blocks)."
		if len(held) != 1 || !strings.HasPrefix(held[0], want) {
			t.Fatalf("database primary CPU %s: hold messages = %q, want %q...", c.dbCpu, held, want)
		}
	}
}

// A busy database primary holds the next wave, which says why, until the
// primary's CPU falls under the limit; then the wave opens and the rest follow.
func TestConnectWaveWaitsForTheDatabasePrimaryCpuToFall(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_DB_CPU=0.88", "FAKE_DB_CPU_FOR=1800")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	if len(waves) != len(connectWaveBlocks) || waves[0].block != "beta" || waves[0].at < 1800 {
		t.Fatalf("waves = %+v, want every block, beta's after the primary's CPU falls at 1800 s", waves)
	}
	waiting := messagesContaining(result, "main[beta] connect: waiting: ")
	want := "main[beta] connect: waiting: database primary CPU at or above 0.80 (api over 5 s 0.01%, PgBouncer waiting 10, oldest debit 120 s, database primary CPU 0.88, "
	if len(waiting) != 1 || !strings.Contains(waiting[0], want) {
		t.Fatalf("beta's wait was announced as %q, want %q...", waiting, want)
	}
	if opens := messagesContaining(result, "main[beta] connect: wave opens after "); len(opens) != 1 || !strings.Contains(opens[0], "database primary CPU 0.65") {
		t.Fatalf("beta's opening was announced as %q", opens)
	}
	if held := messagesContaining(result, "warning:"); len(held) != 0 {
		t.Fatalf("unexpected warnings %q", held)
	}
}

// A wave that never drains holds the remaining blocks after an hour; the
// rollout ends without them and says how to finish by hand.
func TestConnectWaveHoldsTheRestWhenAWaveNeverDrains(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_STUCK_DRAIN=g1")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	if len(waves) != 2 || waves[0].block != "beta" || waves[1].block != "g1" {
		t.Fatalf("waves = %+v, want beta and g1 only", waves)
	}
	held := messagesContaining(result, "warning: main connect holds ")
	want := "message\twarning: main connect holds g2, g3, g4 on their current build: the wave waited 60 min: the previous wave has not drained ("
	if len(held) != 1 || !strings.HasPrefix(held[0], want) || !strings.HasSuffix(held[0], "by hand: warpctl deploy main connect "+connectWavesVersion+" g2 g3 g4 --only-older") {
		t.Fatalf("hold message = %q, want %q...", held, want)
	}
	if last := result.events[len(result.events)-1]; last != held[0] {
		t.Fatalf("last event = %q, want the hold", last)
	}
}

// An unreadable or unusable health reading waits like a bad one, then holds.
func TestConnectWaveFailsClosedWithoutAUsableReading(t *testing.T) {
	tests := []struct {
		health string
		reason string
	}{
		{health: "fail", reason: "Main's health is unreadable (Grafana curl exit 22)"},
		{health: "nan", reason: "Main's health is unreadable (no usable api_slow_percent)"},
		{health: "partial", reason: "Main's health is unreadable (no usable debit_oldest_seconds)"},
		{health: "nodbcpu", reason: "Main's health is unreadable (no usable db_cpu)"},
	}
	for _, test := range tests {
		result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_HEALTH="+test.health)
		if result.exitCode != 0 {
			t.Fatalf("%s: rollout exit = %d, want 0; output=%s", test.health, result.exitCode, result.output)
		}
		if waves := connectWaves(t, result); len(waves) != 0 {
			t.Fatalf("%s: connect restarted without a usable reading: %+v", test.health, waves)
		}
		held := messagesContaining(result, "warning: main connect holds beta, g1, g2, g3, g4 on their current build: the wave waited 60 min: "+test.reason)
		if len(held) != 1 {
			t.Fatalf("%s: hold messages = %q", test.health, messagesContaining(result, "warning:"))
		}
	}
}

// However slowly Main recovers, connect stops starting waves once it has run
// its 3 h budget.
func TestConnectWavesStopAtTheirBudget(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_WAVE_SECONDS=3000")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	if len(waves) == 0 || len(waves) == len(connectWaveBlocks) {
		t.Fatalf("waves = %+v, want the budget to hold some blocks", waves)
	}
	held := messagesContaining(result, "warning: main connect holds ")
	if len(held) != 1 || !strings.Contains(held[0], "past its 180 min budget") {
		t.Fatalf("hold messages = %q", held)
	}
	if end := waves[len(waves)-1].at; end-waves[0].at > 3*3600 {
		t.Fatalf("the last wave started %d min after the first, past the budget", (end-waves[0].at)/60)
	}
}

// A block already on the release is not restarted, and a block --only-older
// leaves on a newer build is no wave and does not hold the drain reading.
func TestConnectWavesSkipBlocksOnTheReleaseOrANewerBuild(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_CONNECT_ON_RELEASE=g1", "FAKE_CONNECT_NEWER=g3")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	connectDeploys := []string{}
	for _, event := range deployEvents(result) {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tconnect\t") {
			connectDeploys = append(connectDeploys, event)
		}
	}
	expected := []string{connectBlockDeployEvent("beta"), connectBlockDeployEvent("g2"), connectBlockDeployEvent("g3"), connectBlockDeployEvent("g4")}
	if strings.Join(connectDeploys, "\n") != strings.Join(expected, "\n") {
		t.Fatalf("connect deploys:\n%s\nwant:\n%s", strings.Join(connectDeploys, "\n"), strings.Join(expected, "\n"))
	}
	waves := connectWaves(t, result)
	if len(waves) != 3 || waves[0].block != "beta" || waves[1].block != "g2" || waves[2].block != "g4" {
		t.Fatalf("waves = %+v, want beta, g2 and g4", waves)
	}
	if held := messagesContaining(result, "warning:"); len(held) != 0 {
		t.Fatalf("unexpected warnings %q", held)
	}
	if last := result.events[len(result.events)-1]; !strings.HasPrefix(last, "message\tmain connect: 3 of 5 blocks restarted, one per wave, in ") {
		t.Fatalf("last event = %q", last)
	}
}

// A failed connect deploy or block listing stops the rollout with its code.
func TestConnectWaveFailuresStopTheRollout(t *testing.T) {
	failed := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAIL_SERVICE=connect", "FAIL_BLOCK=g2", "FAIL_CODE=45")
	if failed.exitCode != 45 {
		t.Fatalf("deploy failure exit = %d, want 45; output=%s", failed.exitCode, failed.output)
	}
	if last := failed.events[len(failed.events)-1]; last != connectBlockDeployEvent("g2") {
		t.Fatalf("deploy failure last event = %q", last)
	}
	unlisted := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAIL_CONNECT_LIST=1")
	if unlisted.exitCode != 47 {
		t.Fatalf("listing failure exit = %d, want 47; output=%s", unlisted.exitCode, unlisted.output)
	}
	for _, event := range unlisted.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tconnect\t") {
			t.Fatalf("connect deployed without a listing: %q", event)
		}
	}
}
