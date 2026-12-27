// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The cap on one run of an extracted component. It guards these tests and is no
// promise of the release: a component that waits for good, for input, for a
// helper or in a loop whose end never comes, fails its own test here instead of
// taking the whole package's time with it.
//
// Seconds alone do not tell such a run from a slow one. On a crowded Mac a run
// of a second or two takes more than ten, and most of that is waiting: for a
// processor, for the drive, for a new file to be allowed to start. Its processor
// time stays small then, as a hang's does, and a retry loop that never ends
// looks like progress. So once a run is late, the Mac's own pace is asked: small
// helpers of the component's kind run beside it, one after another, and only a
// component that outlasts all of them hangs.
type componentCapSettings struct {
	// How long a component runs before it is late. On an idle Mac a run ends
	// long before, so no helper is started for it. Zero or less: late at once.
	LateTimeout time.Duration
	// How many helpers in a row must start and end beside a late component
	// before it hangs. The default starts some 600 programs, 200 of them new
	// files; a builder-sums run, the longest that failed on a crowded Mac, starts
	// about 180. Zero or less: a late component hangs.
	HangTurnCount int
	// Starts one helper and waits for its end; index counts them from 0.
	Turn func(index int) error
}

// directory is an empty one for the helpers' files.
func defaultComponentCapSettings(directory string) *componentCapSettings {
	return &componentCapSettings{
		LateTimeout:   10 * time.Second,
		HangTurnCount: 200,
		Turn: func(index int) error {
			// what a component's fixtures cost: a shell, a tool, and a script nobody has run before
			helper := filepath.Join(directory, fmt.Sprintf("turn-%d", index))
			output, err := exec.Command("zsh", "-f", "-c", `printf '#!/bin/sh\n:\n' > "$1" && chmod 700 "$1" && "$1"`, "component-turn", helper).CombinedOutput()
			if err != nil {
				return fmt.Errorf("a helper of the component cap failed: %w\n%s", err, output)
			}
			return nil
		},
	}
}

var errComponentHung = errors.New("the component still ran after every helper of the cap had started and ended beside it")

// Run a component to its end, as CombinedOutput does, or to errComponentHung.
// Then nothing of it is left: it has its own process group, because a helper it
// waits for would live on without it and hold the output open.
func runCapped(command *exec.Cmd, settings *componentCapSettings) ([]byte, error) {
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		return nil, err
	}
	ended := make(chan error, 1)
	go func() {
		ended <- command.Wait()
	}()
	stop := func(reason error) ([]byte, error) {
		syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		<-ended
		return output.Bytes(), reason
	}

	late := time.NewTimer(settings.LateTimeout)
	defer late.Stop()
	select {
	case err := <-ended:
		return output.Bytes(), err
	case <-late.C:
	}
	for index := range settings.HangTurnCount {
		if err := settings.Turn(index); err != nil {
			return stop(err)
		}
		select {
		case err := <-ended:
			return output.Bytes(), err
		default:
		}
	}
	return stop(errComponentHung)
}

// A named pipe that stays open, so a read of it waits until something is written.
func newComponentGate(t *testing.T) (*os.File, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gate")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gate.Close() })
	return gate, path
}

// Root cause: four release tests failed on a crowded Mac because a component had
// 10 seconds by the clock. Here a component is late from its start and can end
// only after the third helper has, and its own outcome still comes back.
func TestComponentCapLetsALateComponentEnd(t *testing.T) {
	gate, path := newComponentGate(t)
	settings := defaultComponentCapSettings(t.TempDir())
	settings.LateTimeout = 0
	turn := settings.Turn
	settings.Turn = func(index int) error {
		if index == 2 {
			if _, err := gate.WriteString("go on\n"); err != nil {
				return err
			}
		}
		return turn(index)
	}
	output, err := runCapped(exec.Command("zsh", "-f", "-c", `read -r line < "$1"; print -r -- "$line"; exit 7`, "component", path), settings)
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || exitError.ExitCode() != 7 || string(output) != "go on\n" {
		t.Fatalf("a late component did not end by itself: %v\n%s", err, output)
	}
}

// Whatever a component hangs in, the cap ends it and all it started. Before, only
// the shell was killed, and the run went on until the helper it waited for ended.
func TestComponentCapStopsAComponentThatHangs(t *testing.T) {
	_, path := newComponentGate(t)
	for _, c := range []struct {
		name   string
		source string
	}{
		{"a read whose input never comes", `read -r line < "$1"`},
		{"a helper that does not end and holds the output", `zsh -f -c 'sleep 120; print ended'; print ended`},
		{"a retry loop", `while :; do sleep 0.1; done`},
		{"a loop that only computes", `while :; do :; done`},
	} {
		settings := defaultComponentCapSettings(t.TempDir())
		settings.LateTimeout = 0
		settings.HangTurnCount = 5
		turns := 0
		turn := settings.Turn
		settings.Turn = func(index int) error {
			turns++
			return turn(index)
		}
		output, err := runCapped(exec.Command("zsh", "-f", "-c", c.source, "component", path), settings)
		if !errors.Is(err, errComponentHung) || turns != 5 || bytes.Contains(output, []byte("ended")) {
			t.Errorf("%s: %v after %d helpers, want hung after 5\n%s", c.name, err, turns, output)
		}
	}
}
