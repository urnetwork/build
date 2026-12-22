// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Midnight before the fake rollouts of these tests (2026-12-09).
const connectWindowDay = 1796774400

// Seconds after connectWindowDay that a UTC clock time is, on day 0 or 1.
func connectWindowAt(t *testing.T, day int, clock string) int {
	t.Helper()
	at, err := time.Parse("15:04", clock)
	if err != nil {
		t.Fatal(err)
	}
	return day*86400 + at.Hour()*3600 + at.Minute()*60
}

// A rollout that comes to connect at a time of day, every other service done.
// The validator finalizes each epoch at once unless environment says when.
func runConnectAt(t *testing.T, at int, environment ...string) rolloutResult {
	t.Helper()
	result := runRollout(t, append([]string{
		"FAKE_WARP_VERSION=" + connectWavesVersion,
		"CONNECT_ONLY=1",
		"FAKE_FINALIZE=1",
		fmt.Sprintf("FAKE_CLOCK_START=%d", connectWindowDay+at),
	}, environment...)...)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	return result
}

// Seconds the rollout had run when it sent the first message with part, or
// -1: only its sleeps move the fake clock.
func messageAt(result rolloutResult, part string) int {
	elapsed := 0
	for _, event := range result.events {
		if seconds, ok := strings.CutPrefix(event, "sleep\t"); ok {
			count, _ := strconv.Atoi(seconds)
			elapsed += count
		}
		if strings.HasPrefix(event, "message\t") && strings.Contains(event, part) {
			return elapsed
		}
	}
	return -1
}

func outputLinesContaining(result rolloutResult, part string) []string {
	lines := []string{}
	for _, line := range strings.Split(result.output, "\n") {
		if strings.Contains(line, part) {
			lines = append(lines, line)
		}
	}
	return lines
}

// Connect's waves begin only in a window. A rollout that comes to connect
// before the first, between the two, or after the last, with the next one past
// midnight, waits for the next one, whichever day it is on, and rolls every
// block then. It says what it waits for, until when and how to skip the wait,
// at the start and every 15 minutes.
func TestConnectWavesWaitForTheirWindow(t *testing.T) {
	tests := []struct {
		name  string
		at    string
		opens string
		// the window is on the next day
		tomorrow bool
		// the start of the wait's message
		wait string
	}{
		{name: "after the night, before the first window", at: "05:30", opens: "07:00", wait: "waiting until 07:00Z, 1 h 30 min from now: connect's waves begin only from 07:00Z to 08:15Z"},
		{name: "at night, as the 2026-12-20 nightly", at: "02:59", opens: "07:00", wait: "waiting until 07:00Z, 4 h 1 min from now: "},
		{name: "a window's first minute", at: "07:00"},
		{name: "a window's last minute", at: "08:15"},
		{name: "between two windows, just past one", at: "08:16", opens: "20:00", wait: "waiting until 20:00Z, 11 h 44 min from now: connect's waves begin only from 20:00Z to 21:30Z"},
		{name: "between two windows", at: "15:45", opens: "20:00", wait: "waiting until 20:00Z, 4 h 15 min from now: "},
		{name: "inside the evening window", at: "20:40"},
		{name: "the evening's last minute", at: "21:30"},
		{name: "past the evening window", at: "21:31", opens: "07:00", tomorrow: true, wait: "waiting until 07:00Z, 9 h 29 min from now: "},
		{name: "a minute before midnight", at: "23:59", opens: "07:00", tomorrow: true, wait: "waiting until 07:00Z, 7 h 1 min from now: "},
		{name: "midnight", at: "00:00", opens: "07:00", wait: "waiting until 07:00Z, 7 h 0 min from now: "},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			at := connectWindowAt(t, 0, test.at)
			result := runConnectAt(t, at)
			waves := connectWaves(t, result)
			if len(waves) != len(connectWaveBlocks) {
				t.Fatalf("waves = %+v, want every block", waves)
			}
			waits := messagesContaining(result, "main connect: waiting until ")
			reports := outputLinesContaining(result, "main connect: not stuck, still waiting until ")
			if test.opens == "" {
				if len(waits) != 0 || len(reports) != 0 {
					t.Fatalf("waited inside a window: %q %q", waits, reports)
				}
				return
			}
			day := 0
			if test.tomorrow {
				day = 1
			}
			want := connectWindowAt(t, day, test.opens) - at
			if began := messageAt(result, "main connect: it is "+test.opens+"Z; the waves begin"); began != want {
				t.Errorf("the wait ended after %d s, want %d s, at %s", began, want, test.opens)
			}
			if waves[0].at < want {
				t.Errorf("the first wave is %d s in, before the window opens at %d s", waves[0].at, want)
			}
			if len(waits) != 1 || !strings.Contains(waits[0], "main connect: "+test.wait) {
				t.Fatalf("the wait was announced as %q, want %q", waits, test.wait)
			}
			// one line each 15 minutes, the last less than 15 before the end
			if count := (want - 1) / 900; len(reports) != count {
				t.Errorf("%d reports in a wait of %d min, want %d", len(reports), want/60, count)
			}
			for _, line := range append(reports, waits...) {
				for _, part := range []string{"until " + test.opens + "Z, ", " min from now: connect's waves begin only from ", "run on the builder: touch /", "/connect-waves-now"} {
					if !strings.Contains(line, part) {
						t.Errorf("%q does not say %q", line, part)
					}
				}
			}
		})
	}
}

