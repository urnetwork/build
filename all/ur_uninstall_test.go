// The public uninstall script runs only under a private prefix, with no access to a real service manager or sudo.
package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The fixture PATH contains only the logging stand-ins and the few ordinary utilities the script uses.
type uninstallFixture struct {
	cacheRoot string
	root      string
	script    string
	// the package that the build record names, by which the script knows ur
	program string
	state   string
	prefix  string
	log     string
}

// Refuse to run if the production prefix or the terminal prompt escaped substitution.
func newUninstallFixture(t *testing.T, platform string) *uninstallFixture {
	t.Helper()
	public := filepath.Join(rolloutRoot(t), "..", "..", "mmm", "ur.io", "astro", "public", "app", "uninstall.sh")
	if _, err := os.Stat(public); os.IsNotExist(err) {
		t.Skip("needs the sibling site checkout")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "tools")
	fixture := &uninstallFixture{root: root, script: filepath.Join(root, "uninstall.sh"), program: "github.com/urnetwork/sidecar/cli/ur", state: filepath.Join(root, "state", "ur", "default"), prefix: filepath.Join(root, "local"), log: filepath.Join(root, "events")}
	if platform == "Darwin" {
		fixture.state = filepath.Join(root, "Library", "Application Support", "ur", "default")
	}
	source := strings.NewReplacer(
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "PATH=\"$ROOT/tools\"",
		"prefix=/usr/local", "prefix=\"$ROOT/local\"",
		"package=/usr/bin", "package=\"$ROOT/package\"",
		"library=/Library", "library=\"$ROOT/system-library\"",
		"logs=/var/log", "logs=\"$ROOT/logs\"",
		"systemd=/etc/systemd/system", "systemd=\"$ROOT/systemd\"",
		"libexec=/usr/local/libexec/urnetwork", "libexec=\"$ROOT/libexec\"",
		"system_update=/etc/ur/update.json", "system_update=\"$ROOT/update.json\"",
		"/dev/tty", "$ROOT/no-terminal",
	).Replace(readTestFile(t, public))
	for _, unexpected := range []string{"/usr/", "/etc/", "/var/", "=/Library", "/dev/tty", "/bin/sudo", "/sbin/"} {
		if strings.Contains(source, unexpected) {
			t.Fatalf("script still names %s", unexpected)
		}
	}
	copyTestContent(t, fixture.script, source)
	copyTestContent(t, fixture.log, "")
	copyTestContent(t, filepath.Join(fixture.state, "sidecar.json"), "keep")
	copyTestContent(t, filepath.Join(fixture.state, "harness", "claude.json"), "{\n  \"path\": \"recorded-harness\"\n}\n")
	copyTestContent(t, filepath.Join(filepath.Dir(fixture.state), "update.json"), "state")
	copyTestContent(t, filepath.Join(root, "update.json"), "administrator")
	writeTestScript(t, filepath.Join(root, "other", "ur"), "#!/bin/sh\nexit 99\n")
	writeTestScript(t, filepath.Join(bin, "uname"), "#!/bin/sh\necho "+platform+"\n")
	writeTestScript(t, filepath.Join(bin, "id"), "#!/bin/sh\necho 501\n")
	writeTestScript(t, filepath.Join(bin, "sudo"), `#!/bin/sh
echo "sudo $*" >> "$EVENTS"
case "$1" in
    rm|rmdir)
        for value in "$@"; do
            case "$value" in rm|rmdir|-f|-rf|"$ROOT"/local/*|"$ROOT"/systemd/*|"$ROOT"/libexec/*) ;; *) exit 91 ;; esac
        done
        exec "$@" ;;
    systemctl) exec "$@" ;;
    apt-get|dpkg|dnf|rpm|pacman|pkgutil) exit 0 ;;
    *) exit 92 ;;
esac
`)
	for _, tool := range []string{"launchctl", "systemctl", "codesign"} {
		writeTestScript(t, filepath.Join(bin, tool), "#!/bin/sh\necho \""+tool+" $*\" >> \"$EVENTS\"\n")
	}
	for _, tool := range []string{"du", "grep", "awk", "sed", "rm", "rmdir", "readlink", "sort"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		fixture.link(t, path, filepath.Join(bin, tool))
	}
	return fixture
}

