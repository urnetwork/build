// The skill pack's stage (skill-pack.zsh) with real git repositories and curl,
// a local server in the place of apt.ur.io and a stand-in for sidecar's
// cmd/skillpack; it reaches no network and builds no sidecar.
package allbuild

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const skillPackTestChange = "0123456789ab"

// What the stand-in for cmd/skillpack does: the real one's arguments, files,
// words and exit codes (sidecar cmd/skillpack/main.go).
const skillPackTestTool = `#!/bin/sh
printf '%s\n' "$*" >> "$SKILL_PACK_TEST_TOOL"
command="$1"
shift
accept=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    -source) source="$2" ;;
    -commit) commit="$2" ;;
    -state) state="$2" ;;
    -out) out="$2" ;;
    -accept) accept="$2" ;;
  esac
  shift 2
done
if [ "$command" = published ]; then
  cp "$out/standing.json" "$state/standing.json"
  exit
fi
[ -f "$source/skills/one/SKILL.md" ] && [ ! -e "$source/../Trainer" ] && [ -f "$state/withdrawn.txt" ] || exit 9
if [ "$SKILL_PACK_TEST_RESULT" = failed ]; then
  echo 'a line of progress' >&2
  echo 'skillpack: the synthetic table has no column license' >&2
  exit 1
fi
printf '{\n "d1": {\n  "name": "one"\n }\n}\n' > "$state/verdicts.json"
if [ "$SKILL_PACK_TEST_RESULT" = same ]; then
  echo "The skill library is as it was: 1 skills of SkillHub $commit."
  exit 3
fi
echo "The skill library changes: 1 added. 1 skills of SkillHub $commit, 0 left out."
if [ "$SKILL_PACK_TEST_RESULT" = held ] && [ "$accept" != ` + skillPackTestChange + ` ]; then
  echo 'It is held, because it is the first pack. Nothing is published, and the last pack stays.'
  echo '  added: one'
  echo 'To accept this change and no other: -accept ` + skillPackTestChange + `'
  exit 4
fi
mkdir -p "$out"
for name in statement standing.json left-out.json; do echo "$name" > "$out/$name"; done
echo "  the statement to sign: $out/statement"
`

type skillPackFixture struct {
	t         *testing.T
	dir       string
	buildHome string
	remote    string
	source    string
	// what apt.ur.io serves, by the path, and the status it answers with instead
	files  map[string][]byte
	status int
	server *httptest.Server
}