// No wave starts from 23:30Z to 04:50Z: the day's data grant, from 00:00Z, and
// the night's exports, from 01:00Z, use the primary. The check that opens a
// wave reads the clock itself, so the night stops the waves whatever is left
// of their budget and whoever began them, and the blocks left wait for the
// next window.
func TestConnectWavesNeverStartAtNight(t *testing.T) {
	night, morning := connectWindowAt(t, 0, "23:30"), connectWindowAt(t, 1, "04:50")
	window := connectWindowAt(t, 1, "07:00")
	tests := []struct {
		name string
		// when the rollout comes to connect, and how
		at          string
		environment []string
		// the clock when the first wave starts, and how many start before
		// the night
		first  string
		before int
	}{
		// a request a minute in begins the waves, and the first is due 10
		// minutes after the other services
		{name: "a wave due at 23:29", at: "23:19", environment: []string{"FAKE_CONNECT_NOW_AT=60"}, first: "23:29", before: 1},
		{name: "a wave due at 23:31", at: "23:21", environment: []string{"FAKE_CONNECT_NOW_AT=60"}},
		{name: "a wave due at 23:30", at: "23:20", environment: []string{"FAKE_CONNECT_NOW_AT=60"}},
		// the window's last minute leaves 3 h of budget, an hour of it at
		// night; each block's reconnects load Main for 50 minutes
		{name: "a slow evening", at: "21:30", environment: []string{"FAKE_WAVE_SECONDS=3000"}, first: "21:40", before: 3},
		// Main opens the wave at 23:10, but the validator is busy until 23:34
		{name: "a validator busy past 23:30", at: "23:00", environment: []string{"FAKE_CONNECT_NOW_AT=60", "FAKE_INTO=290", "FAKE_FINALIZE=100"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			began := connectWindowAt(t, 0, test.at)
			result := runConnectAt(t, began, test.environment...)
			waves := connectWaves(t, result)
			if len(waves) != len(connectWaveBlocks) {
				t.Fatalf("waves = %+v, want every block, the ones left at night in the next window", waves)
			}
			before := 0
			for _, wave := range waves {
				clock := began + wave.at
				if clock < night {
					before++
				} else if clock < morning {
					t.Errorf("%s restarted at %02d:%02dZ", wave.block, clock%86400/3600, clock%3600/60)
				} else if clock < window {
					t.Errorf("%s restarted at %02d:%02dZ, before the next window", wave.block, clock%86400/3600, clock%3600/60)
				}
			}
			if before != test.before {
				t.Errorf("%d waves before the night, want %d: %+v", before, test.before, waves)
			}
			if test.first != "" {
				if want := connectWindowAt(t, 0, test.first) - began; waves[0].at != want {
					t.Errorf("the first wave is %d s in, want %d s, at %s", waves[0].at, want, test.first)
				}
			}
			left := messagesContaining(result, " wait for the night to pass: no wave starts from 23:30Z to 04:50Z, ")
			waits := messagesContaining(result, "main connect: waiting until 07:00Z, ")
			if len(left) != 1 || !strings.Contains(left[0], "main connect: "+strings.Join(connectWaveBlocks[before:], ", ")+" wait ") || len(waits) == 0 {
				t.Errorf("the night was announced as %q, then %q", left, waits)
			}
		})
	}
}