// Make a synthetic release whose executable records ordinary calls, or a broken one with the same build marker.
func (self *uninstallFixture) install(t *testing.T, broken bool) {
	t.Helper()
	target := filepath.Join(self.prefix, "lib", "ur", "0.0.1-1", "ur")
	executable := "#!/bin/sh\n# Go buildinf:\n# path\t" + self.program + "\n"
	if broken {
		executable += "exit 1\n"
	}
	executable += `echo "ur $*" >> "$EVENTS"
if [ "$3" = --purge ]; then rm -f "$ROOT/state/ur/default/sidecar.json"; fi
exit 0
`
	writeTestScript(t, target, executable)
	for _, name := range []string{"ur-engine", "ur-go-tool", "ur-go-library.zip"} {
		copyTestContent(t, filepath.Join(filepath.Dir(target), name), "x\n")
	}
	// the archive's own links in the release's folder, and install.sh's where the PATH reaches
	for _, name := range []string{"git-remote-ur", "git-credential-ur"} {
		self.link(t, "ur", filepath.Join(filepath.Dir(target), name))
		self.link(t, "ur", filepath.Join(self.prefix, "bin", name))
	}
	self.link(t, target, filepath.Join(self.prefix, "bin", "ur"))
}

// A symlink under this test's private root.
func (self *uninstallFixture) link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// Supply no inherited user settings, shell startup files, or terminal.
func (self *uninstallFixture) run(t *testing.T, args ...string) (string, string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", append([]string{self.script}, args...)...)
	cmd.Dir = self.root
	cmd.Env = []string{"ROOT=" + self.root, "EVENTS=" + self.log, "HOME=" + self.root, "PATH=" + filepath.Join(self.root, "other"), "XDG_STATE_HOME=" + filepath.Join(self.root, "state")}
	if self.cacheRoot != "" {
		cmd.Env = append(cmd.Env, "XDG_CACHE_HOME="+self.cacheRoot)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("uninstall: %v\n%s\n%s", err, output, readTestFile(t, self.log))
	}
	if readTestFile(t, filepath.Join(self.root, "update.json")) != "administrator" {
		t.Fatal("changed the administrator's settings")
	}
	if _, err := os.Stat(filepath.Join(self.root, "other", "ur")); err != nil {
		t.Fatal("removed unrelated command")
	}
	return string(output), readTestFile(t, self.log)
}

// A dry run and a pipe without consent leave even the update state untouched. Data consent is separate.
func TestUninstallScriptConsent(t *testing.T) {
	for _, purge := range []bool{false, true} {
		f := newUninstallFixture(t, "Linux")
		f.install(t, false)
		// each plan asks ur itself whether it runs, and nothing else
		asked := ""
		for _, args := range [][]string{{"--yes", "--dry-run", "--purge"}, nil} {
			output, events := f.run(t, args...)
			asked += "ur --version\n"
			if events != asked || !strings.Contains(output, "recorded-harness") || !strings.Contains(output, "other/ur") || readTestFile(t, filepath.Join(filepath.Dir(f.state), "update.json")) != "state" {
				t.Fatalf("unexpected plan or action: %q\n%s", events, output)
			}
		}
		args := []string{"--yes"}
		if purge {
			args = append(args, "--purge")
		}
		_, events := f.run(t, args...)
		if !strings.HasPrefix(events, asked+"ur --version\nur --instance=default uninstall --all --yes\nur --instance=default uninstall-daemon") || strings.Contains(events, "--purge") != purge || !strings.Contains(events, "sudo rm -f ") {
			t.Fatal(events)
		}
		if _, err := os.Stat(filepath.Join(f.state, "sidecar.json")); os.IsNotExist(err) != purge {
			t.Fatal("wrong data decision")
		}
		for _, path := range []string{filepath.Join(f.prefix, "bin", "ur"), filepath.Join(f.prefix, "bin", "git-remote-ur"), filepath.Join(f.prefix, "bin", "git-credential-ur"),
			filepath.Join(f.prefix, "lib", "ur", "0.0.1-1"), filepath.Join(filepath.Dir(f.state), "update.json")} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("left %s", path)
			}
		}
	}
}

