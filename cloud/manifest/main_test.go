// SPDX-License-Identifier: MPL-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testVersion       = "2026.12.15-1234567"
	testSidecarCommit = "0123456789abcdef0123456789abcdef01234567"
	testProject       = "ur-publish-test"
	testBucket        = "ur-cloud-templates-test"
	testFirmware      = "f0f1f2f3f4f5f6f7f8f9fafbfcfdfeff000102030405060708090a0b0c0d0e0f"
	testTool          = "sev-snp-measure 0.0.12 sha256:1111111111111111111111111111111111111111111111111111111111111111"
)

// A release's inputs, as the pipeline's scripts leave them, in a temp directory: four raw disks, the
// importers' and measure.zsh's rows, the offered shapes and the template.
type testRelease struct {
	directory string
	images    map[string]string
	digests   map[string]string
	gcp       string
	aws       string
	measured  string
	shapes    string
	template  string
}

func testDigest(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

// A 48-byte measurement in hex, distinct per vCPU count.
func testMeasurement(vcpus int) string {
	return strings.Repeat(fmt.Sprintf("%02x", vcpus), 48)
}

func writeTestFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newTestRelease(t *testing.T) *testRelease {
	t.Helper()
	directory := t.TempDir()
	release := &testRelease{directory: directory, images: map[string]string{}, digests: map[string]string{}}
	for _, key := range []string{"enclave/aws", "enclave/gcp", "indexer/aws", "indexer/gcp"} {
		path := filepath.Join(directory, strings.ReplaceAll(key, "/", "-")+".raw")
		content := "raw disk of " + key + "\n"
		writeTestFile(t, path, content)
		release.images[key] = path
		release.digests[key] = testDigest(content)
	}
	dashed := strings.ReplaceAll(testVersion, ".", "-")
	release.gcp = filepath.Join(directory, "gcp.tsv")
	writeTestFile(t, release.gcp, fmt.Sprintf(
		"enclave\t%s\t%s\tur-enclave-%s\tur-enclave\tGVNIC,SEV_SNP_CAPABLE,TDX_CAPABLE,UEFI_COMPATIBLE,VIRTIO_SCSI_MULTIQUEUE\n"+
			"indexer\t%s\t%s\tur-indexer-%s\tur-indexer\tGVNIC,UEFI_COMPATIBLE,VIRTIO_SCSI_MULTIQUEUE\n",
		release.digests["enclave/gcp"], testProject, dashed, release.digests["indexer/gcp"], testProject, dashed))
	release.aws = filepath.Join(directory, "aws.tsv")
	writeTestFile(t, release.aws, fmt.Sprintf(
		"enclave\t%[1]s\tus-east-2\tami-0123456789abcdef0\tur-enclave-%[3]s\n"+
			"enclave\t%[1]s\teu-west-1\tami-0123456789abcdef1\tur-enclave-%[3]s\n"+
			"indexer\t%[2]s\tus-west-2\tami-0123456789abcdef2\tur-indexer-%[3]s\n"+
			"indexer\t%[2]s\teu-west-1\tami-0123456789abcdef3\tur-indexer-%[3]s\n",
		release.digests["enclave/aws"], release.digests["indexer/aws"], testVersion))
	release.shapes = filepath.Join(directory, "aws-enclave-shapes.txt")
	writeTestFile(t, release.shapes, "# offered shapes\nm6a.large 2\n\nm6a.xlarge 4\nc6a.large 2\n")
	release.measured = filepath.Join(directory, "measurements.tsv")
	writeTestFile(t, release.measured, fmt.Sprintf(
		"m6a.xlarge\t4\t%s\t%s\t%s\nm6a.large\t2\t%s\t%s\t%s\nc6a.large\t2\t%s\t%s\t%s\n",
		testMeasurement(4), testFirmware, testTool, testMeasurement(2), testFirmware, testTool, testMeasurement(2), testFirmware, testTool))
	release.template = filepath.Join(directory, "cloud_aws_stack.json")
	writeTestFile(t, release.template, testTemplateSource)
	return release
}

// A template source as sidecar's cloud_aws_stack.json holds it: an image mapping with one placeholder
// row, read by the launch template per region, beside an inline array that the fill must keep as it is.
const testTemplateSource = `{
  "AWSTemplateFormatVersion": "2010-09-09",
  "Parameters": {
    "Kind": {"Type": "String", "AllowedValues": ["indexer", "indexer_enclave", "agents_enclave"]}
  },
  "Mappings": {
    "Images": {
      "unpublished": {
        "indexer": "unpublished",
        "enclave": "unpublished"
      }
    }
  },
  "Resources": {
    "Launch": {"Properties": {"ImageId": {"Fn::FindInMap": ["Images", {"Ref": "AWS::Region"}, "indexer"]}}}
  }
}
`

// testTemplateSource filled with newTestRelease's AMIs: a row per region, each naming both roles, and the
// placeholder where the release has no AMI of a role. Nothing else changes.
const testTemplateFilled = `{
  "AWSTemplateFormatVersion": "2010-09-09",
  "Parameters": {
    "Kind": {"Type": "String", "AllowedValues": ["indexer", "indexer_enclave", "agents_enclave"]}
  },
  "Mappings": {
    "Images": {
      "eu-west-1": {
        "enclave": "ami-0123456789abcdef1",
        "indexer": "ami-0123456789abcdef3"
      },
      "us-east-2": {
        "enclave": "ami-0123456789abcdef0",
        "indexer": "unpublished"
      },
      "us-west-2": {
        "enclave": "unpublished",
        "indexer": "ami-0123456789abcdef2"
      }
    }
  },
  "Resources": {
    "Launch": {"Properties": {"ImageId": {"Fn::FindInMap": ["Images", {"Ref": "AWS::Region"}, "indexer"]}}}
  }
}
`

func (self *testRelease) arguments(output string) []string {
	arguments := []string{"write", "-version", testVersion, "-sidecar-commit", testSidecarCommit, "-o", output,
		"-gcp", self.gcp, "-aws", self.aws, "-measurements", self.measured, "-aws-enclave-shapes", self.shapes,
		"-aws-indexer-regions", "us-west-2,eu-west-1", "-template-source", self.template,
		"-template-bucket", testBucket, "-template-region", "us-east-1"}
	for _, key := range []string{"enclave/aws", "enclave/gcp", "indexer/aws", "indexer/gcp"} {
		arguments = append(arguments, "-image", key+"="+self.images[key])
	}
	return arguments
}

// Writes the release's manifest and returns its path.
func (self *testRelease) write(t *testing.T) string {
	t.Helper()
	output := t.TempDir()
	if err := defaultManifestSettings().run(self.arguments(output), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(output, manifestName)
}

func runRows(t *testing.T, manifest string, kind string) (string, error) {
	t.Helper()
	output := bytes.Buffer{}
	err := defaultManifestSettings().run([]string{"rows", "-version", testVersion, manifest, kind}, &output)
	return output.String(), err
}

func TestCloudImageManifestWriteThenRows(t *testing.T) {
	release := newTestRelease(t)
	manifest := release.write(t)
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		`"format": 1`, `"version": "` + testVersion + `"`, `"sidecar_commit": "` + testSidecarCommit + `"`,
		`"os": "ubuntu-24.04"`, `"sha256": "` + release.digests["enclave/aws"] + `"`,
		`"machine_type": "c6a.large"`, `"vcpus": 4`, `"vmm_type": "ec2"`, `"measurement": "` + testMeasurement(4) + `"`,
		`"name": "ur-cloud-aws-` + testVersion + `.json"`, `"sha256": "` + testDigest(testTemplateFilled) + `"`,
		`"url": "https://` + testBucket + `.s3.us-east-1.amazonaws.com/ur/` + testVersion + `/ur-cloud-aws-` + testVersion + `.json"`,
	} {
		if !strings.Contains(string(data), field) {
			t.Errorf("the manifest lacks %s:\n%s", field, data)
		}
	}
	if strings.Index(string(data), `"machine_type": "c6a.large"`) > strings.Index(string(data), `"machine_type": "m6a.large"`) {
		t.Error("measurements are not in machine type order")
	}

	dashed := strings.ReplaceAll(testVersion, ".", "-")
	enclaveGcp, indexerGcp := release.digests["enclave/gcp"], release.digests["indexer/gcp"]
	enclaveAws, indexerAws := release.digests["enclave/aws"], release.digests["indexer/aws"]
	rows := map[string]string{
		"gcp": "enclave\t" + enclaveGcp + "\t" + testProject + "\tur-enclave-" + dashed + "\n" +
			"indexer\t" + indexerGcp + "\t" + testProject + "\tur-indexer-" + dashed + "\n",
		"aws": "enclave\t" + enclaveAws + "\teu-west-1\tami-0123456789abcdef1\n" +
			"enclave\t" + enclaveAws + "\tus-east-2\tami-0123456789abcdef0\n" +
			"indexer\t" + indexerAws + "\teu-west-1\tami-0123456789abcdef3\n" +
			"indexer\t" + indexerAws + "\tus-west-2\tami-0123456789abcdef2\n",
	}
	for kind, want := range rows {
		got, err := runRows(t, manifest, kind)
		if err != nil || got != want {
			t.Errorf("rows %s = %q, %v; want %q", kind, got, err, want)
		}
	}
	template, err := runRows(t, manifest, "template")
	fields := strings.Split(strings.TrimSuffix(template, "\n"), "\t")
	if err != nil || len(fields) != 6 || fields[2] != testBucket || fields[3] != "us-east-1" ||
		fields[4] != "ur/"+testVersion+"/ur-cloud-aws-"+testVersion+".json" {
		t.Errorf("rows template = %q, %v", template, err)
	}

	// Writing the same inputs again gives the same bytes.
	again := release.write(t)
	againData, err := os.ReadFile(again)
	if err != nil || !bytes.Equal(data, againData) {
		t.Errorf("two writes of the same release differ: %v", err)
	}
}

// write fills the template's image mapping with the release's AMIs and writes it beside the manifest,
// which holds its digest; every other byte is the source's.
func TestCloudImageManifestFillsTheTemplatesImages(t *testing.T) {
	release := newTestRelease(t)
	manifest := release.write(t)
	filled, err := os.ReadFile(filepath.Join(filepath.Dir(manifest), "ur-cloud-aws-"+testVersion+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(filled) != testTemplateFilled {
		t.Errorf("the release template is\n%s\nwant\n%s", filled, testTemplateFilled)
	}
	data, err := os.ReadFile(manifest)
	if err != nil || !strings.Contains(string(data), `"sha256": "`+testDigest(testTemplateFilled)+`"`) {
		t.Errorf("the manifest does not hold the filled template's digest: %v", err)
	}
	source, err := os.ReadFile(release.template)
	if err != nil || string(source) != testTemplateSource {
		t.Errorf("write changed the source template: %v", err)
	}
}

// Each mutation of one input must refuse the whole manifest and leave none behind.
func TestCloudImageManifestRefusesInconsistentInputs(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(release *testRelease)
		want   string
	}{
		{"a GCP row from another build", func(release *testRelease) {
			rewrite(release.gcp, release.digests["enclave/gcp"], testDigest("other"))
		}, "names digest"},
		{"an enclave AMI outside the SEV-SNP regions", func(release *testRelease) {
			rewrite(release.aws, "\teu-west-1\tami-0123456789abcdef1", "\tus-east-1\tami-0123456789abcdef1")
		}, "want exactly"},
		{"a missing enclave region", func(release *testRelease) {
			dropLine(release.aws, "ami-0123456789abcdef1")
		}, "want exactly"},
		{"an indexer region the wizard does not offer", func(release *testRelease) {
			rewrite(release.aws, "\tus-west-2\t", "\tap-south-1\t")
		}, "offered regions"},
		{"a missing GCP image", func(release *testRelease) {
			dropLine(release.gcp, "ur-indexer-")
		}, "no GCP image"},
		{"an enclave image without TDX", func(release *testRelease) {
			rewrite(release.gcp, "TDX_CAPABLE,", "")
		}, "guest OS features"},
		{"an image named for another release", func(release *testRelease) {
			rewrite(release.gcp, "ur-indexer-"+strings.ReplaceAll(testVersion, ".", "-"), "ur-indexer-2026-1-1-1")
		}, "GCP image name"},
		{"an offered shape left unmeasured", func(release *testRelease) {
			dropLine(release.measured, "c6a.large")
		}, "no measurement for [c6a.large]"},
		{"a shape the enclave is not offered on", func(release *testRelease) {
			appendLine(release.measured, "r6a.large\t2\t"+testMeasurement(2)+"\t"+testFirmware+"\t"+testTool)
		}, "not offered on"},
		{"a shape measured with the wrong vCPU count", func(release *testRelease) {
			rewrite(release.measured, "m6a.xlarge\t4\t", "m6a.xlarge\t8\t")
		}, "measured with 8 vCPUs"},
		{"a short measurement", func(release *testRelease) {
			rewrite(release.measured, testMeasurement(4), testMeasurement(4)[:94])
		}, "48-byte measurement"},
		{"two firmware digests", func(release *testRelease) {
			rewrite(release.measured, "m6a.xlarge\t4\t"+testMeasurement(4)+"\t"+testFirmware, "m6a.xlarge\t4\t"+testMeasurement(4)+"\t"+testDigest("other firmware"))
		}, "firmware digest"},
		{"a blank row", func(release *testRelease) {
			appendLine(release.aws, "")
		}, "tab-separated fields"},
		{"a template that is not CloudFormation", func(release *testRelease) {
			writeFile(release.template, "{\"Parameters\": {}}\n")
		}, "no Resources"},
		{"a template with no image mapping", func(release *testRelease) {
			writeFile(release.template, "{\"Mappings\": {\"Other\": {}}, \"Resources\": {}}\n")
		}, "no Mappings.Images mapping"},
		{"a template already filled", func(release *testRelease) {
			writeFile(release.template, testTemplateFilled)
		}, "already names eu-west-1"},
		{"a template naming its mappings twice", func(release *testRelease) {
			rewrite(release.template, "\"Resources\": {", "\"Mappings\": {\"Images\": {\"us-east-2\": {}}},\n  \"Resources\": {")
		}, "names \"Mappings\" twice"},
		{"a template with data after it", func(release *testRelease) {
			appendLine(release.template, "{}")
		}, "not a JSON object"},
		{"an image mapping that is not an object", func(release *testRelease) {
			writeFile(release.template, "{\"Mappings\": {\"Images\": []}, \"Resources\": {}}\n")
		}, "not an object"},
		{"a raw disk that is empty", func(release *testRelease) {
			writeFile(release.images["indexer/gcp"], "")
		}, "not a nonempty file"},
	} {
		release := newTestRelease(t)
		test.mutate(release)
		output := t.TempDir()
		err := defaultManifestSettings().run(release.arguments(output), &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v, want a refusal naming %q", test.name, err, test.want)
		}
		for _, name := range []string{manifestName, templateName(testVersion)} {
			if _, statErr := os.Stat(filepath.Join(output, name)); !os.IsNotExist(statErr) {
				t.Errorf("%s: a refused write left %s", test.name, name)
			}
		}
	}
}

func TestCloudImageManifestRefusesMissingArguments(t *testing.T) {
	release := newTestRelease(t)
	for _, drop := range []string{"-template-bucket", "-sidecar-commit", "-image", "-template-source"} {
		arguments := release.arguments(t.TempDir())
		kept := []string{}
		for index := 0; index < len(arguments); index++ {
			if arguments[index] == drop {
				index++
				continue
			}
			kept = append(kept, arguments[index])
		}
		if err := defaultManifestSettings().run(kept, &bytes.Buffer{}); err == nil {
			t.Errorf("a write without %s succeeded", drop)
		}
	}
}

// check and rows read only a canonical, complete manifest for the release they are given.
func TestCloudImageManifestReadIsStrict(t *testing.T) {
	manifest := newTestRelease(t).write(t)
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	settings := defaultManifestSettings()
	for _, test := range []struct {
		name    string
		data    string
		version string
		want    string
	}{
		{"an unknown field", strings.Replace(string(data), "{\n", "{\n  \"extra\": true,\n", 1), testVersion, "unknown field"},
		{"trailing data", string(data) + "{}\n", testVersion, "data after"},
		{"other whitespace", strings.ReplaceAll(string(data), "  ", "\t"), testVersion, "canonical"},
		{"another release", string(data), "2026.12.16-1", "not 2026.12.16-1"},
		{"a later format", strings.Replace(string(data), `"format": 1`, `"format": 2`, 1), testVersion, "format 2"},
		{"an oversized file", string(data) + strings.Repeat(" ", int(settings.MaxManifestByteCount)), testVersion, "larger than"},
	} {
		path := filepath.Join(t.TempDir(), manifestName)
		writeFile(path, test.data)
		if _, err := settings.read(path, test.version); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v, want a refusal naming %q", test.name, err, test.want)
		}
	}
	if _, err := runRows(t, manifest, "azure"); err == nil {
		t.Error("rows took an unknown kind")
	}
}

// check binds the manifest to the release commit, the release template to the manifest's digest, and that
// template to the commit's source filled with the manifest's AMIs.
func TestCloudImageManifestCheckBindsCommitAndTemplate(t *testing.T) {
	release := newTestRelease(t)
	manifest := release.write(t)
	filled := filepath.Join(filepath.Dir(manifest), templateName(testVersion))
	settings := defaultManifestSettings()
	check := func(arguments ...string) error {
		return settings.run(append(append([]string{"check", "-version", testVersion}, arguments...), manifest), &bytes.Buffer{})
	}
	if err := check("-sidecar-commit", testSidecarCommit, "-template", filled, "-template-source", release.template); err != nil {
		t.Fatal(err)
	}
	if err := check("-sidecar-commit", strings.Repeat("f", 40)); err == nil || !strings.Contains(err.Error(), "release pins") {
		t.Errorf("another commit: %v", err)
	}
	other := filepath.Join(t.TempDir(), "template.json")
	writeFile(other, "{\"Resources\": {\"Changed\": {}}}\n")
	if err := check("-template", other); err == nil || !strings.Contains(err.Error(), "manifest holds") {
		t.Errorf("another template: %v", err)
	}
	if err := check("-template", release.template); err == nil || !strings.Contains(err.Error(), "manifest holds") {
		t.Errorf("the unfilled source as the release template: %v", err)
	}
	if err := check("-template-source", release.template); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("a source with no release template to compare: %v", err)
	}
	// The release copy is the one the manifest holds, but another commit's source does not fill to it.
	changed := filepath.Join(t.TempDir(), "cloud_aws_stack.json")
	writeFile(changed, strings.Replace(testTemplateSource, `"2010-09-09"`, `"2010-09-10"`, 1))
	if err := check("-template", filled, "-template-source", changed); err == nil || !strings.Contains(err.Error(), "not the source template filled") {
		t.Errorf("another commit's source: %v", err)
	}
}

func writeFile(path string, content string) {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		panic(err)
	}
}

func rewrite(path string, old string, replacement string) {
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	if !strings.Contains(string(data), old) {
		panic(path + " lacks " + old)
	}
	writeFile(path, strings.Replace(string(data), old, replacement, 1))
}

func dropLine(path string, containing string) {
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	kept := []string{}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if line != "" && !strings.Contains(line, containing) {
			kept = append(kept, line)
		}
	}
	writeFile(path, strings.Join(kept, ""))
}

func appendLine(path string, line string) {
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	writeFile(path, string(data)+line+"\n")
}