// The file the wait names begins the waves within a minute, and is used once.
// It skips the window alone: a busy database primary, the validator and the
// night hold the waves as they do inside one.
func TestConnectWavesSkipTheirWindowWhenAsked(t *testing.T) {
	asked := "the wait until 20:00Z ends now: "
	t.Run("healthy", func(t *testing.T) {
		t.Parallel()
		result := runConnectAt(t, connectWindowAt(t, 0, "15:45"), "FAKE_CONNECT_NOW_AT=1800")
		waves := connectWaves(t, result)
		if len(waves) != len(connectWaveBlocks) || waves[0].at < 1800 || waves[len(waves)-1].at > 4*3600 {
			t.Fatalf("waves = %+v, want every block, soon after the request at 1800 s", waves)
		}
		if at := messageAt(result, asked); at != 1800 {
			t.Fatalf("the wait ended after %d s, want 1800 s", at)
		}
	})
	t.Run("busy database", func(t *testing.T) {
		t.Parallel()
		result := runConnectAt(t, connectWindowAt(t, 0, "15:45"), "FAKE_CONNECT_NOW_AT=1800", "FAKE_DB_CPU=0.92", "FAKE_DB_CPU_FOR=4200")
		waves := connectWaves(t, result)
		if at := messageAt(result, asked); at != 1800 {
			t.Fatalf("the wait ended after %d s, want 1800 s", at)
		}
		if len(waves) != len(connectWaveBlocks) || waves[0].at < 4200 {
			t.Fatalf("waves = %+v, want none before the primary's CPU falls at 4200 s", waves)
		}
	})
	t.Run("busy validator", func(t *testing.T) {
		t.Parallel()
		// the newest intent never finalizes, so the gate holds beta for its 80
		// minutes
		result := runConnectAt(t, connectWindowAt(t, 0, "15:45"), "FAKE_CONNECT_NOW_AT=1800", "FAKE_FINALIZE=400")
		waves := connectWaves(t, result)
		if len(waves) == 0 || waves[0].at < 1800+4800 {
			t.Fatalf("waves = %+v, want none before the validator-idle gate gives up at 6600 s", waves)
		}
	})
	t.Run("at night", func(t *testing.T) {
		t.Parallel()
		began := connectWindowAt(t, 0, "02:59")
		result := runConnectAt(t, began, "FAKE_CONNECT_NOW_AT=600")
		end := connectWindowAt(t, 0, "04:50") - began
		if at := messageAt(result, "main connect: it is 04:50Z; the waves begin"); at != end {
			t.Fatalf("the night's wait ended after %d s, want %d s", at, end)
		}
		waits := messagesContaining(result, "main connect: waiting until 04:50Z, 1 h 41 min from now: no wave starts from 23:30Z to 04:50Z, while the day's data grant and the night's exports use the database primary. ")
		if len(waits) != 1 || strings.Contains(waits[0], "touch ") {
			t.Fatalf("the night's wait was announced as %q", messagesContaining(result, "waiting until"))
		}
		if waves := connectWaves(t, result); len(waves) != len(connectWaveBlocks) || waves[0].at < end {
			t.Fatalf("waves = %+v, want every block after %d s", waves, end)
		}
	})
	t.Run("left over", func(t *testing.T) {
		t.Parallel()
		// a file from an earlier night asks for nothing
		result := runConnectAt(t, connectWindowAt(t, 0, "19:00"), "FAKE_CONNECT_NOW_LEFTOVER=1")
		if ignored := messagesContaining(result, "which was there before the wait"); len(ignored) != 1 {
			t.Fatalf("the leftover file was reported as %q", ignored)
		}
		if at := messageAt(result, "main connect: it is 20:00Z; the waves begin"); at != 3600 {
			t.Fatalf("the wait ended after %d s, want 3600 s", at)
		}
	})
}

// Hours pass in a wait, so nothing learned before it decides a wave: the
// blocks, Main's health and the validator are read once it is over, and a
// validator-idle gate that had given up on an earlier service waits again.
func TestConnectWavesReadEverythingAgainAfterTheWait(t *testing.T) {
	at := connectWindowAt(t, 0, "15:45")
	wait := connectWindowAt(t, 0, "20:00") - at
	result := runConnectAt(t, at,
		"FAKE_GAVE_UP_BEFORE=main[100%] proxy",
		fmt.Sprintf("FAKE_UNUSABLE_SINCE=%d", connectWindowDay+at-7200),
		// busy until an hour after the window opens
		"FAKE_DB_CPU=0.92", fmt.Sprintf("FAKE_DB_CPU_FOR=%d", wait+3000),
		"FAKE_FINALIZE=400",
		"FAKE_HOTFIX=7200:g3",
	)
	elapsed := 0
	reads := 0
	for _, event := range result.events {
		if seconds, ok := strings.CutPrefix(event, "sleep\t"); ok {
			count, _ := strconv.Atoi(seconds)
			elapsed += count
			continue
		}
		if strings.HasPrefix(event, "curl\t") {
			if elapsed < wait {
				t.Fatalf("read %q %d s in, during the wait", event, elapsed)
			}
			reads++
		}
	}
	if reads == 0 {
		t.Fatal("no reading after the wait")
	}
	waves := connectWaves(t, result)
	if len(waves) == 0 || waves[0].at < wait+3000+4800 {
		t.Fatalf("waves = %+v, want none before the primary's CPU falls and the validator-idle gate has waited its 80 min", waves)
	}
	if skipped := messagesContaining(result, "which gave up before main[100%] proxy"); len(skipped) != 0 {
		t.Fatalf("a gate that gave up before the wait let a wave through: %q", skipped)
	}
	for _, wave := range waves {
		if wave.block == "g3" {
			t.Fatal("g3 was restarted, though it went to a newer build during the wait")
		}
	}
	for _, event := range result.events {
		if event == connectBlockDeployEvent("g3") {
			return
		}
	}
	// --only-older leaves g3 alone; the rollout holds or skips it
	if len(messagesContaining(result, "warning: main connect holds ")) == 0 {
		t.Fatal("g3 was neither offered to warpctl nor held")
	}
}