// A ur that holds copies of repositories with work that is nowhere else refuses the purge until its own flag says that they
// may go. The script takes that flag and hands it on: without it the instance stays whole, its data with it, and with it the
// data goes. The flag alone asks for no data to go.
func TestUninstallScriptHandsOnTheWorkingCopiesFlag(t *testing.T) {
	for _, c := range []struct {
		args  []string
		asked string
		whole bool
		gone  bool
	}{
		{args: []string{"--yes", "--purge"}, asked: "uninstall-daemon --purge\n", whole: true},
		{args: []string{"--yes", "--purge", "--delete-working-copies"}, asked: "uninstall-daemon --purge --delete-working-copies\n", gone: true},
		{args: []string{"--yes", "--delete-working-copies"}, asked: "uninstall-daemon\n"},
	} {
		f := newUninstallFixture(t, "Linux")
		f.install(t, false)
		writeTestScript(t, filepath.Join(f.prefix, "lib", "ur", "0.0.1-1", "ur"), "#!/bin/sh\n# Go buildinf:\n# path\t"+f.program+`
echo "ur $*" >> "$EVENTS"
case "$2 $3 $4" in
"uninstall-daemon --purge --delete-working-copies") rm -rf "$ROOT/state/ur/default" ;;
"uninstall-daemon --purge "*) echo "uninstall stopped: a working copy" >&2; exit 1 ;;
esac
exit 0
`)
		cmd := exec.Command("/bin/sh", append([]string{f.script}, c.args...)...)
		cmd.Dir = f.root
		cmd.Env = []string{"ROOT=" + f.root, "EVENTS=" + f.log, "HOME=" + f.root, "PATH=" + filepath.Join(f.root, "other"), "XDG_STATE_HOME=" + filepath.Join(f.root, "state")}
		output, err := cmd.CombinedOutput()
		if events := readTestFile(t, f.log); !strings.Contains(events, "ur --instance=default "+c.asked) || (err != nil) != c.whole || strings.Contains(string(output), "Instance default, whole") != c.whole {
			t.Errorf("%q: %v, ran\n%s\n%s", c.args, err, events, output)
		}
		if _, err := os.Stat(filepath.Join(f.state, "sidecar.json")); os.IsNotExist(err) != c.gone {
			t.Errorf("%q: wrong data decision: %v\n%s", c.args, err, output)
		}
	}
}

// A broken installation cannot sign out or assess a store. Leave data and unrelated browser entries in place.
func TestUninstallScriptBrokenCommand(t *testing.T) {
	f := newUninstallFixture(t, "Linux")
	f.install(t, true)
	config := filepath.Join(f.root, ".config")
	service := filepath.Join(config, "systemd", "user", "ur@default.service")
	copyTestContent(t, service, "ExecStart=\""+f.prefix+"/bin/ur\" daemon\n")
	manifest := filepath.Join(config, "chromium", "NativeMessagingHosts", "network.ur.ur.json")
	other := filepath.Join(config, "google-chrome", "NativeMessagingHosts", "network.ur.ur.json")
	copyTestContent(t, manifest, "{\"path\":\""+f.state+"/native-host/ur-native-host\"}")
	copyTestContent(t, other, "foreign")
	output, events := f.run(t, "--yes", "--purge")
	if !strings.Contains(output, "revoke this device from another of your devices") || !strings.Contains(events, "systemctl --user disable --now") || strings.Contains(events, "uninstall-daemon") || readTestFile(t, filepath.Join(f.state, "sidecar.json")) != "keep" || readTestFile(t, other) != "foreign" {
		t.Fatalf("%s\n%s", output, events)
	}
	for _, path := range []string{service, manifest} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("left %s", path)
		}
	}
}

