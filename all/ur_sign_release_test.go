// SPDX-License-Identifier: MPL-2.0

// ur's release integrity (REPO-M3-01; DESIGN.md §4.10, D-REPO-12; owner decisions 821's answer 6 and
// 822): the sums run.sh makes after every artifact, the offline ceremony's ur-sign-release.zsh and
// ur-promote.zsh, round trip and refusals, with both release signatures, RSA-4096 by ssh-keygen and
// ML-DSA-87 by the sidecar repository's ur-sign. Every key here is a throwaway one, generated in a temp
// directory and gone with it: no key touches the build host's home, the repository or vault.

package allbuild

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// RSA-4096 keys take ssh-keygen tens of seconds on a loaded host, so the package makes two once, in a
// directory TestMain removes, and hands them out in turn: two calls in a row never share a key. ur-sign
// is built once beside them.
var (
	releaseKeyPoolDirectory string
	releaseKeyPoolOnce      sync.Once
	releaseKeyPoolErr       error
	releaseKeyPoolNext      atomic.Uint64
	urSignOnce              sync.Once
	urSignPath              string
	urSignErr               string
)

const releaseKeyPoolSize = 2

func TestMain(m *testing.M) {
	code := m.Run()
	if releaseKeyPoolDirectory != "" {
		os.RemoveAll(releaseKeyPoolDirectory)
	}
	os.Exit(code)
}

func releaseKeyPool(t *testing.T) string {
	t.Helper()
	releaseKeyPoolOnce.Do(func() {
		releaseKeyPoolDirectory, releaseKeyPoolErr = os.MkdirTemp("", "ur-release-keys-")
		if releaseKeyPoolErr != nil {
			return
		}
		var group sync.WaitGroup
		errs := make([]error, releaseKeyPoolSize)
		for index := range releaseKeyPoolSize {
			group.Go(func() {
				key := filepath.Join(releaseKeyPoolDirectory, "rsa-"+string(rune('0'+index)))
				if output, err := exec.Command("ssh-keygen", "-q", "-t", "rsa", "-b", "4096", "-N", "", "-C", "ur-release", "-f", key).CombinedOutput(); err != nil {
					errs[index] = errors.New(err.Error() + "\n" + string(output))
				}
			})
		}
		group.Wait()
		releaseKeyPoolErr = errors.Join(errs...)
	})
	if releaseKeyPoolErr != nil {
		t.Fatalf("ssh-keygen: %v", releaseKeyPoolErr)
	}
	return releaseKeyPoolDirectory
}

