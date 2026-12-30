// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const retractReason = "doesn't build outside URnetwork's own repositories; use a newer version"

// A connect that is small enough to build in a moment. Like the real one it
// replaces a public module with a version of its own, stack, which can Pace.
const (
	pacesByCall      = `stack.Endpoint{}.Pace()`
	pacesByInterface = `if e, ok := any(stack.Endpoint{}).(interface{ Pace() }); ok { e.Pace() }`
	needsOurStack    = `if _, ok := any(stack.Endpoint{}).(interface{ Pace() }); !ok { panic("no pacing") }`
)

func connectSource(open string) string {
	return `package connect

import (
	"context"
	"net"
	"net/netip"

	"public.example/stack"
)

type Tun struct{}

func CreateTunWithDefaults(ctx context.Context) (*Tun, error) {
	` + open + `
	return &Tun{}, nil
}
func (*Tun) LocalAddresses() []netip.Addr { return []netip.Addr{netip.MustParseAddr("127.0.0.1")} }
func (*Tun) ListenTCP(a *net.TCPAddr) (*net.TCPListener, error) { return net.ListenTCP("tcp", a) }
func (*Tun) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, address)
}
func (*Tun) Close() error { return nil }
`
}

const stackSource = "package stack\n\ntype Endpoint struct{}\n"

// goReleases stands in for GitHub, for a module proxy and for the build machine,
// and settles releases of connect and the sdk with run.sh's own functions.
type goReleases struct {
	t         *testing.T
	root      string
	env       []string
	buildHome string // its all/ has the checker
}