// Check the ordinary package path and the older signed macOS bundle with its receipt.
func TestUninstallScriptOwners(t *testing.T) {
	// a computer with dpkg and no apt-get has the package removed by dpkg itself
	for _, by := range []struct{ apt, removes, not string }{
		{"apt-get", "sudo apt-get remove -y ur\n", "dpkg -r"},
		{"", "sudo dpkg -r ur\n", "apt-get"},
	} {
		f := newUninstallFixture(t, "Linux")
		if by.apt != "" {
			writeTestScript(t, filepath.Join(f.root, "tools", by.apt), "#!/bin/sh\nexit 99\n")
		}
		writeTestScript(t, filepath.Join(f.root, "tools", "dpkg"), "#!/bin/sh\necho 'ur: package'\n")
		writeTestScript(t, filepath.Join(f.root, "tools", "dpkg-query"), "#!/bin/sh\necho 'URnetwork <support@ur.io>'\n")
		writeTestScript(t, filepath.Join(f.root, "package", "ur"), "#!/bin/sh\nexit 0\n")
		if _, events := f.run(t, "--yes"); !strings.Contains(events, by.removes) || strings.Contains(events, by.not) {
			t.Fatalf("with apt-get %q: %s", by.apt, events)
		}
	}
	f := newUninstallFixture(t, "Darwin")
	bundle := filepath.Join(f.prefix, "lib", "ur", "ur.app", "Contents", "MacOS", "ur")
	writeTestScript(t, bundle, "#!/bin/sh\nexit 0\n")
	f.link(t, bundle, filepath.Join(f.prefix, "bin", "ur"))
	writeTestScript(t, filepath.Join(f.root, "tools", "pkgutil"), "#!/bin/sh\necho usr/local/lib/ur/ur.app/Contents/MacOS/ur\n")
	output, events := f.run(t, "--yes")
	if !strings.Contains(output, ".pkg network.ur.cli") || !strings.Contains(events, "6BGU69Q742") || !strings.Contains(events, "sudo pkgutil --forget network.ur.cli") {
		t.Fatalf("%s\n%s", output, events)
	}
}

// A surviving release is independently verifiable. Neither a regular helper nor a foreign release is ours to remove.
func TestUninstallScriptPartialInstall(t *testing.T) {
	f := newUninstallFixture(t, "Linux")
	f.install(t, true)
	helper := filepath.Join(f.prefix, "bin", "git-credential-ur")
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	copyTestContent(t, helper, "not ours")
	lib := filepath.Join(f.prefix, "lib", "ur")
	// a release from before ur's program moved to cli/ur
	current := readTestFile(t, filepath.Join(lib, "0.0.1-1", "ur"))
	old := filepath.Join(lib, "0.0.0-1", "ur")
	copyTestContent(t, old, strings.Replace(current, "sidecar/cli/ur\n", "sidecar/cli\n", 1))
	// another program of ours isn't ur
	engine := filepath.Join(lib, "0.0.0-3", "ur")
	engineContent := strings.Replace(current, "sidecar/cli/ur\n", "sidecar/cli/ur-engine\n", 1)
	copyTestContent(t, engine, engineContent)
	foreign := filepath.Join(lib, "0.0.0-2", "ur")
	copyTestContent(t, foreign, "not ours")
	archive := filepath.Join(lib, ".incoming", "ur-0.0.2-1-linux-amd64.tar.gz")
	copyTestContent(t, archive, "partial")
	output, events := f.run(t, "--dry-run")
	if events != "" || !strings.Contains(output, "0.0.0-1") || !strings.Contains(output, "0.0.1-1") || !strings.Contains(output, ".incoming") {
		t.Fatal(output, events)
	}
	f.run(t, "--yes")
	for _, path := range []string{old, archive} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("left", path)
		}
	}
	for _, path := range []string{helper, foreign} {
		if got := readTestFile(t, path); got != "not ours" {
			t.Fatal("changed", path)
		}
	}
	if readTestFile(t, engine) != engineContent {
		t.Fatal("changed", engine)
	}
}

