// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// What bringyourctl prints when a migration's lock wait ends at its bound: a
// line of the migration itself, then the panic that ends the command.
const lockTimeoutPanic = "[migrate][1094/1094]err = ERROR: canceling statement due to lock timeout (SQLSTATE 55P03); sql = SELECT 1\n" +
	"panic: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03) [recovered, repanicked]\n\ngoroutine 1 [running]:\n"

// Runs run.sh's retry_lock_timeout over a command that ends with the given
// outputs, one per run and the last one for every run after it. An output that
// is empty ends with 0, any other with 2. Returns the exit code, the runs, and
// the messages and sleeps between them.
func runRetryLockTimeout(t *testing.T, outputs ...string) (int, int, string) {
	t.Helper()
	dir := t.TempDir()
	for index, output := range outputs {
		if err := os.WriteFile(filepath.Join(dir, string(rune('1'+index))), []byte(output), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	command := filepath.Join(dir, "migrate")
	script := `#!/bin/sh
echo run "$@" "$BRINGYOURCTL_BINARY" >> "$FIXTURE/runs"
n=$(wc -l < "$FIXTURE/runs" | tr -d ' ')
while [ ! -e "$FIXTURE/$n" ]; do n=$((n - 1)); done
cat "$FIXTURE/$n" >&2
[ ! -s "$FIXTURE/$n" ] || exit 2
`
	if err := os.WriteFile(command, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	harness := componentFunctions(t, "retry_lock_timeout") + `
builder_message() { print -r -- "message $*" >> "$FIXTURE/between"; }
sleep() { print -r -- "sleep $*" >> "$FIXTURE/between"; }
BRINGYOURCTL_BINARY=versioned retry_lock_timeout "$FIXTURE/migrate" db migrate
`
	run := exec.Command("zsh", "-f", "-c", harness)
	run.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "FIXTURE=" + dir}
	output, err := run.CombinedOutput()
	code := 0
	if err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) {
			t.Fatal(err)
		}
		code = exitError.ExitCode()
	}
	runs, err := os.ReadFile(filepath.Join(dir, "runs"))
	if err != nil {
		t.Fatalf("%v; output=%s", err, output)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(runs)), "\n") {
		if line != "run db migrate versioned" {
			t.Fatalf("the command ran as %q", line)
		}
	}
	between, err := os.ReadFile(filepath.Join(dir, "between"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if left, err := filepath.Glob(filepath.Join(dir, "tmp.*")); err != nil || len(left) != 0 {
		t.Fatalf("temporary files left: %v, %v", left, err)
	}
	return code, strings.Count(string(runs), "\n"), string(between)
}

// A migration that waited too long for a lock rolled back whole: the step runs
// again after a minute and goes on where it stopped.
func TestMigrationRunsAgainAfterALockTimeout(t *testing.T) {
	code, runs, between := runRetryLockTimeout(t, lockTimeoutPanic, lockTimeoutPanic, "")
	want := "message warning: a migration waited too long for a lock and changed nothing (try 1 of 5); it runs again in 60 s\nsleep 60\n" +
		"message warning: a migration waited too long for a lock and changed nothing (try 2 of 5); it runs again in 60 s\nsleep 60\n"
	if code != 0 || runs != 3 || between != want {
		t.Fatalf("exit %d after %d runs, between them:\n%s", code, runs, between)
	}
}

// A lock that never comes free stops the release after five runs, with the
// migration's own exit code.
func TestMigrationStopsAfterFiveLockTimeouts(t *testing.T) {
	code, runs, between := runRetryLockTimeout(t, lockTimeoutPanic)
	if code != 2 || runs != 5 || strings.Count(between, "sleep 60\n") != 4 {
		t.Fatalf("exit %d after %d runs, between them:\n%s", code, runs, between)
	}
}

// Every other failure stops the release at once, also one that follows a lock
// wait that the migration recovered by itself.
func TestMigrationStopsAtOnceOnAnyOtherFailure(t *testing.T) {
	for _, output := range []string{
		"panic: ERROR: relation \"example\" does not exist (SQLSTATE 42P01) [recovered, repanicked]\n",
		"lock busy: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)\npanic: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)\n",
		"Versioned bringyourctl binary is not executable\n",
	} {
		code, runs, between := runRetryLockTimeout(t, output, "")
		if code != 2 || runs != 1 || between != "" {
			t.Errorf("%q: exit %d after %d runs, between them:\n%s", output, code, runs, between)
		}
	}
}