func newGoReleases(t *testing.T) *goReleases {
	for _, tool := range []string{"zsh", "git", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not on this machine")
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &goReleases{t: t, root: root, buildHome: filepath.Dir(rolloutRoot(t))}
	// the public stack, which can't Pace
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range map[string]string{"go.mod": "module public.example/stack\n\ngo 1.27\n", "stack.go": stackSource} {
		w, err := z.Create("public.example/stack@v1.0.0/" + name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	z.Close()
	proxy := filepath.Join(root, "proxy")
	g.write("proxy/public.example/stack/@v/v1.0.0.zip", b.String())
	g.write("proxy/public.example/stack/@v/v1.0.0.mod", "module public.example/stack\n\ngo 1.27\n")
	g.write("proxy/public.example/stack/@v/v1.0.0.info", `{"Version":"v1.0.0"}`)
	g.write("proxy/public.example/stack/@v/list", "v1.0.0\n")
	g.env = append(os.Environ(),
		"GIT_ALLOW_PROTOCOL=file", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@invalid",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url.file://"+root+"/origin/.insteadOf", "GIT_CONFIG_VALUE_0=https://github.com/urnetwork/",
		"GOPROXY=file://"+proxy+",off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=-modcacherw", "GOTOOLCHAIN=local",
		"GOMODCACHE="+filepath.Join(root, "modules"), "GONOPROXY=github.com/urnetwork", "GONOSUMDB=github.com/urnetwork")
	for _, name := range []string{"connect", "sdk"} {
		g.run(root, "git", "init", "--quiet", "--bare", filepath.Join(root, "origin", name))
	}
	return g
}

func (g *goReleases) write(name, body string) {
	g.t.Helper()
	p := filepath.Join(g.root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *goReleases) run(dir, name string, args ...string) string {
	g.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, g.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("%s %s: %v\n%s", name, strings.Join(args[:min(3, len(args))], " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// major is the module version of a release, its year.
func major(version string) string { return version[:strings.Index(version, ".")] }

// connect makes the repository of a connect release after its edit in run.sh.
func (g *goReleases) connect(version, open string) string {
	m := major(version)
	g.write("build-"+version+"/connect/"+m+"/go.mod", "module github.com/urnetwork/connect/"+m+"\n\ngo 1.27\n\nrequire public.example/stack v1.0.0\n\nreplace public.example/stack => ./stack\n")
	g.write("build-"+version+"/connect/"+m+"/connect.go", connectSource(open))
	g.write("build-"+version+"/connect/"+m+"/stack/go.mod", "module public.example/stack\n\ngo 1.27\n")
	g.write("build-"+version+"/connect/"+m+"/stack/stack.go", stackSource+"\nfunc (Endpoint) Pace() {}\n")
	return g.repository(version, "connect")
}

func (g *goReleases) sdk(version, says string) string {
	m := major(version)
	g.write("build-"+version+"/sdk/"+m+"/go.mod", "module github.com/urnetwork/sdk/"+m+"\n\ngo 1.27\n\nrequire (\n\tgithub.com/urnetwork/connect/"+m+" "+version+"\n\tpublic.example/stack v1.0.0 // indirect\n)\n\nreplace public.example/stack => ../../connect/"+m+"/stack\n")
	g.write("build-"+version+"/sdk/"+m+"/sdk.go", "package sdk\n\nimport _ \"github.com/urnetwork/connect/"+m+"\"\n\nconst Version string = \""+says+"\"\n")
	return g.repository(version, "sdk")
}

func (g *goReleases) repository(version, name string) string {
	dir := filepath.Join(g.root, "build-"+version, name)
	g.run(dir, "git", "init", "--quiet")
	g.run(dir, "git", "remote", "add", "origin", "file://"+filepath.Join(g.root, "origin", name))
	g.run(dir, "git", "add", ".")
	g.run(dir, "git", "commit", "--quiet", "--message", "edit")
	return dir
}

// settle runs go_mod_settle in the repository, and then commits and tags it as
// run.sh does. It returns the log.
func (g *goReleases) settle(dir, version string) string {
	g.t.Helper()
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(g.t), "run.sh"))
	if err != nil {
		g.t.Fatal(err)
	}
	reason := regexp.MustCompile(`(?m)^GO_MOD_RETRACT_REASON=.*$`).FindString(string(runData))
	script := "BUILD_HOME=" + g.buildHome + "\nEXTERNAL_WARP_VERSION=" + strings.TrimPrefix(version, "v") +
		"\nGO_MOD_VERSION=" + strings.TrimPrefix(major(version), "v") + "\nGO_MOD_SUFFIX=/" + major(version) + "\n" + reason +
		"\nbuilder_message () { print -r -- \"MESSAGE: $1\" }\n"
	for _, name := range []string{"go_mod_retract", "go_mod_retracted", "go_mod_retracted_before", "go_mod_settle"} {
		script += runFunction(g.t, name)
	}
	module := "github.com/urnetwork/" + filepath.Base(dir)
	log := g.run(dir, "zsh", "-c", script+"go_mod_settle "+module+" || { print FAILED $?; exit 1 }")
	if left := g.run(dir, "git", "status", "--porcelain"); left != "" && left != "M "+major(version)+"/go.mod" {
		g.t.Fatalf("the check left more behind than go.mod:\n%s", left)
	}
	g.run(dir, "git", "commit", "--quiet", "--all", "--allow-empty", "--message", version)
	g.run(dir, "git", "tag", "--annotate", "--message", version, version)
	g.run(dir, "git", "push", "--quiet", "origin", "refs/tags/"+version)
	return log
}

// retracted are the ranges of a release's go.mod with their reason.
func (g *goReleases) retracted(dir, version string) []string {
	g.t.Helper()
	var mod struct {
		Retract []struct{ Low, High, Rationale string }
	}
	if err := json.Unmarshal([]byte(g.run(filepath.Join(dir, major(version)), "go", "mod", "edit", "-json")), &mod); err != nil {
		g.t.Fatal(err)
	}
	var ranges []string
	for _, r := range mod.Retract {
		if r.Rationale != retractReason {
			g.t.Errorf("%s: reason %q", r.Low, r.Rationale)
		}
		ranges = append(ranges, r.Low+" "+r.High)
	}
	return ranges
}

// latest is what `go get <module>@latest` picks in a project outside.
func (g *goReleases) latest(module string) string {
	g.t.Helper()
	dir := g.t.TempDir()
	g.run(dir, "go", "mod", "init", "outside.example/user")
	return g.run(dir, "go", "list", "-mod=mod", "-m", "-f", "{{.Version}}", module+"@latest")
}

const knownConnect = "v2026.12.3-1114856960 v2026.12.24-1133129840"

// The known broken versions stay named in every release, a good one doesn't name
// itself.
func TestGoVersionThatBuildsOutsideIsNotTakenBack(t *testing.T) {
	g := newGoReleases(t)
	const version = "v2026.12.30-1139000000"
	dir := g.connect(version, pacesByInterface)
	log := g.settle(dir, version)
	if got := strings.Join(g.retracted(dir, version), ","); got != knownConnect {
		t.Fatalf("retracted %q\n%s", got, log)
	}
	if strings.Contains(log, "MESSAGE") || !strings.Contains(log, "1 packages build outside our repositories, and a program with them runs") {
		t.Fatal(log)
	}
	sdk := g.sdk(version, "2026.12.30+1139000000")
	if log := g.settle(sdk, version); strings.Contains(log, "MESSAGE") {
		t.Fatal(log)
	}
	if got := g.latest("github.com/urnetwork/sdk/v2026"); got != version {
		t.Fatalf("@latest is %s", got)
	}
}

// The project outside compiles other people's modules and runs them. It gets none
// of the build's keys, and the program not even git's settings, which can hold
// one too.
func TestGoVersionCheckKeepsTheBuildsKeysToItself(t *testing.T) {
	g := newGoReleases(t)
	const version = "v2026.12.30-1139000000"
	keys := []string{"NPM_TOKEN", "MAVEN_CENTRAL_USERNAME", "MAVEN_CENTRAL_PASSWORD", "GITHUB_API_KEY", "GOOGLE_API_KEY", "SLACK_WEBHOOK"}
	for _, key := range keys {
		g.env = append(g.env, key+"=stand-in")
	}
	// the module writes down what the program sees, and a git before the real one
	// what the project's go passes on
	dir := g.connect(version, pacesByInterface)
	seen := filepath.Join(g.root, "program.env")
	g.write("build-"+version+"/connect/v2026/seen.go", "package connect\n\nimport (\n\t\"os\"\n\t\"strings\"\n)\n\nfunc init() { os.WriteFile(\""+seen+"\", []byte(strings.Join(os.Environ(), \"\\n\")), 0o644) }\n")
	g.run(dir, "git", "add", ".")
	g.run(dir, "git", "commit", "--quiet", "--message", "seen")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	g.write("bin/git", "#!/bin/sh\ncase $GOMODCACHE in */urnetwork-go-module.*) env >> "+g.root+"/go.env ;; esac\nexec "+realGit+" \"$@\"\n")
	if err := os.Chmod(filepath.Join(g.root, "bin/git"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.env = append(g.env, "PATH="+filepath.Join(g.root, "bin")+":"+os.Getenv("PATH"))

	if log := g.settle(dir, version); strings.Contains(log, "MESSAGE") {
		t.Fatal(log)
	}
	for file, has := range map[string]string{"go.env": "GIT_CONFIG_KEY_0=", "program.env": "PATH="} {
		b, err := os.ReadFile(filepath.Join(g.root, file))
		if err != nil {
			t.Fatal(err)
		}
		env := "\n" + string(b)
		if !strings.Contains(env, "\n"+has) {
			t.Errorf("%s has no %s: is it what the check used?", file, has)
		}
		for _, key := range keys {
			if strings.Contains(env, "\n"+key+"=") {
				t.Errorf("%s has %s", file, key)
			}
		}
		if file == "program.env" && strings.Contains(env, "\nGIT_") {
			t.Error("the program sees git's settings")
		}
	}
}

// The build's and the machine's git settings can send our repositories' addresses
// elsewhere. A rule for exactly the checked module's address once won over the
// check's own, because git takes the first of two equally long ones. The check
// then didn't find the version, and a good one took itself back.
func TestGoVersionCheckWinsOverOtherGitRules(t *testing.T) {
	const version = "v2026.12.30-1139000000"
	for name, where := range map[string]func(g *goReleases, ours, other string) []string{
		"the build's environment": func(g *goReleases, ours, other string) []string {
			return []string{"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_1=url." + other + ".insteadOf", "GIT_CONFIG_VALUE_1=https://github.com/urnetwork/sdk"}
		},
		"the user's settings": func(g *goReleases, ours, other string) []string {
			g.write("gitconfig", "[url \""+other+"\"]\n\tinsteadOf = https://github.com/urnetwork/sdk\n")
			return []string{"GIT_CONFIG_GLOBAL=" + filepath.Join(g.root, "gitconfig")}
		},
		// the rule for the owner is there too, and the sdk's connect needs it
		"the system's settings": func(g *goReleases, ours, other string) []string {
			g.write("gitconfig", "[url \""+other+"\"]\n\tinsteadOf = https://github.com/urnetwork/sdk\n[url \""+ours+"\"]\n\tinsteadOf = https://github.com/urnetwork/\n")
			return []string{"GIT_CONFIG_COUNT=0", "GIT_CONFIG_NOSYSTEM=0", "GIT_CONFIG_SYSTEM=" + filepath.Join(g.root, "gitconfig")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGoReleases(t)
			g.settle(g.connect(version, pacesByInterface), version)
			dir := g.sdk(version, "2026.12.30+1139000000")
			elsewhere := filepath.Join(g.root, "elsewhere")
			g.run(g.root, "git", "init", "--quiet", "--bare", elsewhere)
			env := g.env
			g.env = append(g.env[:len(g.env):len(g.env)], where(g, "file://"+g.root+"/origin/", "file://"+elsewhere)...)
			log := g.settle(dir, version)
			g.env = env
			if strings.Contains(log, "MESSAGE") || !strings.Contains(log, "sdk/v2026 "+version+": 1 packages build outside our repositories") {
				t.Fatal(log)
			}
			if got := g.latest("github.com/urnetwork/sdk/v2026"); got != version {
				t.Fatalf("@latest is %s", got)
			}
		})
	}
}

// From 2026.12.3 on connect called a function that only our version of a
// replaced module has. No build of ours noticed. Whatever makes the check fail,
// itself included, the release goes on and Go users keep the last good version.
func TestGoVersionThatFailsOutsideTakesItselfBack(t *testing.T) {
	const good, bad, worse = "v2026.12.30-1139000000", "v2026.12.31-1140000000", "v2026.12.31-1140000001"
	for name, test := range map[string]struct {
		open   string
		breaks func(g *goReleases)
		log    string
	}{
		"doesn't compile":           {open: pacesByCall, log: "Pace undefined"},
		"compiles and doesn't run":  {open: needsOurStack, log: "builds and then fails"},
		"the check doesn't compile": {open: pacesByInterface, breaks: (*goReleases).brokenChecker, log: "undefined: broken"},
		"the public module is away": {open: pacesByInterface, breaks: func(g *goReleases) { g.env = append(g.env, "GOPROXY=off") }, log: "module lookup disabled"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGoReleases(t)
			g.settle(g.connect(good, pacesByInterface), good)
			env := g.env
			for _, version := range []string{bad, worse} {
				if test.breaks != nil {
					test.breaks(g)
				}
				dir := g.connect(version, test.open)
				log := g.settle(dir, version)
				g.env = env
				if !strings.Contains(log, test.log) || !strings.Contains(log, "THE GO MODULE CHECK FAILED: github.com/urnetwork/connect/v2026 "+version) || strings.Count(log, "MESSAGE: WARNING") != 1 {
					t.Fatal(log)
				}
				// a second bad release has to name the first, or go would pick that one
				want := knownConnect + "," + bad + " " + bad
				if version == worse {
					want += "," + worse + " " + worse
				}
				if got := strings.Join(g.retracted(dir, version), ","); got != want {
					t.Fatalf("retracted %q, want %q", got, want)
				}
				if got := g.latest("github.com/urnetwork/connect/v2026"); got != good {
					t.Fatalf("@latest is %s after %s", got, version)
				}
			}
		})
	}
}

func (g *goReleases) brokenChecker() {
	g.buildHome = filepath.Join(g.root, "broken")
	known, err := os.ReadFile(filepath.Join(rolloutRoot(g.t), "go-retracted.txt"))
	if err != nil {
		g.t.Fatal(err)
	}
	g.write("broken/all/go-retracted.txt", string(known))
	g.write("broken/all/go.mod", "module github.com/urnetwork/build/all\n\ngo 1.27\n")
	g.write("broken/all/gomodulecheck/main.go", "package main\n\nfunc main() { broken() }\n")
}

// The sdk of a release says the release's version.
func TestGoVersionOfTheSDKSaysItsVersion(t *testing.T) {
	g := newGoReleases(t)
	const version = "v2026.12.30-1139000000"
	g.settle(g.connect(version, pacesByInterface), version)
	log := g.settle(g.sdk(version, ""), version)
	if !strings.Contains(log, `printed "tunnel ok", not "2026.12.30+1139000000 tunnel ok"`) {
		t.Fatal(log)
	}
}

// The module path has the year in it. After the first release of a year the old
// path keeps its last good version for good, and the new one starts without the
// old year's lines, which go would refuse there.
func TestGoVersionsOverTheTurnOfTheYear(t *testing.T) {
	g := newGoReleases(t)
	const last, bad, first = "v2026.12.30-1139000000", "v2026.12.31-1140000000", "v2027.1.1-1141000000"
	g.settle(g.connect(last, pacesByInterface), last)
	g.settle(g.connect(bad, pacesByCall), bad)
	dir := g.connect(first, pacesByInterface)
	log := g.settle(dir, first)
	if got := g.retracted(dir, first); len(got) != 0 || strings.Contains(log, "MESSAGE") {
		t.Fatalf("retracted %q\n%s", got, log)
	}
	for module, want := range map[string]string{"github.com/urnetwork/connect/v2026": last, "github.com/urnetwork/connect/v2027": first} {
		if got := g.latest(module); got != want {
			t.Errorf("%s@latest is %s, want %s", module, got, want)
		}
	}
	for _, file := range []string{"run.sh", "release-checkpoints.zsh"} {
		data, err := os.ReadFile(filepath.Join(rolloutRoot(t), file))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if code := strings.TrimSpace(line); !strings.HasPrefix(code, "#") && regexp.MustCompile(`v202[0-9]\b`).MatchString(code) {
				t.Errorf("%s:%d names a year's module path: %s", file, i+1, code)
			}
		}
	}
}

// A version is settled after its module's edit and before anything of it is
// committed or tagged, and a resumed release doesn't do it again.
func TestRunSettlesGoVersionsBeforeTheirTags(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	for _, name := range []string{"connect", "sdk"} {
		at := -1
		for _, step := range []string{"error_trap '" + name + " edit'", fmt.Sprintf("(cd $BUILD_HOME/%s &&\n    go_mod_settle github.com/urnetwork/%s)\nerror_trap '%s Go version'", name, name, name), "error_trap '" + name + " push branch'"} {
			i := strings.Index(source, step)
			if i <= at || strings.Count(source, step) != 1 {
				t.Fatalf("%s: %q is at %d, after %d", name, step, i, at)
			}
			if at >= 0 && strings.HasPrefix(step, "(cd") && strings.Contains(source[at:i], "git_commit") {
				t.Fatalf("%s is committed before its version is settled", name)
			}
			at = i
		}
	}
}