// ur tun's root helper on Linux goes with its two units and the link of each account that has it: an account's socket is
// stopped before its link goes, and the program goes last. A file that isn't the helper's stays.
func TestUninstallScriptTunHelper(t *testing.T) {
	f := newUninstallFixture(t, "Linux")
	f.install(t, false)
	units := filepath.Join(f.root, "systemd")
	account := filepath.Join(units, "sockets.target.wants", "ur-tun-helper@501.socket")
	socket := filepath.Join(units, "ur-tun-helper@.socket")
	service := filepath.Join(units, "ur-tun-helper@.service")
	program := filepath.Join(f.root, "libexec", "ur-tun-helper")
	neighbor := filepath.Join(units, "another@.socket")
	for _, path := range []string{socket, service, program, neighbor} {
		copyTestContent(t, path, "x\n")
	}
	f.link(t, socket, account)
	output, _ := f.run(t, "--dry-run")
	for _, path := range []string{account, socket, service, program} {
		if !strings.Contains(output, "Remove "+path+", ur tun's helper") {
			t.Errorf("the plan leaves out %s:\n%s", path, output)
		}
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("a dry run: %v", err)
		}
	}
	output, events := f.run(t, "--yes")
	at := -1
	for _, step := range []string{"systemctl disable --now ur-tun-helper@501.socket\n", "sudo rm -f " + account + "\n", "sudo rm -f " + program + "\n", "systemctl daemon-reload\n"} {
		next := strings.Index(events, "\n"+step)
		if next <= at {
			t.Fatalf("no %q where it belongs:\n%s\n%s", step, events, output)
		}
		at = next
	}
	for _, path := range []string{account, socket, service, program} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("left %s:\n%s", path, output)
		}
	}
	if readTestFile(t, neighbor) != "x\n" {
		t.Error("changed a unit that isn't ur's")
	}
}

// Running as root must never start the installed program or touch the caller's data and cache.
func TestUninstallScriptRoot(t *testing.T) {
	f := newUninstallFixture(t, "Linux")
	f.install(t, false)
	writeTestScript(t, filepath.Join(f.root, "tools", "id"), "#!/bin/sh\necho 0\n")
	output, events := f.run(t, "--yes", "--purge")
	if events != "" || !strings.Contains(output, "Running as root") || readTestFile(t, filepath.Join(f.state, "sidecar.json")) != "keep" || readTestFile(t, filepath.Join(filepath.Dir(f.state), "update.json")) != "state" {
		t.Fatal(events, output)
	}
	if _, err := os.Lstat(filepath.Join(f.prefix, "bin", "ur")); !os.IsNotExist(err) {
		t.Fatal("left system command")
	}
}

// A shared XDG base can put an instance literally named update at the download cache's usual path.
func TestUninstallScriptSharedCache(t *testing.T) {
	f := newUninstallFixture(t, "Linux")
	f.install(t, true)
	f.cacheRoot = filepath.Join(f.root, "state")
	data := filepath.Join(f.cacheRoot, "ur", "update", "sidecar.json")
	copyTestContent(t, data, "private")
	output, _ := f.run(t, "--yes", "--purge")
	if readTestFile(t, data) != "private" || !strings.Contains(output, "may contain instance data") {
		t.Fatal(output)
	}
}