// With every block on the release, as when a release is resumed, there is
// nothing to wait for.
func TestConnectWavesWaitForNothingWithEveryBlockOnTheRelease(t *testing.T) {
	result := runConnectAt(t, connectWindowAt(t, 0, "10:00"), "FAKE_CONNECT_ON_RELEASE="+strings.Join(connectWaveBlocks, " "))
	for _, event := range result.events {
		if strings.HasPrefix(event, "sleep\t") {
			t.Fatalf("waited: %q", result.events)
		}
	}
}

// A warpctl deploy naming several blocks restarts them all at once, with no
// check between them, so no message may offer one. The hold names the script
// that rolls the held blocks one per wave.
func TestConnectHoldNeverNamesBlocksInACommand(t *testing.T) {
	evening := connectWindowAt(t, 0, "20:00")
	command := regexp.MustCompile(`warpctl deploy \S+ connect( \S+)*`)
	// the last: waves of 57 minutes, so the budget ends before the fifth
	for _, environment := range []string{"FAKE_STUCK_DRAIN=beta", "FAKE_STUCK_DRAIN=g3", "FAKE_HEALTH=fail", "FAKE_WAVE_SECONDS=3400"} {
		t.Run(environment, func(t *testing.T) {
			t.Parallel()
			result := runConnectAt(t, evening, environment)
			held := messagesContaining(result, "warning: main connect holds ")
			if len(held) != 1 {
				t.Fatalf("hold messages = %q", held)
			}
			for _, message := range messagesContaining(result, "") {
				if offered := command.FindString(message); offered != "" {
					t.Errorf("a message offers %q", offered)
				}
			}
			root := filepath.Dir(rolloutRoot(t))
			if want := "zsh -l " + root + "/all/finish-connect-rollout.zsh " + connectWavesVersion; !strings.HasSuffix(held[0], ": "+want) {
				t.Errorf("the hold is %q, want it to end with %q", held[0], want)
			}
		})
	}
}

// The script rolls the held blocks as the rollout would have: one block per
// deploy, each after Main's health, the validator and the freeze are read, and
// at any hour but the night's.
func TestFinishConnectRolloutRollsTheHeldBlocksOnePerWave(t *testing.T) {
	result := runRollout(t,
		"FAKE_WARP_VERSION="+connectWavesVersion, "FINISH_CONNECT=1", "FAKE_CONNECT_ON_RELEASE=beta g1",
		fmt.Sprintf("FAKE_CLOCK_START=%d", connectWindowDay+connectWindowAt(t, 0, "12:00")),
		// the primary has no room for the first 30 minutes
		"FAKE_DB_CPU=0.92", "FAKE_DB_CPU_FOR=1800",
	)
	if result.exitCode != 0 {
		t.Fatalf("exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	deploys := []string{}
	for _, event := range result.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\t") {
			deploys = append(deploys, event)
		}
	}
	want := []string{connectBlockDeployEvent("g2"), connectBlockDeployEvent("g3"), connectBlockDeployEvent("g4")}
	if strings.Join(deploys, "\n") != strings.Join(want, "\n") {
		t.Fatalf("deploys = %q, want %q", deploys, want)
	}
	waves := connectWaves(t, result)
	for index, wave := range waves {
		if wave.at < 1800 || wave.dbCpuDraining >= connectWaveDbCpuPeak {
			t.Errorf("%s restarted at %d s with the primary at %.3f once draining", wave.block, wave.at, wave.dbCpuDraining)
		}
		if index > 0 && wave.at-waves[index-1].at < 600 {
			t.Errorf("%s restarted %d s after %s", wave.block, wave.at-waves[index-1].at, waves[index-1].block)
		}
	}
	if waits := messagesContaining(result, "main connect: waiting until "); len(waits) != 0 {
		t.Fatalf("the script waited for a window: %q", waits)
	}

	// it refuses to guess a version
	script := filepath.Join(rolloutRoot(t), "finish-connect-rollout.zsh")
	for _, arguments := range [][]string{{}, {"g2"}, {"2026.12.22-1131"}, {connectWavesVersion, "g2"}} {
		output, err := exec.Command("zsh", append([]string{"-f", script}, arguments...)...).CombinedOutput()
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) || exitError.ExitCode() != 64 || !strings.HasPrefix(string(output), "usage: ") {
			t.Errorf("%q: %v, %s", arguments, err, output)
		}
	}
}
