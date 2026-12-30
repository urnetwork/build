// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"fmt"
	"slices"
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
	// the share of all clients reconnecting and the database primary's CPU
	// once it had
	pressure      float64
	dbCpuDraining float64
}

// The database primary's 5-minute CPU busy past which the pools queue
// (CONNECT_WAVE_DB_CPU_PEAK): no wave may take it there.
const connectWaveDbCpuPeak = 0.91

func connectWaves(t *testing.T, result rolloutResult) []connectWave {
	t.Helper()
	waves := []connectWave{}
	for _, line := range strings.Split(result.output, "\n") {
		if !strings.HasPrefix(line, "SIM\twave\t") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 11 {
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
			dbCpuDraining:     numbers[7],
		})
	}
	return waves
}

func logConnectWaves(t *testing.T, waves []connectWave) {
	t.Helper()
	t.Logf("%-5s %8s %9s %8s %7s %6s %9s %9s %8s", "block", "at", "api>5s%", "pgb wait", "debit", "db cpu", "old cli%", "reconnect", "draining")
	for _, wave := range waves {
		t.Logf(
			"%-5s %5d min %9.2f %8.0f %7.0f %6.2f %9.2f %8.0f%% %8.2f",
			wave.block,
			wave.at/60,
			wave.apiSlowPercent,
			wave.pgbouncerWaiting,
			wave.debitOldest,
			wave.dbCpu,
			wave.oldClientsPercent,
			100*wave.pressure,
			wave.dbCpuDraining,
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
	onlyOlder := !slices.Contains([]string{"config-updater", "lb", "proxy", "gossip", "smtpedge", "searchsigner"}, service) && !strings.HasPrefix(service, "dnssigner-")
	return strings.Replace(deployEvent(service, percent, onlyOlder), "2026.9.3+1036806790", version, 1)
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
		if percent == 25 {
			for _, service := range rolloutFirstPassServices {
				expected = append(expected, deployEventAt(connectWavesVersion, service, 100))
			}
		}
		for _, service := range rolloutStagedServices {
			if service != "connect" {
				expected = append(expected, deployEventAt(connectWavesVersion, service, percent))
			}
		}
		if percent == 100 {
			for _, service := range rolloutSinglePassServices {
				expected = append(expected, deployEventAt(connectWavesVersion, service, 100))
			}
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
		if wave.apiSlowPercent >= 0.5 || wave.pgbouncerWaiting >= 200 || wave.debitOldest >= 300 || wave.dbCpuDraining >= connectWaveDbCpuPeak || wave.oldClientsPercent > 1 {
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
	if len(waiting) != 1 || !strings.Contains(waiting[0], "api requests over 5 s at or above 0.5%; PgBouncer waiting at or above 200; oldest debit at or above 300 s (api over 5 s 3.00%, PgBouncer waiting 600, oldest debit 400 s, database primary CPU 0.90 and 0.90 with this block's 17 reconnects a second, 0 of 269200 connect clients (0.0%) still on older processes of the promoted blocks)") {
		t.Fatalf("beta's wait was announced as %q", waiting)
	}
	if opens := messagesContaining(result, "main[beta] connect: wave opens after "); len(opens) != 1 {
		t.Fatalf("beta's opening was announced as %q", opens)
	}
}

// One reading before a block's wave, as the rollout decides on it.
type connectWaveReading struct {
	open   bool
	reason string
}

// Reads before the waves of blocks, each "block:clients:paced:cpu" or
// "block:clients:unpaced:cpu": the clients the block holds, whether the build
// it runs paces its drain, and the database primary's CPU busy.
func connectWaveReadings(t *testing.T, blocks ...string) []connectWaveReading {
	t.Helper()
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "CONNECT_WAVE_READINGS="+strings.Join(blocks, " "))
	if result.exitCode != 0 {
		t.Fatalf("readings exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	readings := []connectWaveReading{}
	for _, line := range strings.Split(result.output, "\n") {
		if fields := strings.SplitN(line, "\t", 3); fields[0] == "READING" {
			readings = append(readings, connectWaveReading{open: fields[1] == "open", reason: fields[2]})
		}
	}
	if len(readings) != len(blocks) {
		t.Fatalf("readings = %d, want %d; output=%s", len(readings), len(blocks), result.output)
	}
	return readings
}

// Root cause of the 2026-12-21 stalls: four connect blocks restarted when the
// database primary had no room for their drains, with api latency, PgBouncer
// and the debits reading healthy, and the api's p95 sat at 1.7-5 s for up to
// six minutes a block. Their builds kept no drain pace, so each drain added
// 0.10-0.17 to the primary's CPU. One started from 0.78: a limit of 0.80 on
// the primary's present CPU started it. Every such restart waits, as do the
// readings taken once two of the stalls had begun; the restarts of the same
// days that left the api under 1 s, but two that also came close, start.
func TestConnectWaveHoldsABlockWhoseDrainWouldStallTheDatabase(t *testing.T) {
	cases := []struct {
		block string
		open  bool
		// what the block's drain did
		note string
	}{
		{block: "g1:86800:unpaced:0.846", note: "stalled at 0.92"},
		{block: "g2:93900:unpaced:0.887", note: "stalled at 0.94"},
		{block: "g3:89700:unpaced:0.807", note: "stalled at 0.91"},
		{block: "g4:88900:unpaced:0.777", note: "stalled at 0.94"},
		{block: "g2:93900:unpaced:0.900", note: "g2's stall under way"},
		{block: "g4:88900:unpaced:0.835", note: "g4's stall under way"},
		{block: "g2:79000:unpaced:0.863", note: "api p95 0.7 s at 0.92"},
		{block: "g4:80500:unpaced:0.823", note: "api p95 0.8 s at 0.92"},
		{block: "g1:73200:unpaced:0.772", open: true, note: "no stall"},
		{block: "g3:80800:unpaced:0.766", open: true, note: "no stall"},
		{block: "g1:72900:unpaced:0.696", open: true, note: "no stall"},
		{block: "g2:72600:unpaced:0.746", open: true, note: "no stall"},
		{block: "g3:73200:unpaced:0.637", open: true, note: "no stall"},
		{block: "g4:65400:unpaced:0.611", open: true, note: "no stall"},
		{block: "beta:3900:unpaced:0.760", open: true, note: "no stall"},
	}
	blocks := []string{}
	for _, c := range cases {
		blocks = append(blocks, c.block)
	}
	for index, reading := range connectWaveReadings(t, blocks...) {
		c := cases[index]
		if reading.open != c.open {
			t.Errorf("%s (%s): open = %t, want %t: %s", c.block, c.note, reading.open, c.open, reading.reason)
		}
		if !c.open && !strings.HasPrefix(reading.reason, "database primary CPU at or above 0.91 once this block drains (") {
			t.Errorf("%s (%s): waits for %q", c.block, c.note, reading.reason)
		}
	}
}

// What a block's drain adds is read from the build the block runs. At 0.84, a
// busy night with a backup copy reading the primary, a full block whose build
// paces its drain starts, and the same block on a build without a pace waits.
// A paced block waits too once the primary is busier than its drain leaves
// room for, and a small block starts nearly up to the limit.
func TestConnectWaveReadsTheDrainPaceOfTheBuildTheBlockRuns(t *testing.T) {
	blocks := []string{"g1:93900:paced:0.84", "g1:93900:unpaced:0.84", "g1:93900:paced:0.85", "beta:3500:unpaced:0.90", "beta:3500:paced:0.90", "beta:3500:unpaced:0.91"}
	open := []bool{true, false, false, true, true, false}
	readings := connectWaveReadings(t, blocks...)
	for index, reading := range readings {
		if reading.open != open[index] {
			t.Errorf("%s: open = %t, want %t: %s", blocks[index], reading.open, open[index], reading.reason)
		}
	}
	for index, want := range map[int]string{
		0: "database primary CPU 0.84 and 0.90 with this block's 240 reconnects a second, ",
		1: "database primary CPU 0.84 and 1.00 with this block's 602 reconnects a second, ",
	} {
		if !strings.Contains(readings[index].reason, want) {
			t.Errorf("%s: reads %q, want %q", blocks[index], readings[index].reason, want)
		}
	}
}

// A whole rollout on that night, the blocks at 2026-12-21's sizes: every
// block on a paced build restarts, one per wave, without its drain taking the
// primary past its limit; the first full block on a build without a pace
// waits its hour, then it and the rest hold.
func TestConnectWavesRollPacedBlocksOnABusyDatabase(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_DB_CPU=0.84",
		"FAKE_CONNECT_CLIENTS=beta:3500 g1:86800 g2:93900 g3:89700 g4:88900", "FAKE_CONNECT_PACED=beta g1 g2")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	blocks := []string{}
	for _, wave := range waves {
		blocks = append(blocks, wave.block)
		if wave.dbCpuDraining >= connectWaveDbCpuPeak {
			t.Errorf("%s's drain took the database primary to %.2f", wave.block, wave.dbCpuDraining)
		}
	}
	if strings.Join(blocks, " ") != "beta g1 g2" {
		t.Fatalf("waves restart %q, want the paced beta, g1 and g2", blocks)
	}
	held := messagesContaining(result, "warning: main connect holds ")
	want := "message\twarning: main connect holds g3, g4 on their current build: the wave waited 60 min: database primary CPU at or above 0.91 once this block drains ("
	if len(held) != 1 || !strings.HasPrefix(held[0], want) {
		t.Fatalf("hold messages = %q, want %q...", held, want)
	}
}

// A busy database primary holds the next wave, which says why, until the
// primary's CPU falls under the limit; then the wave opens and the rest follow.
func TestConnectWaveWaitsForTheDatabasePrimaryCpuToFall(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_DB_CPU=0.92", "FAKE_DB_CPU_FOR=1800")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	if len(waves) != len(connectWaveBlocks) || waves[0].block != "beta" || waves[0].at < 1800 {
		t.Fatalf("waves = %+v, want every block, beta's after the primary's CPU falls at 1800 s", waves)
	}
	waiting := messagesContaining(result, "main[beta] connect: waiting: ")
	want := "main[beta] connect: waiting: database primary CPU at or above 0.91 once this block drains (api over 5 s 0.01%, PgBouncer waiting 10, oldest debit 120 s, database primary CPU 0.92 and 0.92 with this block's 17 reconnects a second, "
	if len(waiting) != 1 || !strings.Contains(waiting[0], want) {
		t.Fatalf("beta's wait was announced as %q, want %q...", waiting, want)
	}
	if opens := messagesContaining(result, "main[beta] connect: wave opens after "); len(opens) != 1 || !strings.Contains(opens[0], "database primary CPU 0.65 and 0.65 with this block's 17 reconnects a second") {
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
	if len(held) != 1 || !strings.HasPrefix(held[0], want) || !strings.HasSuffix(held[0], "/all/finish-connect-rollout.zsh "+connectWavesVersion) {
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
		{health: "noresidents", reason: "Main's health is unreadable (no usable reconnects)"},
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

// A release whose connect needs more processor time for the same clients: the
// other checks read healthy, and every block would restart onto it. The first
// full block shows it, so the next wave waits its hour and the rest hold, with
// both figures named. finish-connect-rollout.zsh finds the same.
func TestConnectWavesHoldAReleaseThatNeedsMoreProcessorTime(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_CLIENT_CPU=1.35")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	if len(waves) != 2 || waves[0].block != "beta" || waves[1].block != "g1" {
		t.Fatalf("waves = %+v, want beta and g1 only", waves)
	}
	reason := "connect's processor time per client at or above 1.25 times what the other blocks lead to expect ("
	figures := ", connect's processor time per client 4.082 ms a second on this release, 3.032 expected from the other blocks (1.35 times))"
	held := messagesContaining(result, "warning: main connect holds ")
	want := "message\twarning: main connect holds g2, g3, g4 on their current build: the wave waited 60 min: " + reason
	if len(held) != 1 || !strings.HasPrefix(held[0], want) || !strings.Contains(held[0], figures) {
		t.Fatalf("hold messages = %q, want %q...%q", held, want, figures)
	}

	finish := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_CLIENT_CPU=1.35",
		"FINISH_CONNECT=1", "FAKE_CONNECT_ON_RELEASE=beta g1")
	if finish.exitCode != 0 {
		t.Fatalf("finish exit = %d, want 0; output=%s", finish.exitCode, finish.output)
	}
	if waves := connectWaves(t, finish); len(waves) != 0 {
		t.Fatalf("the script restarted %+v", waves)
	}
	if held := messagesContaining(finish, "warning: main connect holds g2, g3, g4 "); len(held) != 1 || !strings.Contains(held[0], figures) {
		t.Fatalf("the script's hold messages = %q, want %q", held, figures)
	}
}

// g1's clients take more processor time than the others' on every build, more
// than the limit, and that alone holds nothing: each wave opens as soon as the
// one before it had its 10 minutes. Before the first full block is on the
// release there is nothing to compare. A block that is new since then is left
// out.
func TestConnectWavesAllowForHowBlocksDiffer(t *testing.T) {
	for _, environment := range []string{"FAKE_CLIENT_CPU=1.0", "FAKE_CLIENT_CPU=1.15", "FAKE_CONNECT_NEW=g2"} {
		result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, environment)
		if result.exitCode != 0 {
			t.Fatalf("%s: rollout exit = %d, want 0; output=%s", environment, result.exitCode, result.output)
		}
		waves := connectWaves(t, result)
		if len(waves) != len(connectWaveBlocks) {
			t.Fatalf("%s: waves = %+v, want every block", environment, waves)
		}
		for index, wave := range waves {
			// the least a wave gets, with nothing waited for besides
			opens := messagesContaining(result, "main["+wave.block+"] connect: wave opens after 10 min: ")
			compared := len(opens) == 1 && strings.Contains(opens[0], "connect's processor time per client ")
			if len(opens) != 1 || compared != (index >= 2) {
				t.Errorf("%s: %s's opening was announced as %q", environment, wave.block, opens)
			}
		}
	}
}

// The wave opens once the release's processor time per client has fallen.
func TestConnectWaveWaitsForConnectsProcessorTimeToFall(t *testing.T) {
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_CLIENT_CPU=1.35", "FAKE_CLIENT_CPU_FOR=4200")
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	waves := connectWaves(t, result)
	logConnectWaves(t, waves)
	if len(waves) != len(connectWaveBlocks) || waves[1].at >= 4200 || waves[2].at < 4200 {
		t.Fatalf("waves = %+v, want every block, g2's after the processor time falls at 4200 s", waves)
	}
	if waiting := messagesContaining(result, "main[g2] connect: waiting: connect's processor time per client at or above 1.25 times "); len(waiting) != 1 {
		t.Fatalf("g2's wait was announced as %q", messagesContaining(result, "main[g2] connect: waiting: "))
	}
	if held := messagesContaining(result, "warning:"); len(held) != 0 {
		t.Fatalf("unexpected warnings %q", held)
	}
}

// Figures of connect's processor time that cannot be used wait like the other
// readings, then hold the rest: those of a promoted block, or the ones from
// before the release.
func TestConnectWaveFailsClosedWithoutConnectsProcessorTime(t *testing.T) {
	tests := []struct {
		health string
		blocks string
		held   string
		reason string
	}{
		{health: "norelease", blocks: "beta", held: "g1, g2, g3, g4", reason: "no usable release_clients:beta"},
		{health: "nocpu", blocks: "beta g1", held: "g2, g3, g4", reason: "no usable release_cpu:g1"},
		{health: "noseen", blocks: "beta g1", held: "g2, g3, g4", reason: "no usable release_seen"},
		{health: "nobefore", blocks: "beta g1", held: "g2, g3, g4", reason: "no connect processor time from before this release"},
	}
	for _, test := range tests {
		result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FAKE_HEALTH="+test.health)
		if result.exitCode != 0 {
			t.Fatalf("%s: rollout exit = %d, want 0; output=%s", test.health, result.exitCode, result.output)
		}
		blocks := []string{}
		for _, wave := range connectWaves(t, result) {
			blocks = append(blocks, wave.block)
		}
		if strings.Join(blocks, " ") != test.blocks {
			t.Fatalf("%s: waves restart %q, want %q", test.health, blocks, test.blocks)
		}
		held := messagesContaining(result, "warning: main connect holds "+test.held+" on their current build: the wave waited 60 min: Main's health is unreadable ("+test.reason+")")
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

// While the release holds the zone, Q-OPS-5's stop rule is read right before each block restarts (owner decision 810):
// the canary alone before the first, and the release's blocks serving clean before each later one. The signers follow
// connect, whose blocks an NS edge's reads, and only once all of them are on the release. One lost reading is read again;
// a hold restarts neither the block nor the ones after it, and Slack says which stay and what finishes them.
func TestConnectWavesReadTheStopRuleWhileTheZoneIsHeld(t *testing.T) {
	const (
		canary = "check-burn\t--service=connect"
		clean  = "dns-check\t--service=connect\t--expected-version=" + connectWavesVersion
	)
	signers := []string{deployEventAt(connectWavesVersion, "dnssigner-edge-a", 100), deployEventAt(connectWavesVersion, "dnssigner-edge-b", 100)}
	steps := func(result rolloutResult) []string {
		steps := []string{}
		for _, event := range result.events {
			if event == canary || event == clean || strings.HasPrefix(event, "warpctl\tdeploy\tmain\tconnect\t") || slices.Contains(signers, event) {
				steps = append(steps, event)
			}
		}
		return steps
	}
	block := connectBlockDeployEvent
	all := []string{canary, block("beta"), clean, block("g1"), clean, block("g2"), clean, block("g3"), clean, block("g4"), signers[0], clean, signers[1]}
	for _, test := range []struct {
		name        string
		environment []string
		code        int
		want        []string
		says        string
	}{
		{name: "clean", want: all},
		{name: "a hold before the third block", environment: []string{"DNS_CHECK_AT=2"}, code: 65,
			want: []string{canary, block("beta"), clean, block("g1"), clean, clean, clean}, says: "main connect holds g2, g3, g4 on their current build: the DNS stop rule does not read clean"},
		{name: "a lost reading", environment: []string{"DNS_CHECK_LOST=2"},
			want: slices.Insert(slices.Clone(all), 5, clean)},
		{name: "a release that is resumed", environment: []string{"FAKE_CONNECT_ON_RELEASE=beta"},
			want: append([]string{}, all[2:]...)},
		{name: "a hold before an NS edge's signer", environment: []string{"DNS_CHECK_AT=5"}, code: 65,
			want: append(slices.Clone(all[:len(all)-1]), clean, clean), says: "warning: main dnssigner-edge-b stays on its current build"},
		{name: "a busy database that holds every block", environment: []string{"FAKE_HEALTH=fail"},
			want: []string{}, says: "main dns signers stay on their current build, since connect beta, g1, g2, g3, g4 is not on"},
		{name: "a block on a newer build", environment: []string{"FAKE_CONNECT_NEWER=g3"},
			want: all[:len(all)-3], says: "main dns signers stay on their current build, since connect g3 is not on"},
		{name: "the script that finishes connect", environment: []string{"FINISH_CONNECT=1", "FAKE_CONNECT_ON_RELEASE=beta g1 g2"},
			want: append([]string{}, all[6:]...)},
	} {
		result := runRollout(t, append([]string{"FAKE_WARP_VERSION=" + connectWavesVersion, "DNSEDGE_ROLLOUT=1", "DNS_NS_SIGNERS=dnssigner-edge-b"}, test.environment...)...)
		said := strings.Join(result.events, "\n")
		if result.exitCode != test.code || !strings.Contains(said, test.says) {
			t.Errorf("%s: exit = %d, want %d with %q; events:\n%s\noutput=%s", test.name, result.exitCode, test.code, test.says, said, result.output)
		}
		if got := steps(result); !slices.Equal(got, test.want) {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", test.name, strings.Join(got, "\n"), strings.Join(test.want, "\n"))
		}
		for _, event := range result.events {
			if strings.Contains(event, "/all/finish-connect-rollout.zsh "+connectWavesVersion) && !strings.Contains(event, "with DNSEDGE_ROLLOUT=1 and this release's DNS_NS_SIGNERS, DNS_ROLLOUT_CHECK and SLO_BURN_CHECK set") {
				t.Errorf("%s: the command that finishes a held release comes without its settings: %s", test.name, event)
			}
		}
	}

	// the rule before a signer is read once the last connect block, and then the signer before it, has restarted
	result := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "DNSEDGE_ROLLOUT=1", "DNS_NS_SIGNERS=dnssigner-edge-a dnssigner-edge-b")
	restarted, slept := -1, 0
	for index, event := range result.events {
		if seconds, ok := strings.CutPrefix(event, "sleep\t"); ok {
			n, _ := strconv.Atoi(seconds)
			slept += n
		}
		signer := slices.Contains(signers, event)
		if signer && (result.events[index-1] != clean || slept < 600) {
			t.Errorf("%s deploys %d s after the restart before it, right after %q", event, slept, result.events[index-1])
		}
		if signer || strings.HasPrefix(event, "warpctl\tdeploy\tmain\tconnect\t") {
			restarted, slept = index, 0
		}
	}
	if result.exitCode != 0 || restarted < 0 || result.events[restarted] != signers[1] {
		t.Errorf("two NS edges: exit = %d; output=%s", result.exitCode, result.output)
	}

	// by hand, nobody forgets the hold
	forgotten := runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion, "FINISH_CONNECT=1", "FAKE_CONNECT_ON_RELEASE=beta", "DNSEDGE_ROLLOUT=")
	if forgotten.exitCode != 65 || !strings.Contains(forgotten.output, "set DNSEDGE_ROLLOUT=1") || len(steps(forgotten)) != 0 {
		t.Errorf("DNSEDGE_ROLLOUT unset: exit = %d, steps %q; output=%s", forgotten.exitCode, steps(forgotten), forgotten.output)
	}
	for _, event := range runRollout(t, "FAKE_WARP_VERSION="+connectWavesVersion).events {
		if event == canary || event == clean {
			t.Errorf("a release not holding the zone read %s", event)
		}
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
