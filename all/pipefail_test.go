// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// With pipefail, "program | grep -q word" fails although the word is there, when
// grep stops at its match before the program has written everything. It depends
// on timing and on the length of the output. Here each script's own line reads
// a program that has much more to say after the match.
func TestScriptsFindAWordInALongOutput(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"emulator", "geckodriver", "go", "readelf", "xcrun"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nprintf '%s\\n' \"$SAYS\"\nyes filler | head -n 100000\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, script string
		// the line of the script right before this text decides
		before string
		set    string
		// what the program says first, and what the line then decides
		says, other   string
		found, absent string
	}{
		{"webkit in the Linux app", "linux/verify.sh", `      fail "GUI does not link webkitgtk`, `APPDIR=x`, "NEEDED libwebkitgtk-6.0.so.4", "NEEDED libgtk-4.so.1", "taken", "not taken"},
		{"existing Android device", "android/setup.sh", `  if [ "$recreate" -eq 1 ]; then`, `emulator=emulator avd_name=ours`, "ours", "theirs", "taken", "not taken"},
		{"missing Android device", "android/setup.sh", `  echo ">>> creating $avd_name from $image"`, `emulator=emulator avd_name=ours`, "ours", "theirs", "not taken", "taken"},
		{"geckodriver's version", "web/setup.sh", `  case "$(uname -s)-$(uname -m)" in`, `geckodriver_bin=$BIN/geckodriver`, "geckodriver 0.37.1", "geckodriver 0.36.0", "not taken", "taken"},
		{"Windows edition", "windows/setup.sh", `    win_die "$(basename "$iso") does not contain`, `WIN_ISO_EDITIONS="$(emulator)" WIN_REQUIRED_EDITION="Windows 11 Pro"`, "Windows 11 Pro", "Windows 11 Home", "not taken", "taken"},
		{"soft float on MIPS", "go-mips-env.sh", `        echo "error: $2 ($1) is not softfloat" >&2`, `float_env=GOMIPS=softfloat; set -- mips program`, "\tbuild\tGOMIPS=softfloat", "\tbuild\tGOMIPS=hardfloat", "not taken", "taken"},
		{"iPhone 17 simulator", "apple/setup.sh", `  [ -n "$device_type" ] || device_type=`, "", "iPhone 17 (type-17)", "iPhone 16 (type-16)", "type-17", ""},
		{"any iPhone simulator", "apple/setup.sh", `  [ -n "$device_type" ] || { echo "ERROR: no iPhone`, "device_type=", "iPhone 16 (type-16)", "iPad (type-pad)", "type-16", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(rolloutRoot(t), filepath.FromSlash(test.script)))
			if err != nil {
				t.Fatal(err)
			}
			head, _, ok := strings.Cut(string(data), "\n"+test.before)
			if !ok || strings.Count(string(data), "\n"+test.before) != 1 {
				t.Fatalf("%s has no single %q", test.script, test.before)
			}
			line := head[strings.LastIndex(head, "\n")+1:]
			body := "set -euo pipefail\n" + test.set + "\n" + line + "\n"
			if strings.HasSuffix(line, "; then") {
				body += "echo taken\nelse\necho not taken\nfi\n"
			} else {
				body += "echo \"$device_type\"\n"
			}
			for says, want := range map[string]string{test.says: test.found, test.other: test.absent} {
				command := exec.Command("bash", "-c", body)
				command.Env = environmentWith("PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "BIN="+bin, "SAYS="+says)
				out, err := command.CombinedOutput()
				if got := strings.TrimSpace(string(out)); err != nil || got != want {
					t.Errorf("the program says %q: got %q, %v; want %q\n%s", says, got, err, want, line)
				}
			}
		})
	}
}
