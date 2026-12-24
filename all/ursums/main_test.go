// SPDX-License-Identifier: MPL-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	testVersion = "2026.11.6-1234567"
	testCommit  = "0123456789abcdef0123456789abcdef01234567"
)

// A table of three names, as all/ur/artifacts.txt is written, and the artifacts it names.
func writeTestRelease(t *testing.T) (string, string) {
	t.Helper()
	directory := t.TempDir()
	table := filepath.Join(directory, "artifacts.txt")
	if err := os.WriteFile(table, []byte("# a table\nur-{version}-linux-arm64.tar.gz\nur_{version}_amd64.deb\nur-{version}-darwin-arm64.pkg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	artifacts := filepath.Join(directory, "artifacts")
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ur-" + testVersion + "-linux-arm64.tar.gz", "ur_" + testVersion + "_amd64.deb", "ur-" + testVersion + "-darwin-arm64.pkg"} {
		if err := os.WriteFile(filepath.Join(artifacts, name), []byte("bytes of "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return table, artifacts
}

func TestSumsAreSortedAndComplete(t *testing.T) {
	table, artifacts := writeTestRelease(t)
	output := t.TempDir()
	if err := run([]string{"-dir", artifacts, "-version", testVersion, "-commit", testCommit, "-table", table, "-o", output}); err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(output, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n") {
		sum, name, found := strings.Cut(line, "  ")
		if !found || len(sum) != 64 {
			t.Fatalf("%q is not a shasum -a 256 line", line)
		}
		data, err := os.ReadFile(filepath.Join(artifacts, name))
		if name == "ur-release.json" {
			data, err = os.ReadFile(filepath.Join(output, name))
		}
		if err != nil {
			t.Fatal(err)
		}
		if want := sha256.Sum256(data); hex.EncodeToString(want[:]) != sum {
			t.Errorf("%s's sum is %s", name, sum)
		}
		names = append(names, name)
	}
	want := []string{"ur-" + testVersion + "-darwin-arm64.pkg", "ur-" + testVersion + "-linux-arm64.tar.gz", "ur-release.json", "ur_" + testVersion + "_amd64.deb"}
	if !slices.Equal(names, want) {
		t.Errorf("SHA256SUMS lists %v, want %v, sorted", names, want)
	}
	var release urRelease
	data, err := os.ReadFile(filepath.Join(output, "ur-release.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &release); err != nil {
		t.Fatal(err)
	}
	if release.Version != testVersion || release.Commit != testCommit || len(release.Artifacts) != 3 || !slices.IsSorted(release.Artifacts) {
		t.Errorf("ur-release.json is %+v", release)
	}
	for _, name := range release.Artifacts {
		info, err := os.Stat(filepath.Join(artifacts, name))
		if err != nil || release.Sizes[name] != info.Size() {
			t.Fatalf("wrong size for %s (%d, %v)", name, release.Sizes[name], err)
		}
	}
	// shasum itself checks the file, where this host has it
	if shasum, err := exec.LookPath("shasum"); err == nil {
		check := exec.Command(shasum, "-a", "256", "-c", filepath.Join(output, "SHA256SUMS"))
		check.Dir = artifacts
		if err := os.WriteFile(filepath.Join(artifacts, "ur-release.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if combined, err := check.CombinedOutput(); err != nil {
			t.Errorf("shasum -c refused the sums: %v\n%s", err, combined)
		}
	}
}

func TestSumsRefuseAMissingArtifact(t *testing.T) {
	table, artifacts := writeTestRelease(t)
	if err := os.Remove(filepath.Join(artifacts, "ur_"+testVersion+"_amd64.deb")); err != nil {
		t.Fatal(err)
	}
	output := t.TempDir()
	err := run([]string{"-dir", artifacts, "-version", testVersion, "-commit", testCommit, "-table", table, "-o", output})
	if err == nil || !strings.Contains(err.Error(), "ur_"+testVersion+"_amd64.deb") {
		t.Fatalf("a missing artifact was summed: %v", err)
	}
	if entries, _ := os.ReadDir(output); len(entries) != 0 {
		t.Errorf("a refused run wrote %d files", len(entries))
	}
}

func TestSumsRefuseAnEmptyArtifact(t *testing.T) {
	table, artifacts := writeTestRelease(t)
	if err := os.WriteFile(filepath.Join(artifacts, "ur-"+testVersion+"-darwin-arm64.pkg"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-dir", artifacts, "-version", testVersion, "-commit", testCommit, "-table", table, "-o", t.TempDir()}); err == nil {
		t.Fatal("an empty artifact was summed")
	}
}

// From M4 the loader and sidecar.wasm join the same sums (reading 15).
func TestSumsTakeAFileBesideTheTable(t *testing.T) {
	table, artifacts := writeTestRelease(t)
	wasm := filepath.Join(t.TempDir(), "sidecar.wasm")
	if err := os.WriteFile(wasm, []byte("wasm\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := t.TempDir()
	if err := run([]string{"-dir", artifacts, "-version", testVersion, "-commit", testCommit, "-table", table, "-o", output, "-also", "sidecar.wasm=" + wasm}); err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(output, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sums), "  sidecar.wasm\n") {
		t.Errorf("the sums lack sidecar.wasm:\n%s", sums)
	}
	if err := run([]string{"-dir", artifacts, "-version", testVersion, "-commit", testCommit, "-table", table, "-o", output, "-also", "../escape=" + wasm}); err == nil {
		t.Errorf("a name outside the directory was summed")
	}
}

func TestSumsRefuseAVersionOfAnotherShape(t *testing.T) {
	table, artifacts := writeTestRelease(t)
	for _, version := range []string{"", "2026.11.6", "2026.11.6+1234567", "v2026.11.6-1"} {
		if err := run([]string{"-dir", artifacts, "-version", version, "-table", table, "-o", t.TempDir()}); err == nil {
			t.Errorf("version %q was taken", version)
		}
	}
}

// A literal table row can repeat the name of a row using the version placeholder.
func TestSumsRefuseADuplicateExpandedTableArtifact(t *testing.T) {
	table, artifacts := writeTestRelease(t)
	data, err := os.ReadFile(table)
	if err != nil {
		t.Fatal(err)
	}
	repeated := "ur-" + testVersion + "-linux-arm64.tar.gz"
	if err := os.WriteFile(table, append(data, []byte(repeated+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}

	output := t.TempDir()
	outputNames := []string{"ur-release.json", "SHA256SUMS"}
	for _, name := range outputNames {
		if err := os.WriteFile(filepath.Join(output, name), []byte("prior "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	err = run([]string{"-dir", artifacts, "-version", testVersion, "-commit", testCommit, "-table", table, "-o", output})
	if err == nil || !strings.Contains(err.Error(), repeated+" is named twice") {
		t.Fatalf("repeated expanded artifact yielded %v", err)
	}
	for _, name := range outputNames {
		data, err := os.ReadFile(filepath.Join(output, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "prior "+name+"\n" {
			t.Errorf("the refused release changed %s", name)
		}
	}
}

// A generated output's name is reserved in both input forms. Refusal preserves the previous metadata.
func TestSumsRefuseGeneratedOutputAsArtifact(t *testing.T) {
	cases := []struct {
		name      string
		fromTable bool
	}{
		{name: "ur-release.json", fromTable: true},
		{name: "ur-release.json", fromTable: false},
		{name: "SHA256SUMS", fromTable: true},
		{name: "SHA256SUMS", fromTable: false},
	}
	for _, test := range cases {
		table, artifacts := writeTestRelease(t)
		input := filepath.Join(artifacts, test.name)
		if err := os.WriteFile(input, []byte("synthetic artifact\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		output := t.TempDir()
		outputNames := []string{"ur-release.json", "SHA256SUMS"}
		for _, name := range outputNames {
			if err := os.WriteFile(filepath.Join(output, name), []byte("prior "+name+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		args := []string{"-dir", artifacts, "-version", testVersion, "-commit", testCommit, "-table", table, "-o", output}
		source := "-also"
		if test.fromTable {
			source = "table"
			data, err := os.ReadFile(table)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(table, append(data, []byte(test.name+"\n")...), 0o600); err != nil {
				t.Fatal(err)
			}
		} else {
			args = append(args, "-also", test.name+"="+input)
		}
		if err := run(args); err == nil || err.Error() != test.name+" is ursums's own" {
			t.Errorf("reserved artifact %s from %s yielded %v", test.name, source, err)
		}
		for _, name := range outputNames {
			data, err := os.ReadFile(filepath.Join(output, name))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "prior "+name+"\n" {
				t.Errorf("reserved artifact %s from %s changed %s", test.name, source, name)
			}
		}
	}
}

// The cloud metadata file is hashed as supplied. Adding a duplicate name leaves that inventory intact.
func TestSumsTakeCloudImageManifestBesideTheTable(t *testing.T) {
	table, artifacts := writeTestRelease(t)
	const manifestName = "ur-cloud-images.json"
	manifest := filepath.Join(t.TempDir(), manifestName)
	payload := []byte("{\"fixture\":true}\n")
	if err := os.WriteFile(manifest, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	output := t.TempDir()
	args := []string{"-dir", artifacts, "-version", testVersion, "-commit", testCommit, "-table", table, "-o", output, "-also", manifestName + "=" + manifest}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	sumsPath := filepath.Join(output, "SHA256SUMS")
	releasePath := filepath.Join(output, "ur-release.json")
	sums, err := os.ReadFile(sumsPath)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(payload)
	manifestLine := hex.EncodeToString(hash[:]) + "  " + manifestName + "\n"
	if strings.Count(string(sums), manifestLine) != 1 {
		t.Errorf("the exact cloud metadata digest is absent or repeated in the sums")
	}
	inventory, err := os.ReadFile(releasePath)
	if err != nil {
		t.Fatal(err)
	}
	var release urRelease
	if err := json.Unmarshal(inventory, &release); err != nil {
		t.Fatal(err)
	}
	wantArtifacts := []string{
		"ur-" + testVersion + "-darwin-arm64.pkg",
		"ur-" + testVersion + "-linux-arm64.tar.gz",
		manifestName,
		"ur_" + testVersion + "_amd64.deb",
	}
	if release.Version != testVersion || !slices.Equal(release.Artifacts, wantArtifacts) {
		t.Errorf("unexpected release inventory %+v", release)
	}

	for _, repeated := range []string{manifestName, "ur-" + testVersion + "-linux-arm64.tar.gz"} {
		err := run(append(slices.Clone(args), "-also", repeated+"="+manifest))
		if err == nil || !strings.Contains(err.Error(), repeated+" is named twice") {
			t.Errorf("repeated additional artifact %s yielded %v", repeated, err)
		}
	}
	for _, file := range []struct {
		path string
		want []byte
	}{{path: releasePath, want: inventory}, {path: sumsPath, want: sums}} {
		data, err := os.ReadFile(file.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(file.want) {
			t.Errorf("a refused release changed %s", filepath.Base(file.path))
		}
	}
}

// Without the full id of a commit nobody could build the release again, so nothing is written.
func TestSumsRefuseAReleaseOfNoCommit(t *testing.T) {
	table, artifacts := writeTestRelease(t)
	for _, commit := range []string{"", testCommit[:12], testCommit + "0", "HEAD", strings.ToUpper(testCommit)} {
		output := t.TempDir()
		err := run([]string{"-dir", artifacts, "-version", testVersion, "-commit", commit, "-table", table, "-o", output})
		if err == nil || !strings.Contains(err.Error(), "commit") {
			t.Errorf("%q: %v", commit, err)
		}
		if entries, _ := os.ReadDir(output); len(entries) != 0 {
			t.Errorf("%q: a refused run wrote %d files", commit, len(entries))
		}
	}
}