// A throwaway pair of release keys in a temp directory: the RSA-4096 private key and its published
// line, each with its ML-DSA-87 twin beside it (releaseMldsaPrivate, releaseMldsaPublic).
func throwawayReleaseKey(t *testing.T) (string, string) {
	t.Helper()
	pooled := filepath.Join(releaseKeyPool(t), "rsa-"+string(rune('0'+releaseKeyPoolNext.Add(1)%releaseKeyPoolSize)))
	key := filepath.Join(t.TempDir(), "release-key")
	for _, suffix := range []string{"", ".pub"} {
		data, err := os.ReadFile(pooled + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(key+suffix, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := exec.Command(urSignProgram(t), "keygen", releaseMldsaPrivate(key), releaseMldsaPublic(key+".pub")).CombinedOutput(); err != nil {
		t.Fatalf("ur-sign keygen: %v\n%s", err, output)
	}
	return key, key + ".pub"
}

// The ML-DSA-87 private key beside an RSA private key.
func releaseMldsaPrivate(key string) string {
	return key + ".mldsa-private"
}

// The published ML-DSA-87 key beside a published RSA key, as RELEASE-KEY.mldsa is beside RELEASE-KEY.pub.
func releaseMldsaPublic(public string) string {
	return strings.TrimSuffix(public, ".pub") + ".mldsa"
}

// The sidecar checkout beside this build checkout, or "".
func siblingSidecar(t *testing.T) string {
	t.Helper()
	root := rolloutRoot(t)
	for _, sidecar := range []string{filepath.Join(root, "..", "sidecar"), filepath.Join(root, "..", "..", "sidecar")} {
		if _, err := os.Stat(filepath.Join(sidecar, "cli", "go.mod")); err == nil {
			return sidecar
		}
	}
	return ""
}

// ur-sign, built from the sidecar checkout beside this one into the test's temp directory, or named by
// UR_SIGN. Without either the test skips: the ML-DSA-87 signature is that program's.
func urSignProgram(t *testing.T) string {
	t.Helper()
	if program := os.Getenv("UR_SIGN"); program != "" {
		return program
	}
	sidecar := siblingSidecar(t)
	if sidecar == "" {
		t.Skip("no sidecar checkout beside build to build ur-sign from, and no UR_SIGN")
	}
	urSignOnce.Do(func() {
		program := filepath.Join(releaseKeyPool(t), "ur-sign")
		build := exec.Command("go", "build", "-o", program, "./cmd/ur-sign")
		build.Dir = sidecar
		build.Env = environmentWith("GOWORK=off", "GOTOOLCHAIN=local", cloudTestGoFlags(), "CGO_ENABLED=0")
		if output, err := build.CombinedOutput(); err != nil {
			urSignErr = err.Error() + "\n" + string(output)
			return
		}
		urSignPath = program
	})
	if urSignPath == "" {
		t.Fatalf("build ur-sign: %s", urSignErr)
	}
	return urSignPath
}

// Signs path again with the ML-DSA-87 key beside key, replacing path's SHA256SUMS.mldsa.
func resignMldsa(t *testing.T, key string, path string) {
	t.Helper()
	os.Remove(path + ".mldsa")
	if output, err := exec.Command(urSignProgram(t), "sign", releaseMldsaPrivate(key), path, path+".mldsa").CombinedOutput(); err != nil {
		t.Fatalf("ur-sign sign: %v\n%s", err, output)
	}
}

var browserTestFiles = []string{"index.html", "loader.js", "worker.js", "sidecar.wasm"}

// A release as run.sh leaves it, with all four browser assets beside the native files.
func writeSignTestRelease(t *testing.T, version string) string {
	t.Helper()
	browser := t.TempDir()
	for _, name := range browserTestFiles {
		copyTestContent(t, filepath.Join(browser, name), "browser fixture: "+name)
	}
	return writeSignTestSums(t, version, browser)
}

// Include exactly the browser files supplied by a candidate. An empty directory name
// models a native-only release that cannot be promoted to the key origin.
func writeSignTestSums(t *testing.T, version string, browser string) string {
	t.Helper()
	artifacts := t.TempDir()
	for _, name := range urTableNames(t, version) {
		copyTestContent(t, filepath.Join(artifacts, name), "bytes of "+name+"\n")
	}
	ursums := filepath.Join(t.TempDir(), "ursums")
	build := exec.Command("go", "build", "-o", ursums, "./ursums")
	build.Dir = rolloutRoot(t)
	build.Env = environmentWith("GOWORK=off", "GOTOOLCHAIN=local", cloudTestGoFlags(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build ursums: %v\n%s", err, output)
	}
	release := t.TempDir()
	args := []string{"-dir", artifacts, "-version", version, "-commit", urTestCommit, "-table", filepath.Join(rolloutRoot(t), "ur", "artifacts.txt"), "-o", release}
	args = append(args, writeRemovalFixtures(t, release)...)
	if browser != "" {
		for _, name := range browserTestFiles {
			args = append(args, "-also", name+"="+filepath.Join(browser, name))
		}
	}
	if output, err := exec.Command(ursums, args...).CombinedOutput(); err != nil {
		t.Fatalf("ursums: %v\n%s", err, output)
	}
	return release
}

func TestPromotionRefusesSignedReleaseWithoutBrowserFiles(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	release := writeSignTestSums(t, urTestVersion, "")
	if result := runSign(t, urTestVersion, "sign", urTestVersion, key, release); result.exitCode != 0 {
		t.Fatal(result)
	}
	mmm := newPromoteMmm(t)
	before := mmmState(t, mmm)
	result := runPromote(t, public, mmm, urTestVersion, filepath.Join(release, "SHA256SUMS.sig"))
	if result.exitCode == 0 || !strings.Contains(result.output, "complete signed ur browser bundle") || mmmState(t, mmm) != before {
		t.Fatalf("native-only promotion: %+v", result)
	}
}

// ur-sign-release.zsh; "sign <version> <key> <directory>" passes the ML-DSA-87 key beside <key> too.
func runSign(t *testing.T, typed string, arguments ...string) componentResult {
	t.Helper()
	if len(arguments) == 4 && arguments[0] == "sign" {
		arguments = []string{"sign", arguments[1], arguments[2], releaseMldsaPrivate(arguments[2]), arguments[3]}
	}
	return runSignExactly(t, typed, arguments...)
}

func runSignExactly(t *testing.T, typed string, arguments ...string) componentResult {
	t.Helper()
	command := exec.Command("zsh", append([]string{filepath.Join(rolloutRoot(t), "ur-sign-release.zsh")}, arguments...)...)
	command.Stdin = strings.NewReader(typed + "\n")
	command.Env = environmentWith("UR_RELEASE_KEY=", "UR_RELEASE_KEY_MLDSA=", "UR_SIGN="+urSignProgram(t))
	output, err := command.CombinedOutput()
	result := componentResult{output: string(output)}
	if exitError, ok := err.(*exec.ExitError); ok {
		result.exitCode = exitError.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result
}

// A clean mmm checkout to promote into.
func newPromoteMmm(t *testing.T) string {
	t.Helper()
	mmm := t.TempDir()
	writeRemovalFixtures(t, filepath.Join(mmm, "ur.io", "astro", "public", "app"))
	copyTestContent(t, filepath.Join(mmm, "ur.io", "astro", "public", "index.md"), "ur.io\n")
	for _, arguments := range [][]string{{"init", "-q", "-b", "sidecar"}, {"add", "-A"}, {"commit", "-q", "-m", "Start the site"}} {
		command := exec.Command("git", append([]string{"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, arguments...)...)
		command.Dir = mmm
		command.Env = branchesGitEnvironment()
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", arguments, err, output)
		}
	}
	return mmm
}

func runPromote(t *testing.T, releaseKey string, mmm string, arguments ...string) componentResult {
	t.Helper()
	command := exec.Command("zsh", append([]string{filepath.Join(rolloutRoot(t), "ur-promote.zsh")}, arguments...)...)
	command.Env = branchesGitEnvironment("UR_RELEASE_KEY="+releaseKey, "UR_RELEASE_KEY_MLDSA="+releaseMldsaPublic(releaseKey), "UR_SIGN="+urSignProgram(t), "UR_PROMOTE_MMM="+mmm)
	output, err := command.CombinedOutput()
	result := componentResult{output: string(output)}
	if exitError, ok := err.(*exec.ExitError); ok {
		result.exitCode = exitError.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result
}

// mmm's HEAD and status, which a refusal leaves as they were.
func mmmState(t *testing.T, mmm string) string {
	t.Helper()
	state := ""
	for _, arguments := range [][]string{{"rev-parse", "HEAD"}, {"status", "--porcelain", "--untracked-files=all"}} {
		output, err := exec.Command("git", append([]string{"-C", mmm}, arguments...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", arguments, err, output)
		}
		state += string(output)
	}
	return state
}

func signAndPromote(t *testing.T, key string, releaseKey string, mmm string, version string) componentResult {
	t.Helper()
	release := writeSignTestRelease(t, version)
	if result := runSign(t, version, "sign", version, key, release); result.exitCode != 0 {
		t.Fatalf("signing %s failed: %+v", version, result)
	}
	return runPromote(t, releaseKey, mmm, version, filepath.Join(release, "SHA256SUMS.sig"))
}

func TestSignThenVerifyRoundTrip(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	release := writeSignTestRelease(t, urTestVersion)
	signed := runSign(t, urTestVersion, "sign", urTestVersion, key, release)
	if signed.exitCode != 0 || !strings.Contains(signed.output, "Both holders compare these sums") {
		t.Fatalf("signing failed: %+v", signed)
	}
	verify := exec.Command("ssh-keygen", "-Y", "check-novalidate", "-n", "ur-release", "-s", filepath.Join(release, "SHA256SUMS.sig"))
	sums, err := os.Open(filepath.Join(release, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	defer sums.Close()
	verify.Stdin = sums
	if output, err := verify.CombinedOutput(); err != nil {
		t.Fatalf("the signature is not ur-release's: %v\n%s", err, output)
	}
	if output, err := exec.Command(urSignProgram(t), "verify", releaseMldsaPublic(public), filepath.Join(release, "SHA256SUMS"), filepath.Join(release, "SHA256SUMS.mldsa")).CombinedOutput(); err != nil {
		t.Fatalf("the ML-DSA-87 signature does not verify: %v\n%s", err, output)
	}

	mmm := newPromoteMmm(t)
	promoted := runPromote(t, public, mmm, urTestVersion, filepath.Join(release, "SHA256SUMS.sig"))
	if promoted.exitCode != 0 {
		t.Fatalf("promotion failed: %+v", promoted)
	}
	base := filepath.Join(mmm, "ur.io", "astro", "public", "app", "ur")
	for _, pair := range [][2]string{
		{filepath.Join(base, urTestVersion, "SHA256SUMS"), filepath.Join(release, "SHA256SUMS")},
		{filepath.Join(base, urTestVersion, "SHA256SUMS.sig"), filepath.Join(release, "SHA256SUMS.sig")},
		{filepath.Join(base, urTestVersion, "SHA256SUMS.mldsa"), filepath.Join(release, "SHA256SUMS.mldsa")},
		{filepath.Join(base, "latest.json"), filepath.Join(release, "ur-release.json")},
	} {
		staged, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		original, err := os.ReadFile(pair[1])
		if err != nil {
			t.Fatal(err)
		}
		if string(staged) != string(original) {
			t.Errorf("%s is not %s", pair[0], pair[1])
		}
	}
	if status := mmmState(t, mmm); !strings.HasSuffix(status, "\n") || strings.Count(status, "\n") != 1 {
		t.Errorf("the promotion left mmm uncommitted: %q", status)
	}
	if !strings.Contains(promoted.output, "owner: git -C "+mmm+" push origin sidecar") {
		t.Errorf("the promotion printed no push for the owner:\n%s", promoted.output)
	}
}

func TestSignRefusesAVersionTheHoldersDidNotType(t *testing.T) {
	key, _ := throwawayReleaseKey(t)
	release := writeSignTestRelease(t, urTestVersion)
	result := runSign(t, "2026.11.6-7654321", "sign", urTestVersion, key, release)
	if result.exitCode == 0 {
		t.Fatalf("a version nobody typed was signed: %+v", result)
	}
	for _, name := range []string{"SHA256SUMS.sig", "SHA256SUMS.mldsa"} {
		if _, err := os.Stat(filepath.Join(release, name)); !os.IsNotExist(err) {
			t.Errorf("a refused ceremony wrote %s", name)
		}
	}
}

func TestPromoteRefusesAWrongKey(t *testing.T) {
	key, _ := throwawayReleaseKey(t)
	_, otherPublic := throwawayReleaseKey(t)
	mmm := newPromoteMmm(t)
	before := mmmState(t, mmm)
	result := signAndPromote(t, key, otherPublic, mmm, urTestVersion)
	if result.exitCode == 0 || !strings.Contains(result.output, "does not verify") {
		t.Fatalf("a signature by another key was promoted: %+v", result)
	}
	if mmmState(t, mmm) != before {
		t.Errorf("a refused promotion changed mmm")
	}
}

func TestPromoteRefusesATamperedSums(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	release := writeSignTestRelease(t, urTestVersion)
	if result := runSign(t, urTestVersion, "sign", urTestVersion, key, release); result.exitCode != 0 {
		t.Fatalf("signing failed: %+v", result)
	}
	sums, err := os.ReadFile(filepath.Join(release, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	tampered := regexp.MustCompile(`(?m)^[0-9a-f]{64}(  ur-2026\.11\.6-1234567-linux-amd64\.tar\.gz)$`).ReplaceAll(sums, []byte(strings.Repeat("0", 64)+"$1"))
	if string(tampered) == string(sums) {
		t.Fatal("nothing was tampered")
	}
	if err := os.WriteFile(filepath.Join(release, "SHA256SUMS"), tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	mmm := newPromoteMmm(t)
	before := mmmState(t, mmm)
	result := runPromote(t, public, mmm, urTestVersion, filepath.Join(release, "SHA256SUMS.sig"))
	if result.exitCode == 0 {
		t.Fatalf("tampered sums were promoted: %+v", result)
	}
	if mmmState(t, mmm) != before {
		t.Errorf("a refused promotion changed mmm")
	}
}

func TestPromoteRefusesAnOlderVersion(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	mmm := newPromoteMmm(t)
	if result := signAndPromote(t, key, public, mmm, "2026.11.6-1234567"); result.exitCode != 0 {
		t.Fatalf("the first promotion failed: %+v", result)
	}
	before := mmmState(t, mmm)
	for _, older := range []string{"2026.11.5-9999999", "2026.11.6-1234566", "2025.12.31-1"} {
		result := signAndPromote(t, key, public, mmm, older)
		if result.exitCode == 0 || !strings.Contains(result.output, "would move it backward") {
			t.Fatalf("latest.json moved back to %s: %+v", older, result)
		}
	}
	if mmmState(t, mmm) != before {
		t.Errorf("a refused promotion changed mmm")
	}
	if result := signAndPromote(t, key, public, mmm, "2026.11.10-1"); result.exitCode != 0 {
		t.Fatalf("a newer release was refused: %+v", result)
	}
}

// Every refusal leaves mmm as it was: a missing key, a dirty checkout, another version's json.
func TestPromoteTouchesNothingOnRefusal(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	release := writeSignTestRelease(t, urTestVersion)
	if result := runSign(t, urTestVersion, "sign", urTestVersion, key, release); result.exitCode != 0 {
		t.Fatalf("signing failed: %+v", result)
	}
	signature := filepath.Join(release, "SHA256SUMS.sig")
	mmm := newPromoteMmm(t)
	before := mmmState(t, mmm)

	if result := runPromote(t, filepath.Join(t.TempDir(), "RELEASE-KEY.pub"), mmm, urTestVersion, signature); result.exitCode == 0 || !strings.Contains(result.output, "ceremony") {
		t.Errorf("a promotion with no release key went on: %+v", result)
	}
	if result := runPromote(t, public, mmm, "2026.11.7-1234567", signature); result.exitCode == 0 {
		t.Errorf("another version's release was promoted: %+v", result)
	}
	placeholder := filepath.Join(t.TempDir(), "RELEASE-KEY.pub")
	copyTestContent(t, placeholder, "# the key goes here after the ceremony\n")
	if result := runPromote(t, placeholder, mmm, urTestVersion, signature); result.exitCode == 0 {
		t.Errorf("a placeholder key was taken: %+v", result)
	}
	if mmmState(t, mmm) != before {
		t.Fatalf("a refused promotion changed mmm")
	}
	copyTestContent(t, filepath.Join(mmm, "stray.txt"), "stray\n")
	if result := runPromote(t, public, mmm, urTestVersion, signature); result.exitCode == 0 || !strings.Contains(result.output, "changes outside a commit") {
		t.Errorf("a dirty mmm was promoted into: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(mmm, "ur.io", "astro", "public", "app", "ur")); !os.IsNotExist(err) {
		t.Errorf("a refused promotion wrote into mmm")
	}
}

// RELEASE-KEY.pub and RELEASE-KEY.mldsa do not exist until the ceremony, and their absence is the check
// that fails closed, so no placeholder stands in their place; once they exist, each is one key in its
// current form, RSA-4096 and ML-DSA-87 (owner decision 822).
func TestNoPlaceholderReleaseKey(t *testing.T) {
	sidecar := siblingSidecar(t)
	if sidecar == "" {
		t.Skip("no sidecar checkout beside build")
	}
	path := filepath.Join(sidecar, "RELEASE-KEY.pub")
	if data, err := os.ReadFile(path); err == nil {
		fields := strings.Fields(string(data))
		if strings.Count(strings.TrimSpace(string(data)), "\n") != 0 || len(fields) < 2 || fields[0] != "ssh-rsa" {
			t.Errorf("%s is not one ssh-rsa key: a placeholder must not stand in for the ceremony's key", path)
		} else if output, err := exec.Command("ssh-keygen", "-l", "-f", path).CombinedOutput(); err != nil || !strings.HasPrefix(string(output), "4096 ") {
			t.Errorf("%s does not parse as a 4096-bit key: %v\n%s", path, err, output)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	path = filepath.Join(sidecar, "RELEASE-KEY.mldsa")
	if _, err := os.Stat(path); err == nil {
		if output, err := exec.Command(urSignProgram(t), "fingerprint", path).CombinedOutput(); err != nil {
			t.Errorf("%s is not one ML-DSA-87 key: %v\n%s", path, err, output)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// No private key, and no public key standing in for the release key, is in the scripts.
func TestScriptsHoldNoKeyMaterial(t *testing.T) {
	material := regexp.MustCompile(`PRIVATE KEY|BEGIN OPENSSH|ssh-ed25519 AAAA|ssh-rsa AAAA|ecdsa-sha2-nistp[0-9]+ AAAA|ml-dsa-[0-9]+(-private)? [A-Za-z0-9+/]{40}`)
	for _, name := range []string{"ur-sign-release.zsh", "ur-promote.zsh", "ur-channels.zsh", "build-ur.sh", "build-ur-macos.sh", "build-ur-linux.sh", "build-ur-windows.sh", "run.sh"} {
		data, err := os.ReadFile(filepath.Join(rolloutRoot(t), name))
		if err != nil {
			t.Fatal(err)
		}
		if location := material.FindIndex(data); location != nil {
			t.Errorf("%s holds key material at byte %d", name, location[0])
		}
	}
}

// The sums come last in run.sh: after build-ur.sh, which signs every artifact, and after every
// artifact's upload, which runs VirusTotal.
func TestSumsRunAfterSigning(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	order := []string{
		`"$BUILD_HOME/all/build-ur.sh"`,
		`github_release_upload "$ur_artifact" "$UR_OUT/$ur_artifact"`,
		`go run ./ursums -dir "$UR_OUT"`,
		`github_release_upload "ur-release.json" "$UR_SUMS_OUT/ur-release.json"`,
		`github_release_upload "SHA256SUMS" "$UR_SUMS_OUT/SHA256SUMS"`,
		"\ngithub_create_release\n",
	}
	previous := -1
	for _, step := range order {
		index := strings.Index(source, step)
		if index < 0 || strings.Count(source, step) != 1 {
			t.Fatalf("run.sh holds %q %d times", step, strings.Count(source, step))
		}
		if index < previous {
			t.Errorf("%q comes before the step it must follow", step)
		}
		previous = index
	}
}

// The ML-DSA-87 signature is required beside the RSA one: a release with a bad one, or none, is never
// promoted, and nothing changes in mmm.
func TestPromoteRefusesABadMldsaSignature(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	otherKey, _ := throwawayReleaseKey(t)
	for _, spoil := range []struct {
		label  string
		apply  func(release string)
		reason string
	}{
		{"another key's ML-DSA-87 signature", func(release string) {
			resignMldsa(t, otherKey, filepath.Join(release, "SHA256SUMS"))
		}, "SHA256SUMS.mldsa does not verify"},
		{"a flipped ML-DSA-87 signature", func(release string) {
			path := filepath.Join(release, "SHA256SUMS.mldsa")
			fields := strings.Fields(readTestFile(t, path))
			raw, err := base64.StdEncoding.DecodeString(fields[2])
			if err != nil {
				t.Fatal(err)
			}
			raw[200] ^= 1
			copyTestContent(t, path, fields[0]+" "+fields[1]+" "+base64.StdEncoding.EncodeToString(raw)+"\n")
		}, "SHA256SUMS.mldsa does not verify"},
		{"no ML-DSA-87 signature", func(release string) {
			if err := os.Remove(filepath.Join(release, "SHA256SUMS.mldsa")); err != nil {
				t.Fatal(err)
			}
		}, "both its signatures"},
		{"no RSA signature beside a good ML-DSA-87 one", func(release string) {
			if err := os.Remove(filepath.Join(release, "SHA256SUMS.sig")); err != nil {
				t.Fatal(err)
			}
		}, "both its signatures"},
	} {
		release := writeSignTestRelease(t, urTestVersion)
		if result := runSign(t, urTestVersion, "sign", urTestVersion, key, release); result.exitCode != 0 {
			t.Fatalf("signing failed: %+v", result)
		}
		spoil.apply(release)
		mmm := newPromoteMmm(t)
		before := mmmState(t, mmm)
		result := runPromote(t, public, mmm, urTestVersion, filepath.Join(release, "SHA256SUMS.sig"))
		if result.exitCode == 0 || !strings.Contains(result.output, spoil.reason) {
			t.Errorf("%s: %+v", spoil.label, result)
		}
		if mmmState(t, mmm) != before {
			t.Errorf("%s: a refused promotion changed mmm", spoil.label)
		}
	}
}

// The old and replaced key forms are refused, by the ceremony and by promotion: an Ed25519 key (owner
// decision 77's), an RSA key under 4096 bits, an ML-DSA-65 key (821's, replaced by 822's ML-DSA-87),
// and a published file of two keys.
func TestOldReleaseKeyFormsAreRefused(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	release := writeSignTestRelease(t, urTestVersion)
	if result := runSign(t, urTestVersion, "sign", urTestVersion, key, release); result.exitCode != 0 {
		t.Fatalf("signing failed: %+v", result)
	}
	signature := filepath.Join(release, "SHA256SUMS.sig")
	mmm := newPromoteMmm(t)
	before := mmmState(t, mmm)

	oldKeys := t.TempDir()
	for _, form := range [][]string{{"ed25519", "-t", "ed25519"}, {"rsa-2048", "-t", "rsa", "-b", "2048"}} {
		path := filepath.Join(oldKeys, form[0])
		if output, err := exec.Command("ssh-keygen", append([]string{"-q", "-N", "", "-C", "ur-release", "-f", path}, form[1:]...)...).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v\n%s", err, output)
		}
		copyTestContent(t, releaseMldsaPrivate(path), readTestFile(t, releaseMldsaPrivate(key)))
		copyTestContent(t, releaseMldsaPublic(path+".pub"), readTestFile(t, releaseMldsaPublic(public)))
		other := writeSignTestRelease(t, urTestVersion)
		if result := runSign(t, urTestVersion, "sign", urTestVersion, path, other); result.exitCode == 0 || !strings.Contains(result.output, "owner decision 822") {
			t.Errorf("the ceremony signed with an %s key: %+v", form[0], result)
		}
		if result := runPromote(t, path+".pub", mmm, urTestVersion, signature); result.exitCode == 0 {
			t.Errorf("a published %s key was taken: %+v", form[0], result)
		}
	}

	// an ML-DSA-65 key, in its own form and dressed as ML-DSA-87: 1952 bytes, not 2592
	mldsa65 := base64.StdEncoding.EncodeToString(make([]byte, 1952))
	for label, line := range map[string]string{
		"ml-dsa-65":           "ml-dsa-65 " + mldsa65 + " ur-release\n",
		"ml-dsa-65 as 87":     "ml-dsa-87 " + mldsa65 + " ur-release\n",
		"two ml-dsa-87 lines": readTestFile(t, releaseMldsaPublic(public)) + readTestFile(t, releaseMldsaPublic(public)),
	} {
		directory := t.TempDir()
		published := filepath.Join(directory, "RELEASE-KEY.pub")
		copyTestContent(t, published, readTestFile(t, public))
		copyTestContent(t, releaseMldsaPublic(published), line)
		if result := runPromote(t, published, mmm, urTestVersion, signature); result.exitCode == 0 || !strings.Contains(result.output, "is not one ML-DSA-87 key") {
			t.Errorf("a published %s key was taken: %+v", label, result)
		}
	}

	// an RSA file of two keys
	directory := t.TempDir()
	published := filepath.Join(directory, "RELEASE-KEY.pub")
	copyTestContent(t, published, readTestFile(t, public)+readTestFile(t, public))
	copyTestContent(t, releaseMldsaPublic(published), readTestFile(t, releaseMldsaPublic(public)))
	if result := runPromote(t, published, mmm, urTestVersion, signature); result.exitCode == 0 || !strings.Contains(result.output, "is not one ssh-rsa key") {
		t.Errorf("a published file of two RSA keys was taken: %+v", result)
	}
	if mmmState(t, mmm) != before {
		t.Errorf("a refused promotion changed mmm")
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The release's time belongs to the offline ceremony. The artifact sizes must be covered by both signatures.
func TestPromotionDatesSizesAndKeyRotation(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	mmm := newPromoteMmm(t)
	if result := signAndPromote(t, key, public, mmm, urTestVersion); result.exitCode != 0 {
		t.Fatal(result)
	}
	root := filepath.Join(mmm, "ur.io", "astro", "public", "app", "ur")
	var metadata struct {
		Signed  time.Time        `json:"signed"`
		Expires time.Time        `json:"expires"`
		Sizes   map[string]int64 `json:"sizes"`
	}
	if err := json.Unmarshal([]byte(readTestFile(t, filepath.Join(root, "latest.json"))), &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Signed.IsZero() || metadata.Expires.Sub(metadata.Signed) != 60*24*time.Hour {
		t.Fatalf("unexpected signing window %+v", metadata)
	}
	for _, name := range urTableNames(t, urTestVersion) {
		if metadata.Sizes[name] != int64(len("bytes of "+name+"\n")) {
			t.Fatalf("wrong size for %s", name)
		}
	}
	if result := runPromote(t, public, mmm, "--refresh", filepath.Join(t.TempDir(), "early")); result.exitCode == 0 || !strings.Contains(result.output, "not due") {
		t.Fatalf("early refresh: %+v", result)
	}
	version := "2026.11.11-2"
	newKey, newPublic := throwawayReleaseKey(t)
	directory := writeSignTestRelease(t, version)
	if result := runSign(t, version, "sign", version, newKey, directory); result.exitCode != 0 {
		t.Fatal(result)
	}
	before := mmmState(t, mmm)
	promote := func() componentResult {
		return runPromote(t, newPublic, mmm, version, filepath.Join(directory, "SHA256SUMS.sig"))
	}
	if result := promote(); result.exitCode == 0 || mmmState(t, mmm) != before {
		t.Fatalf("missing key statement: %+v", result)
	}
	if result := runSignExactly(t, "", "rotate", "2", key, releaseMldsaPrivate(key), newKey, releaseMldsaPrivate(newKey), directory); result.exitCode != 0 {
		t.Fatalf("signing rotation: %+v", result)
	}
	name := "release-keys-2.json"
	path := filepath.Join(directory, name)
	good := readTestFile(t, path)
	for _, field := range []string{"previous_rsa", "rsa", "mldsa", "previous_mldsa"} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(good), &body); err != nil {
			t.Fatal(err)
		}
		var signatures map[string]string
		if err := json.Unmarshal(body["signatures"], &signatures); err != nil {
			t.Fatal(err)
		}
		signatures[field] = ""
		body["signatures"], _ = json.Marshal(signatures)
		invalid, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		copyTestContent(t, path, string(invalid))
		if result := promote(); result.exitCode == 0 || mmmState(t, mmm) != before {
			t.Fatalf("rotation without %s: %+v", field, result)
		}
	}
	copyTestContent(t, path, good)
	if result := promote(); result.exitCode != 0 || readTestFile(t, filepath.Join(root, "keys", name)) != good {
		t.Fatalf("rotation: %+v", result)
	}
}

// An already promoted release can be signed again after a month without rebuilding any artifact.
func TestPromotionRefreshAfterThirtyDays(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	mmm := newPromoteMmm(t)
	if result := signAndPromote(t, key, public, mmm, urTestVersion); result.exitCode != 0 {
		t.Fatal(result)
	}
	root := filepath.Join(mmm, "ur.io", "astro", "public", "app", "ur")
	latest := filepath.Join(root, "latest.json")
	sums := filepath.Join(root, urTestVersion, "SHA256SUMS")
	initial := readTestFile(t, latest)
	// Recreate an old, signed publication without a production clock override.
	dates := regexp.MustCompile(`"(signed|expires)": "[^"]+"`)
	dated := dates.ReplaceAllStringFunc(initial, func(line string) string {
		if strings.Contains(line, "signed") {
			return `"signed": "2001-01-01T00:00:00Z"`
		}
		return `"expires": "2001-03-02T00:00:00Z"`
	})
	copyTestContent(t, latest, dated)
	digest := func(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }
	copyTestContent(t, sums, strings.Replace(readTestFile(t, sums), digest(initial), digest(dated), 1))
	directory := filepath.Join(t.TempDir(), "refresh")
	if result := runPromote(t, public, mmm, "--refresh", directory); result.exitCode == 0 {
		t.Fatalf("staged a refresh without its signatures: %+v", result)
	}
	if err := os.Remove(sums + ".sig"); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-Y", "sign", "-n", "ur-release", "-f", key, sums).CombinedOutput(); err != nil {
		t.Fatalf("sign: %v %s", err, out)
	}
	resignMldsa(t, key, sums)
	commit := exec.Command("git", "-c", "commit.gpgsign=false", "-c", "core.hooksPath="+os.DevNull, "commit", "-a", "-m", "Old release")
	commit.Dir = mmm
	commit.Env = branchesGitEnvironment()
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v %s", err, out)
	}
	if result := runPromote(t, public, mmm, "--refresh", directory); result.exitCode != 0 {
		t.Fatal(result)
	}
	old := readTestFile(t, sums)
	if result := runSign(t, urTestVersion, "sign", urTestVersion, key, directory); result.exitCode != 0 {
		t.Fatal(result)
	}
	if result := runPromote(t, public, mmm, urTestVersion, filepath.Join(directory, "SHA256SUMS.sig")); result.exitCode != 0 {
		t.Fatal(result)
	}
	next := readTestFile(t, latest)
	want := strings.Replace(old, digest(dated), digest(next), 1)
	if next == dated || readTestFile(t, sums) != want {
		t.Fatal("refresh did not change just the release statement")
	}
}

// Each copy, on the holders' machine and on the public site, must match the same signed sums.
func writeRemovalFixtures(t *testing.T, directory string) []string {
	t.Helper()
	args := []string{}
	for _, name := range []string{"uninstall.sh", "uninstall.ps1"} {
		path := filepath.Join(directory, name)
		copyTestContent(t, path, "script fixture "+name+"\n")
		args = append(args, "-also", name+"="+path)
	}
	return args
}

// A replaced script blocks both the holders and promotion, before either changes any release state.
func TestPromotionChecksUninstallScripts(t *testing.T) {
	key, public := throwawayReleaseKey(t)
	release := writeSignTestRelease(t, urTestVersion)
	copyTestContent(t, filepath.Join(release, "uninstall.sh"), "other script")
	if result := runSign(t, urTestVersion, "sign", urTestVersion, key, release); result.exitCode == 0 || !strings.Contains(result.output, "uninstall.sh") {
		t.Fatalf("sign with changed shell script: %+v", result)
	}
	writeRemovalFixtures(t, release)
	if result := runSign(t, urTestVersion, "sign", urTestVersion, key, release); result.exitCode != 0 {
		t.Fatal(result)
	}
	mmm := newPromoteMmm(t)
	copyTestContent(t, filepath.Join(mmm, "ur.io", "astro", "public", "app", "uninstall.ps1"), "changed")
	before := mmmState(t, mmm)
	if result := runPromote(t, public, mmm, urTestVersion, filepath.Join(release, "SHA256SUMS.sig")); result.exitCode == 0 || !strings.Contains(result.output, "uninstall.ps1") {
		t.Fatalf("promote with changed PowerShell script: %+v", result)
	}
	if mmmState(t, mmm) != before {
		t.Fatal("promotion modified mmm on refusal")
	}
}