func newSkillPackFixture(t *testing.T) *skillPackFixture {
	t.Helper()
	for _, tool := range []string{"jq", "zip", "unzip", "shasum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s, a required build tool, is not installed", tool)
		}
	}
	dir := t.TempDir()
	self := &skillPackFixture{
		t: t, dir: dir, buildHome: filepath.Join(dir, "build tree"), remote: filepath.Join(dir, "build.git"),
		source: filepath.Join(dir, "Skill2Env"), files: map[string][]byte{},
	}
	self.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content, ok := self.files[strings.TrimPrefix(r.URL.Path, "/v1/")]
		switch {
		case self.status != 0:
			w.WriteHeader(self.status)
		case !ok:
			http.NotFound(w, r)
		default:
			_, _ = w.Write(content)
		}
	}))
	t.Cleanup(self.server.Close)

	runGit(t, dir, "init", "-q", "-b", "main", self.source)
	for _, setting := range []string{"uploadpack.allowFilter", "uploadpack.allowAnySHA1InWant"} {
		runGit(t, self.source, "config", setting, "true")
	}
	for _, name := range []string{"SkillHub/skills/one", "Trainer"} {
		if err := os.MkdirAll(filepath.Join(self.source, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	commitTestFile(t, self.source, "Trainer/model.py", "not a skill\n", "the rest of the repository")
	commitTestFile(t, self.source, "SkillHub/skills/one/SKILL.md", "---\ndescription: one\n---\n", "a skill")

	runGit(t, dir, "init", "-q", "--bare", "-b", "main", self.remote)
	runGit(t, dir, "clone", "-q", self.remote, self.buildHome)
	runGit(t, self.buildHome, "checkout", "-q", "-B", "main")
	runGit(t, self.buildHome, "config", "user.name", "Build Harness Test")
	runGit(t, self.buildHome, "config", "user.email", "build-harness-test@example.invalid")
	for _, name := range []string{"skill-pack", "sidecar/v2026"} {
		if err := os.MkdirAll(filepath.Join(self.buildHome, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	commitTestFile(t, self.buildHome, ".gitignore", "out\nout-skill-pack\nsidecar\n", "ignores")
	commitTestFile(t, self.buildHome, "skill-pack/withdrawn.txt", "# none\n", "nothing is withdrawn")
	runGit(t, self.buildHome, "push", "-q", "-u", "origin", "main")
	return self
}

// Runs one of the stage's functions as run.sh would, and answers its events, its
// output and its error.
func (self *skillPackFixture) run(function string, result string, env ...string) (string, string, error) {
	self.t.Helper()
	tool, eventsPath := filepath.Join(self.dir, "tool"), filepath.Join(self.dir, "events")
	if err := os.WriteFile(tool, []byte(skillPackTestTool), 0o755); err != nil {
		self.t.Fatal(err)
	}
	if err := os.WriteFile(eventsPath, nil, 0o644); err != nil {
		self.t.Fatal(err)
	}
	harness := `
source "$1/skill-pack.zsh"
eval "$2"
SKILL_PACK_SOURCE="file://$SKILL_PACK_TEST_SOURCE"
SKILL_PACK_PUBLISHED="$SKILL_PACK_TEST_PUBLISHED"
builder_message() { print -r -- "message:$1" >> "$SKILL_PACK_TEST_EVENTS"; return 1; }
go() {
    print -r -- "go:${PWD#$BUILD_HOME/} $*" >> "$SKILL_PACK_TEST_EVENTS"
    [[ "$SKILL_PACK_TEST_RESULT" != unbuilt ]] || return 1
    cp "$SKILL_PACK_TEST_BINARY" "$4"
}
"$3" || exit $?
print -r -- "result:$SKILL_PACK_RESULT $WARP_VERSION" >> "$SKILL_PACK_TEST_EVENTS"
`
	command := exec.Command("zsh", "-f", "-c", harness, "skill-pack-test", rolloutRoot(self.t),
		runFunction(self.t, "git_index_take_main")+generatedPushFunction(self.t), function)
	command.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + self.dir, "HOME=" + self.dir,
		"BUILD_HOME=" + self.buildHome, "GO_MOD_SUFFIX=/v2026", "WARP_VERSION=1.2.3+4", "EXTERNAL_WARP_VERSION=1.2.3-4",
		// a setting of the machine's, with which nothing could be fetched
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url.file:///nowhere/.insteadOf", "GIT_CONFIG_VALUE_0=file://",
		"SKILL_PACK_TEST_SOURCE=" + self.source, "SKILL_PACK_TEST_PUBLISHED=" + self.server.URL + "/v1",
		"SKILL_PACK_TEST_EVENTS=" + eventsPath, "SKILL_PACK_TEST_TOOL=" + filepath.Join(self.dir, "tool-commands"),
		"SKILL_PACK_TEST_BINARY=" + tool, "SKILL_PACK_TEST_RESULT=" + result,
	}, env...)
	output, err := command.CombinedOutput()
	events, readErr := os.ReadFile(eventsPath)
	if readErr != nil {
		self.t.Fatal(readErr)
	}
	return string(events), string(output), err
}

// A run that must not stop the release: it returns, and leaves the checkout as
// the release's journal demands, with every change committed.
func (self *skillPackFixture) refresh(result string, env ...string) (string, string) {
	self.t.Helper()
	events, output, err := self.run("refresh_skill_pack", result, env...)
	if err != nil {
		self.t.Fatalf("the skill pack stopped the release: %v\n%s\n%s", err, events, output)
	}
	if status := runGit(self.t, self.buildHome, "status", "--porcelain"); status != "" {
		self.t.Fatalf("the build repository isn't clean: %s", status)
	}
	if left, _ := filepath.Glob(filepath.Join(self.buildHome, "out", "skill-pack", "refresh.*")); len(left) != 0 {
		self.t.Fatalf("left behind: %v", left)
	}
	return events, output
}

// The files of the stage's checkpoint, by their names.
func (self *skillPackFixture) checkpoint() []string {
	self.t.Helper()
	entries, err := os.ReadDir(filepath.Join(self.buildHome, "out", "skill-pack", "release-1.2.3+4"))
	if err != nil {
		self.t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func (self *skillPackFixture) onMain(name string) string {
	self.t.Helper()
	return runGit(self.t, self.remote, "show", "main:"+name)
}

func requireSkillPackTexts(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
}

// A release makes the pack with the tool of its own sidecar, from SkillHub's
// folder alone. The pack is one file for the release Mac, and what the scan said
// goes to main. A second run with the same skills commits nothing.
func TestSkillPackIsMadeForTheReleaseMac(t *testing.T) {
	fixture := newSkillPackFixture(t)
	events, output := fixture.refresh("made")
	commit := runGit(t, fixture.source, "rev-parse", "HEAD")
	requireSkillPackTexts(t, events,
		"go:sidecar/v2026 build -trimpath -o ",
		"message:skill pack for `1.2.3-4`: The skill library changes: 1 added. 1 skills of SkillHub "+commit+", 0 left out.",
		"\nTo sign and publish it, on the release Mac: `go run . skill-pack` (factury/release)\n",
		"result:made 1.2.3+4")
	if strings.Contains(events, "the statement to sign") {
		t.Errorf("the message names a file that is gone: %s", events)
	}
	if names := fixture.checkpoint(); !slices.Equal(names, []string{"summary.txt", "urnetwork-skill-pack-1.2.3-4.zip"}) {
		t.Fatalf("checkpoint %v", names)
	}
	archive, err := zip.OpenReader(filepath.Join(fixture.buildHome, "out", "skill-pack", "release-1.2.3+4", "urnetwork-skill-pack-1.2.3-4.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	names := []string{}
	for _, file := range archive.File {
		names = append(names, file.Name)
		if len(file.Extra) != 0 {
			t.Errorf("%s says whose machine made it", file.Name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"left-out.json", "standing.json", "statement"}) {
		t.Fatalf("the pack's file holds %v", names)
	}
	requireSkillPackTexts(t, fixture.onMain("skill-pack/verdicts.json"), `"name": "one"`)
	if files := runGit(t, fixture.buildHome, "show", "--format=%s", "--name-only", "HEAD"); files != "1.2.3-4 skill pack state\n\nskill-pack/verdicts.json" {
		t.Fatalf("committed %q\n%s", files, output)
	}

	head := runGit(t, fixture.buildHome, "rev-parse", "HEAD")
	fixture.refresh("made")
	if again := runGit(t, fixture.buildHome, "rev-parse", "HEAD"); again != head {
		t.Fatal("an unchanged state was committed again")
	}
}

// A held change makes no pack and doesn't stop the release. The message names it,
// and a rerun that accepts that change, and no other, makes the pack.
func TestSkillPackHeldChangeIsAcceptedByItsName(t *testing.T) {
	fixture := newSkillPackFixture(t)
	events, _ := fixture.refresh("held")
	requireSkillPackTexts(t, events, "message:skill pack for `1.2.3-4`: warning: The skill library changes",
		"It is held, because it is the first pack.", "  added: one\nTo make it anyway, run once with SKILL_PACK_ACCEPT="+skillPackTestChange+", and with BUILD_SKILL_PACK_ONLY=1 for the pack alone\n", "result:held ")
	if strings.Contains(events, "-accept") {
		t.Errorf("the message has the tool's own switch: %s", events)
	}
	if names := fixture.checkpoint(); !slices.Equal(names, []string{"summary.txt"}) {
		t.Fatalf("a held change left %v", names)
	}
	requireSkillPackTexts(t, fixture.onMain("skill-pack/verdicts.json"), `"name": "one"`)

	events, _ = fixture.refresh("held", "SKILL_PACK_ACCEPT=ffffffffffff")
	requireSkillPackTexts(t, events, "SKILL_PACK_ACCEPT=ffffffffffff names another change.", "run once with SKILL_PACK_ACCEPT="+skillPackTestChange+",", "result:held ")

	events, _ = fixture.refresh("held", "SKILL_PACK_ACCEPT="+skillPackTestChange)
	requireSkillPackTexts(t, events, "SKILL_PACK_ACCEPT="+skillPackTestChange+" accepted this change, which was held.", "result:made ")
	if names := fixture.checkpoint(); len(names) != 2 {
		t.Fatalf("an accepted change left %v", names)
	}

	// a change that isn't held says nothing of the switch
	events, _ = fixture.refresh("made", "SKILL_PACK_ACCEPT="+skillPackTestChange)
	if strings.Contains(events, "SKILL_PACK_ACCEPT") {
		t.Errorf("a change that wasn't held was accepted: %s", events)
	}
}

func TestSkillPackWithNothingNewMakesNone(t *testing.T) {
	fixture := newSkillPackFixture(t)
	events, _ := fixture.refresh("same")
	requireSkillPackTexts(t, events, "message:skill pack for `1.2.3-4`: The skill library is as it was: 1 skills of SkillHub ", "result:same ")
	if names := fixture.checkpoint(); !slices.Equal(names, []string{"summary.txt"}) {
		t.Fatalf("checkpoint %v", names)
	}
}

// Whatever fails, the release goes on, no pack is made, nothing is committed and
// the message says what failed.
func TestSkillPackFailureNeverStopsTheRelease(t *testing.T) {
	for _, c := range []struct {
		name   string
		result string
		spoil  func(fixture *skillPackFixture)
		why    string
	}{
		{name: "fetch", result: "made", spoil: func(fixture *skillPackFixture) { fixture.source += "-gone" }, why: "could not be fetched (errors above)"},
		{name: "build", result: "unbuilt", why: "cmd/skillpack did not build from the selected sidecar (errors above)"},
		{name: "tool", result: "failed", why: "skillpack: the synthetic table has no column license"},
		{name: "server", result: "made", spoil: func(fixture *skillPackFixture) { fixture.status = http.StatusBadGateway }, why: "could not be read (errors above)"},
		{name: "statement", result: "made", spoil: func(fixture *skillPackFixture) { fixture.files["latest.json"] = []byte(`{"statement": "other"}`) }, why: "could not be read (errors above)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fixture := newSkillPackFixture(t)
			if c.spoil != nil {
				c.spoil(fixture)
			}
			head := runGit(t, fixture.buildHome, "rev-parse", "HEAD")
			events, _ := fixture.refresh(c.result)
			requireSkillPackTexts(t, events, "message:skill pack for `1.2.3-4`: warning: not made, so the one in force stays: ", c.why, "result:failed ")
			if names := fixture.checkpoint(); !slices.Equal(names, []string{"summary.txt"}) {
				t.Fatalf("checkpoint %v", names)
			}
			if runGit(t, fixture.buildHome, "rev-parse", "HEAD") != head {
				t.Fatal("a failure was committed")
			}
		})
	}
}

// Serves a pack of the counter as the release Mac publishes it.
func (self *skillPackFixture) publish(counter int) {
	self.t.Helper()
	content := &bytes.Buffer{}
	writer := zip.NewWriter(content)
	file, err := writer.Create("catalog.json")
	if err != nil {
		self.t.Fatal(err)
	}
	if err := json.NewEncoder(file).Encode(map[string]any{"format": 1, "counter": counter, "commit": "c1", "skills": []any{
		map[string]any{"name": "one", "digest": "d1", "description": "one <&>", "files": []any{map[string]any{"path": "SKILL.md"}}},
	}}); err != nil {
		self.t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		self.t.Fatal(err)
	}
	sum := sha256.Sum256(content.Bytes())
	text := hex.EncodeToString(sum[:])
	statement, err := json.Marshal(map[string]any{"counter": counter, "files": []any{
		map[string]any{"kind": "full", "sha256": strings.Repeat("f", 64)}, map[string]any{"kind": "text", "sha256": text},
	}})
	if err != nil {
		self.t.Fatal(err)
	}
	latest, err := json.Marshal(map[string]string{"statement": "ur-skill-pack 1\n" + string(statement) + "\n", "signatures": "s"})
	if err != nil {
		self.t.Fatal(err)
	}
	self.files = map[string][]byte{"latest.json": latest, text: content.Bytes()}
}

// The build finds out by itself that a pack was published, and the next is
// compared with it. Nobody has to write that down.
func TestSkillPackTakesNoteOfThePublishedPack(t *testing.T) {
	fixture := newSkillPackFixture(t)
	fixture.publish(2)
	fixture.refresh("same")
	standing := map[string]any{}
	if err := json.Unmarshal([]byte(fixture.onMain("skill-pack/standing.json")), &standing); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(standing)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"commit":"c1","counter":2,"format":1,"skills":[{"digest":"d1","name":"one"}]}` {
		t.Fatalf("noted %s", encoded)
	}

	// it is noted once, and an older one that is served again changes nothing
	for _, counter := range []int{2, 1} {
		fixture.publish(counter)
		head := runGit(t, fixture.buildHome, "rev-parse", "HEAD")
		fixture.refresh("same")
		if runGit(t, fixture.buildHome, "rev-parse", "HEAD") != head {
			t.Fatalf("pack %d was noted over pack 2", counter)
		}
	}
	commands, err := os.ReadFile(filepath.Join(fixture.dir, "tool-commands"))
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(commands), "published -state "); count != 1 {
		t.Fatalf("noted %d times:\n%s", count, commands)
	}

	// a file that isn't the statement's
	fixture.publish(3)
	for name := range fixture.files {
		if name != "latest.json" {
			fixture.files[name] = []byte("something else")
		}
	}
	events, output := fixture.refresh("made")
	requireSkillPackTexts(t, events, "could not be read (errors above)", "result:failed ")
	requireSkillPackTexts(t, output, "serves another file")
}

// When the state can't be committed the checkout is as it was, and when it can't
// be pushed the commit waits. The pack is made all the same.
func TestSkillPackStateThatDoesNotReachMain(t *testing.T) {
	fixture := newSkillPackFixture(t)
	hook := filepath.Join(fixture.buildHome, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	head := runGit(t, fixture.buildHome, "rev-parse", "HEAD")
	events, _ := fixture.refresh("made")
	requireSkillPackTexts(t, events, "What the scan said was not pushed to main (errors above).", "result:made ")
	if runGit(t, fixture.buildHome, "rev-parse", "HEAD") != head {
		t.Fatal("a refused commit was made")
	}

	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	runGit(t, fixture.buildHome, "remote", "set-url", "origin", fixture.remote+"-gone")
	events, _ = fixture.refresh("made")
	requireSkillPackTexts(t, events, "What the scan said was not pushed to main (errors above).", "result:made ")
	if runGit(t, fixture.buildHome, "rev-parse", "HEAD^") != head {
		t.Fatal("the commit that couldn't be pushed is gone")
	}
}

// The run that only makes a pack builds from the unversioned checkouts, under a
// time that names no release, apart from the release's files. It fails where no
// pack is made of a change, and says where a made one is.
func TestSkillPackOnlyRun(t *testing.T) {
	for result, want := range map[string]bool{"made": true, "same": true, "held": false, "failed": false} {
		t.Run(result, func(t *testing.T) {
			fixture := newSkillPackFixture(t)
			events, output, err := fixture.run("skill_pack_only", result, "BUILD_OUT="+filepath.Join(fixture.dir, "synced"))
			if (err == nil) != want {
				t.Fatalf("%v\n%s\n%s", err, events, output)
			}
			requireSkillPackTexts(t, events, "go:sidecar build ")
			if _, err := os.Stat(filepath.Join(fixture.dir, "synced")); !os.IsNotExist(err) {
				t.Fatal("the run wrote into the release's folder")
			}
			made := regexp.MustCompile("no release carries this skill pack: copy `(.*)` from the build machine").FindStringSubmatch(events)
			if (made != nil) != (result == "made") {
				t.Fatalf("events %s", events)
			}
			if made == nil {
				return
			}
			if !regexp.MustCompile(`/out-skill-pack/skill-pack/release-(\d{8}T\d{6}Z)/urnetwork-skill-pack-\d{8}T\d{6}Z\.zip$`).MatchString(made[1]) {
				t.Fatalf("the pack is at %s", made[1])
			}
			if _, err := os.Stat(made[1]); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Only the newest packs stay on the build machine.
func TestSkillPackKeepsTheNewestFour(t *testing.T) {
	fixture := newSkillPackFixture(t)
	out := filepath.Join(fixture.buildHome, "out", "skill-pack")
	for _, name := range []string{"release-1", "release-2", "release-3", "release-4", "release-5"} {
		if err := os.MkdirAll(filepath.Join(out, name), 0o755); err != nil {
			t.Fatal(err)
		}
		runTouch(t, filepath.Join(out, name), "2026010"+name[len("release-"):]+"0000")
	}
	fixture.refresh("same")
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{"release-1.2.3+4", "release-3", "release-4", "release-5"}) {
		t.Fatalf("kept %v", names)
	}
}

func runTouch(t *testing.T, path string, stamp string) {
	t.Helper()
	if output, err := exec.Command("touch", "-t", stamp, path).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
}

// Where run.sh has it: the run that only makes a pack stops after the pulls and
// before a version is staged. The release's stage follows the OFAC list's and
// precedes the draft and every app, and the pack is attached before the release
// is published, ahead of the stable SDK packages, which are last.
func TestSkillPackPlaceInTheRelease(t *testing.T) {
	script := readRunScript(t)
	previous := -1
	for _, text := range []string{
		"source \"$BUILD_HOME/all/skill-pack.zsh\"\n",
		"error_trap 'pull mmm'\n",
		"if [[ \"${BUILD_SKILL_PACK_ONLY:-}\" = 1 ]]; then\n    skill_pack_only\n    error_trap 'skill-pack-only run'\n    exit 0\nfi\n",
		"warpctl stage version next release",
		"if release_build crypto-sanctions ",
		"if release_build skill-pack \"${BUILD_OUT:-$BUILD_HOME/out}/skill-pack/release-$WARP_VERSION\"; then\nrefresh_skill_pack\nerror_trap 'skill pack release update'\nrelease_transition skill-pack\nrelease_complete skill-pack \"${BUILD_OUT:-$BUILD_HOME/out}/skill-pack/release-$WARP_VERSION\"\nfi\n",
		"\ngithub_create_draft_release\n",
		"for skill_pack in \"${BUILD_OUT:-$BUILD_HOME/out}/skill-pack/release-$WARP_VERSION/\"urnetwork-skill-pack-*.zip(N); do\n    github_release_upload_staged \"${skill_pack:t}\" \"$skill_pack\" \"skill pack\"\ndone\n",
		"for sdk_stable_asset in \"${sdk_stable_uploads[@]}\"; do\n",
		"\ngithub_create_release\n",
	} {
		at := uniqueIndex(t, script, text)
		if at < previous {
			t.Fatalf("%q comes too early", text)
		}
		previous = at
	}
}
