// SPDX-License-Identifier: MPL-2.0

// The cloud images and template (DESIGN.md §19.11, D-OPS-25; DESIGN-COMPUTE.md §11.3, §11.5, D-ENC-22;
// STORAGE-814's T72). Nothing here reaches a cloud. A stand-in for gcloud and the AWS CLI keeps each
// image, AMI and S3 object in a temp directory and logs every call. A stand-in sev-snp-measure archive
// is pinned by a throwaway lock. The route under test is the release's own: build/cloud's import scripts,
// measure.zsh and the manifest tool, then ursums, the release's signatures (as a stand-in ur reads them,
// ur_signed_release_test.go), and ur-cloud-publish.zsh's checks and publishing acts. The image builds
// themselves (mkosi) are not run, since agents cannot fetch mkosi or the snapshots (QD-025). Their recipes
// are linted here and in sidecar's enclave_image_cloud_test.go.

package allbuild

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	cloudTestProject        = "ur-publish-test"
	cloudTestTemplateBucket = "ur-cloud-templates-test"
	cloudTestTemplateRegion = "us-east-1"
	cloudTestToolVersion    = "0.0.12"
)

// The stand-in for gcloud, the AWS CLI and GNU tar, by the name it is called under. State lives under
// $FAKE_CLOUD, and every call is a line of $FAKE_CLOUD/log.
const fakeCloudScript = `#!/usr/bin/env zsh
emulate -R zsh
setopt no_unset pipe_fail
program=${0:t}
state=$FAKE_CLOUD
print -r -- "$program ${(j: :)argv}" >> "$state/log"
value () {
    local flag=$1
    shift
    while (( $# > 1 )); do
        if [[ "$1" == "$flag" ]]; then
            print -r -- "$2"
            return 0
        fi
        shift
    done
    return 1
}
case "$program" in
gcloud)
    case "$1 $2 $3" in
    "compute images list")
        name=$(value --filter "$@") || exit 98
        name=${name#name=}
        [[ -f "$state/gcp/$name" ]] && cat "$state/gcp/$name"
        exit 0 ;;
    "compute images create")
        [[ -e "$state/gcp/$4" ]] && exit 1
        mkdir -p "$state/gcp" "$state/gcp-boot-list" && value --description "$@" > "$state/gcp/$4" || exit 98
        if list=$(value --signature-database-file "$@"); then
            base64 < "$list" | tr -d '\n' > "$state/gcp-boot-list/$4"
        fi ;;
    "compute images describe")
        [[ -f "$state/gcp/$4" ]] || exit 1
        if [[ "$(value --format "$@")" == *dbs* ]]; then
            [[ -f "$state/gcp-boot-list/$4" ]] && cat "$state/gcp-boot-list/$4"
            exit 0
        fi
        cat "$state/gcp/$4" ;;
    "compute images add-iam-policy-binding") ;;
    "storage cp --no-clobber") ;;
    *) exit 99 ;;
    esac ;;
aws)
    region=$(value --region "$@") || region=
    case "$1 $2" in
    "ec2 describe-images")
        if filter=$(value --filters "$@"); then
            name=${filter#Name=name,Values=}
            [[ -f "$state/aws/$region/$name" ]] && cat "$state/aws/$region/$name"
            exit 0
        fi
        ami=$(value --image-ids "$@") || exit 98
        [[ -f "$state/ami/$ami" ]] || exit 1
        cat "$state/ami/$ami" ;;
    "s3 cp") ;;
    "ec2 import-snapshot") print -r -- import-snap-0123456789abcdef0 ;;
    "ec2 wait") ;;
    "ec2 describe-import-snapshot-tasks") print -r -- snap-0123456789abcdef0 ;;
    "ec2 register-image"|"ec2 copy-image")
        name=$(value --name "$@") || exit 98
        if [[ "$2" == register-image ]]; then
            spec=$(value --tag-specifications "$@") || exit 98
            digest=${${spec#*Key=ur:sha256,Value=}%%\}*}
        else
            digest=$(cat "$state/ami/$(value --source-image-id "$@")") || exit 1
        fi
        count=$(( $(cat "$state/count" 2> /dev/null || print 0) + 1 ))
        print -r -- $count > "$state/count"
        ami=$(printf 'ami-%017x' $count)
        mkdir -p "$state/aws/$region" "$state/ami"
        print -r -- "$digest" > "$state/ami/$ami"
        print -r -- "$ami"$'\t'"$digest" > "$state/aws/$region/$name"
        print -r -- "$ami" ;;
    "ec2 get-image-block-public-access-state")
        variable="FAKE_BPA_${region//-/_}"
        print -r -- "${(P)variable:-unblocked}" ;;
    "ec2 modify-image-attribute") ;;
    "s3api head-object")
        object="$state/s3/$(value --bucket "$@")/$(value --key "$@")"
        if [[ -f "$object" ]]; then
            cat "$object"
        else
            print -u2 -- "An error occurred (404) when calling the HeadObject operation: Not Found"
            exit 254
        fi ;;
    "s3api put-object")
        object="$state/s3/$(value --bucket "$@")/$(value --key "$@")"
        [[ "$(value --if-none-match "$@")" == '*' ]] || exit 97
        if [[ -e "$object" ]]; then
            print -u2 -- "An error occurred (PreconditionFailed) when calling the PutObject operation"
            exit 254
        fi
        mkdir -p "${object:h}" && value --checksum-sha256 "$@" > "$object" ;;
    *) exit 99 ;;
    esac ;;
tar)
    print -r -- "tar of $*" ;;
esac
`

// The stand-in for gcpmeasure, which has tests of its own: the Secure Boot list of one file, here the raw
// disk's digest, and a measurements file that is of an image when its one line names the image, version and
// commit.
const fakeGcpMeasure = `#!/usr/bin/env python3
import base64, hashlib, sys
arguments = sys.argv[1:]
if arguments[0] == "db" and len(arguments) == 3:
    with open(arguments[1], "rb") as raw, open(arguments[2], "xb") as out:
        out.write(bytes.fromhex("2616c4c14c509240aca941f9369343284c0000000000000030000000") + bytes(16) + hashlib.sha256(raw.read()).digest())
elif arguments[0] == "check":
    flags = dict(zip(arguments[1:-1:2], arguments[2:-1:2]))
    with open(arguments[-1]) as file:
        if file.read() != "measured %s %s %s\n" % (flags["-image-sha256"], flags["-version"], flags["-sidecar-commit"]):
            sys.exit("gcpmeasure: another image's measurements")
    if not flags["-shapes"].endswith("/gcp-enclave-shapes.txt"):
        sys.exit("gcpmeasure: no shapes")
else:
    sys.exit(64)
`

// The stand-in sev-snp-measure: SHA-384 over the firmware and the vCPU count, in upper case, so
// measure.zsh's lowering is exercised. FAKE_MEASURE_JUNK makes it print prose instead.
const fakeMeasureCli = `import argparse, hashlib, os


def main():
    parser = argparse.ArgumentParser()
    for flag in ("--mode", "--vmm-type", "--ovmf", "--output-format"):
        parser.add_argument(flag, required=True)
    parser.add_argument("--vcpus", type=int, required=True)
    arguments = parser.parse_args()
    if arguments.mode != "snp" or arguments.vmm_type != "ec2" or arguments.output_format != "hex":
        return 2
    with open(arguments.ovmf, "rb") as firmware:
        digest = hashlib.sha384(firmware.read() + str(arguments.vcpus).encode()).hexdigest()
    if os.environ.get("FAKE_MEASURE_JUNK"):
        print("Calculated SNP guest measurement: " + digest)
    else:
        print(digest.upper())
    return 0
`

// The stand-in clouds and the tools the scripts call.
type fakeCloud struct {
	state    string
	bin      string
	manifest string
}

func newFakeCloud(t *testing.T) *fakeCloud {
	t.Helper()
	cloud := &fakeCloud{state: t.TempDir(), bin: t.TempDir()}
	for _, name := range []string{"gcloud", "aws", "tar"} {
		writeTestScript(t, filepath.Join(cloud.bin, name), fakeCloudScript)
	}
	writeTestScript(t, filepath.Join(cloud.bin, "gcpmeasure"), fakeGcpMeasure)
	if err := os.WriteFile(filepath.Join(cloud.state, "log"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cloud.manifest = filepath.Join(t.TempDir(), "manifest")
	build := exec.Command("go", "build", "-o", cloud.manifest, ".")
	build.Dir = filepath.Join(rolloutRoot(t), "..", "cloud", "manifest")
	build.Env = environmentWith("GOWORK=off", "GOTOOLCHAIN=local", cloudTestGoFlags(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the manifest tool: %v\n%s", err, output)
	}
	return cloud
}

func (self *fakeCloud) environment(extra ...string) []string {
	return environmentWith(append([]string{
		"UR_GCLOUD=" + filepath.Join(self.bin, "gcloud"), "UR_AWS=" + filepath.Join(self.bin, "aws"),
		"UR_TAR=" + filepath.Join(self.bin, "tar"), "FAKE_CLOUD=" + self.state, "UR_CLOUD_MANIFEST=" + self.manifest,
		"UR_CLOUD_GCPMEASURE=" + filepath.Join(self.bin, "gcpmeasure"),
		"UR_CLOUD_GCP_PROJECT=" + cloudTestProject, "UR_CLOUD_GCP_STAGING_BUCKET=ur-staging-test",
		"UR_CLOUD_AWS_STAGING_BUCKET=ur-import-test",
	}, extra...)...)
}

// Every call the clouds have seen.
func (self *fakeCloud) calls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(self.state, "log"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// Whether a cloud call shares an image or writes the public template, the acts only ur-cloud-publish.zsh may take.
func cloudPublishingAct(call string) bool {
	for _, act := range []string{"add-iam-policy-binding", "modify-image-attribute", "launch-permission", "s3api put-object"} {
		if strings.Contains(call, act) {
			return true
		}
	}
	return false
}

// A build/cloud script's result, with its standard output apart.
type cloudScriptResult struct {
	exitCode int
	stdout   string
	stderr   string
}

func runCloudScript(t *testing.T, environment []string, script string, arguments ...string) cloudScriptResult {
	t.Helper()
	command := exec.Command("zsh", append([]string{filepath.Join(rolloutRoot(t), "..", "cloud", script)}, arguments...)...)
	command.Env = environment
	stdout, stderr := bytes.Buffer{}, bytes.Buffer{}
	command.Stdout, command.Stderr = &stdout, &stderr
	result := cloudScriptResult{}
	if err := command.Run(); err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) {
			t.Fatal(err)
		}
		result.exitCode = exitError.ExitCode()
	}
	result.stdout, result.stderr = stdout.String(), stderr.String()
	return result
}

// A sev-snp-measure source archive holding the stand-in, and a lock pinning it.
func fakeMeasureTool(t *testing.T) (string, string) {
	t.Helper()
	data := bytes.Buffer{}
	compressed := gzip.NewWriter(&data)
	archive := tar.NewWriter(compressed)
	for name, content := range map[string]string{
		"sev_snp_measure-" + cloudTestToolVersion + "/sevsnpmeasure/__init__.py": "",
		"sev_snp_measure-" + cloudTestToolVersion + "/sevsnpmeasure/cli.py":      fakeMeasureCli,
	} {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	path := filepath.Join(directory, "sev_snp_measure-"+cloudTestToolVersion+".tar.gz")
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data.Bytes())
	lock := filepath.Join(directory, "sev-snp-measure.lock")
	copyTestContent(t, lock, "version="+cloudTestToolVersion+"\nsha256="+hex.EncodeToString(sum[:])+"\n")
	return path, lock
}

// What the stand-in measures for a firmware and vCPU count.
func fakeMeasurement(firmware []byte, vcpus string) string {
	sum := sha512.Sum384(append(append([]byte{}, firmware...), vcpus...))
	return hex.EncodeToString(sum[:])
}

// A release's cloud pipeline run against the stand-ins, up to its manifest and the template it fills.
type cloudPipeline struct {
	cloud    *fakeCloud
	version  string
	manifest string
	// The release's template, ur-cloud-aws-<version>.json beside the manifest, and its source.
	template string
	source   string
	firmware []byte
	// The two other files of the release beside them: the template for another device of the person's, and the
	// enclave image's measurements at Google.
	deviceTemplate string
	measurements   string
}

// The names of a release's four files for its own cloud.
func cloudReleaseNames(version string) []string {
	return []string{"ur-cloud-images.json", "ur-cloud-aws-" + version + ".json", "ur-cloud-aws-device-" + version + ".json", "enclave-measurements.json"}
}

// A stand-in for sidecar's cloud_aws_device.json.
const cloudTestDeviceTemplate = "{\"AWSTemplateFormatVersion\": \"2010-09-09\", \"Resources\": {\"Anchor\": {\"Type\": \"AWS::RolesAnywhere::TrustAnchor\"}}}\n"

// sidecar's cloud_release_values.json as the owner fills it, for where runCloudPipeline publishes.
const cloudTestValues = `{
  "format": 1,
  "google_client_id": "123456789012-synthetic.apps.googleusercontent.com",
  "google_client_secret": "synthetic-desktop-client",
  "google_browser_client_id": "123456789012-page.apps.googleusercontent.com",
  "google_image_project": "` + cloudTestProject + `",
  "aws_template_bucket": "` + cloudTestTemplateBucket + `",
  "aws_template_region": "` + cloudTestTemplateRegion + `"
}
`

// A stand-in for sidecar's cloud_aws_stack.json: its image mapping holds the placeholder row alone.
const cloudTestTemplate = "{\"AWSTemplateFormatVersion\": \"2010-09-09\", \"Mappings\": {\"Images\": {\"unpublished\": {\"indexer\": \"unpublished\", \"enclave\": \"unpublished\"}}}, \"Resources\": {\"Vpc\": {\"Type\": \"AWS::EC2::VPC\"}}}\n"

// The GOFLAGS a test's own go build runs with: only the -toolexec of the run's compile gate, when the
// test runs under one, so a nested build still waits for a compile slot.
func cloudTestGoFlags() string {
	kept := []string{}
	for _, flag := range strings.Fields(os.Getenv("GOFLAGS")) {
		if strings.HasPrefix(flag, "-toolexec=") {
			kept = append(kept, flag)
		}
	}
	return "GOFLAGS=" + strings.Join(kept, " ")
}

// Imports four images privately, measures AWS's shapes and writes the manifest and the release's template,
// as build/cloud/README.md's steps do. source is the template source write fills.
func runCloudPipeline(t *testing.T, version string, sidecarCommit string, source string) *cloudPipeline {
	t.Helper()
	cloud := newFakeCloud(t)
	directory := t.TempDir()
	environment := cloud.environment()
	images := map[string]string{}
	rows := map[string]*strings.Builder{"gcp": {}, "aws": {}}
	for _, role := range []string{"enclave", "indexer"} {
		for _, provider := range []string{"gcp", "aws"} {
			raw := filepath.Join(directory, "ur-"+role+"-"+provider+".raw")
			copyTestContent(t, raw, "raw disk of "+role+" on "+provider+"\n")
			images[role+"/"+provider] = raw
			arguments := []string{"import", role, version, raw}
			if provider == "aws" && role == "enclave" {
				arguments = append(arguments, "us-east-2", "eu-west-1")
			} else if provider == "aws" {
				arguments = append(arguments, "us-west-2", "eu-west-1")
			}
			result := runCloudScript(t, environment, provider+"-publish.zsh", arguments...)
			if result.exitCode != 0 {
				t.Fatalf("%s import %s: %+v", provider, role, result)
			}
			rows[provider].WriteString(result.stdout)
		}
	}
	for provider, builder := range rows {
		copyTestContent(t, filepath.Join(directory, provider+".tsv"), builder.String())
	}

	archive, lock := fakeMeasureTool(t)
	firmware := []byte("AWS firmware built from its reproducible source\n")
	copyTestContent(t, filepath.Join(directory, "ovmf.fd"), string(firmware))
	shapes := filepath.Join(rolloutRoot(t), "..", "cloud", "aws-enclave-shapes.txt")
	measured := runCloudScript(t, cloud.environment("UR_SEV_SNP_MEASURE_ARCHIVE="+archive, "UR_SEV_SNP_MEASURE_LOCK="+lock),
		"measure.zsh", filepath.Join(directory, "ovmf.fd"), shapes, filepath.Join(directory, "measurements.tsv"))
	if measured.exitCode != 0 {
		t.Fatalf("measure: %+v", measured)
	}

	output := filepath.Join(directory, "out")
	arguments := []string{"write", "-version", version, "-sidecar-commit", sidecarCommit, "-o", output,
		"-gcp", filepath.Join(directory, "gcp.tsv"), "-aws", filepath.Join(directory, "aws.tsv"),
		"-measurements", filepath.Join(directory, "measurements.tsv"), "-aws-enclave-shapes", shapes,
		"-aws-indexer-regions", "us-west-2,eu-west-1", "-template-source", source,
		"-template-bucket", cloudTestTemplateBucket, "-template-region", cloudTestTemplateRegion}
	for key, path := range images {
		arguments = append(arguments, "-image", key+"="+path)
	}
	if output, err := exec.Command(cloud.manifest, arguments...).CombinedOutput(); err != nil {
		t.Fatalf("manifest write: %v\n%s", err, output)
	}
	pipeline := &cloudPipeline{cloud: cloud, version: version, manifest: filepath.Join(output, "ur-cloud-images.json"),
		template: filepath.Join(output, "ur-cloud-aws-"+version+".json"), source: source, firmware: firmware,
		deviceTemplate: filepath.Join(output, "ur-cloud-aws-device-"+version+".json"), measurements: filepath.Join(output, "enclave-measurements.json")}
	copyTestContent(t, pipeline.deviceTemplate, cloudTestDeviceTemplate)
	enclave, err := os.ReadFile(images["enclave/gcp"])
	if err != nil {
		t.Fatal(err)
	}
	enclaveSum := sha256.Sum256(enclave)
	copyTestContent(t, pipeline.measurements, "measured "+hex.EncodeToString(enclaveSum[:])+" "+version+" "+sidecarCommit+"\n")
	return pipeline
}

// A signed release whose sums also list the four files for the own cloud, as ur release fetch writes it with them.
func writeCloudSignedRelease(t *testing.T, pipeline *cloudPipeline) string {
	t.Helper()
	cloudFolder, also := filepath.Dir(pipeline.manifest), []string{}
	for _, name := range cloudReleaseNames(pipeline.version) {
		also = append(also, name+"="+filepath.Join(cloudFolder, name))
	}
	release := writeTestSums(t, pipeline.version, also...)
	for _, name := range cloudReleaseNames(pipeline.version) {
		copyTestContent(t, filepath.Join(release, name), readTestFile(t, filepath.Join(cloudFolder, name)))
	}
	signTestRelease(t, release)
	return release
}

func runCloudPublish(t *testing.T, cloud *fakeCloud, release string, version string, extra ...string) componentResult {
	t.Helper()
	command := exec.Command("zsh", filepath.Join(rolloutRoot(t), "ur-cloud-publish.zsh"), version, release)
	command.Env = append(cloud.environment(extra...), "UR="+urStandInProgram(t))
	output, err := command.CombinedOutput()
	result := componentResult{output: string(output)}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		result.exitCode = exitError.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result
}

func writeCloudTestTemplate(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cloud_aws_stack.json")
	copyTestContent(t, path, cloudTestTemplate)
	return path
}

// The release's route end to end: the pipeline imports every image without sharing it, and only ur-cloud-publish.zsh,
// from a release that ur verifies, shares each image and uploads the template, after checking all of them.
func TestCloudImagesArePublishedFromASignedRelease(t *testing.T) {
	pipeline := runCloudPipeline(t, urTestVersion, strings.Repeat("a", 40), writeCloudTestTemplate(t))
	imported := pipeline.cloud.calls(t)
	for _, call := range imported {
		if cloudPublishingAct(call) {
			t.Errorf("the pipeline published an image itself: %s", call)
		}
	}
	manifest, err := os.ReadFile(pipeline.manifest)
	if err != nil {
		t.Fatal(err)
	}
	for shape, vcpus := range map[string]string{"m6a.large": "2", "c6a.16xlarge": "64", "r6a.4xlarge": "16"} {
		want := `"machine_type": "` + shape + `",
          "vcpus": ` + vcpus + `,
          "vmm_type": "ec2",
          "measurement": "` + fakeMeasurement(pipeline.firmware, vcpus) + `"`
		if !strings.Contains(string(manifest), want) {
			t.Errorf("the manifest lacks %s's measurement:\n%s", shape, manifest)
		}
	}

	release := writeCloudSignedRelease(t, pipeline)
	result := runCloudPublish(t, pipeline.cloud, release, urTestVersion)
	if result.exitCode != 0 {
		t.Fatalf("publishing failed: %+v", result)
	}
	// ur-cloud-publish.zsh checks every cloud before any act: both GCP images, the three regions' block public
	// access, all four AMIs and the template's key. Each share then checks its own cloud again before it
	// acts.
	published := pipeline.cloud.calls(t)[len(imported):]
	firstAct := -1
	checked := map[string]int{}
	acts := map[string]int{}
	for index, call := range published {
		if cloudPublishingAct(call) {
			if firstAct < 0 {
				firstAct = index
			}
			for _, act := range []string{"add-iam-policy-binding", "modify-image-attribute", "s3api put-object"} {
				if strings.Contains(call, act) {
					acts[act]++
				}
			}
			continue
		}
		if firstAct < 0 {
			for _, check := range []string{"compute images describe", "get-image-block-public-access-state", "--image-ids", "s3api head-object"} {
				if strings.Contains(call, check) {
					checked[check]++
				}
			}
		}
	}
	// GCP's two images are described twice before its first grant: once in ur-cloud-publish's pass, once in the
	// share's own. The enclave's Secure Boot list is read beside each.
	if firstAct < 0 || checked["compute images describe"] != 6 || checked["get-image-block-public-access-state"] != 3 ||
		checked["--image-ids"] != 4 || checked["s3api head-object"] != 2 {
		t.Errorf("checks %v before the first act at %d, want every image, region and the template checked first:\n%s",
			checked, firstAct, strings.Join(published, "\n"))
	}
	if acts["add-iam-policy-binding"] != 2 || acts["modify-image-attribute"] != 4 || acts["s3api put-object"] != 2 {
		t.Errorf("acts %v, want 2 GCP grants, 4 AMI launch permissions and 2 template uploads:\n%s", acts, strings.Join(published, "\n"))
	}
	for _, call := range published {
		if strings.Contains(call, "add-iam-policy-binding") && !strings.Contains(call, "--member allAuthenticatedUsers --role roles/compute.imageUser") {
			t.Errorf("a GCP grant other than imageUser to allAuthenticatedUsers: %s", call)
		}
		if strings.Contains(call, "modify-image-attribute") && !strings.Contains(call, "--launch-permission Add=[{Group=all}]") {
			t.Errorf("an AMI permission other than group all: %s", call)
		}
	}
	for _, path := range []string{pipeline.template, pipeline.deviceTemplate} {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		stored, err := os.ReadFile(filepath.Join(pipeline.cloud.state, "s3", cloudTestTemplateBucket, "ur", urTestVersion, filepath.Base(path)))
		if err != nil || strings.TrimSpace(string(stored)) != base64.StdEncoding.EncodeToString(sum[:]) {
			t.Errorf("%s was not uploaded with its SHA-256: %q, %v", filepath.Base(path), stored, err)
		}
	}

	// Running it again changes nothing in the clouds but grants that already hold.
	again := runCloudPublish(t, pipeline.cloud, release, urTestVersion)
	if again.exitCode != 0 {
		t.Fatalf("publishing again failed: %+v", again)
	}
	for _, call := range pipeline.cloud.calls(t)[len(imported)+len(published):] {
		if strings.Contains(call, "s3api put-object") {
			t.Errorf("publishing again wrote the template again: %s", call)
		}
	}
}

// Each refusal shares nothing and uploads nothing, and a release that ur does not verify is not even looked up in a cloud.
func TestCloudPublishRefusesBeforeAnyAct(t *testing.T) {
	pipeline := runCloudPipeline(t, urTestVersion, strings.Repeat("a", 40), writeCloudTestTemplate(t))
	release := writeCloudSignedRelease(t, pipeline)
	enclaveName := "ur-enclave-" + strings.ReplaceAll(urTestVersion, ".", "-")
	replaced, bootList := filepath.Join(pipeline.cloud.state, "gcp", enclaveName), filepath.Join(pipeline.cloud.state, "gcp-boot-list", enclaveName)
	original := readTestFile(t, replaced)
	signedManifest := readTestFile(t, filepath.Join(release, "ur-cloud-images.json"))
	signature := readTestFile(t, filepath.Join(release, "SHA256SUMS.sigs"))
	oneFile, signedMeasurements := readTestFile(t, bootList), readTestFile(t, filepath.Join(release, "enclave-measurements.json"))
	for _, test := range []struct {
		name    string
		prepare func()
		restore func()
		extra   []string
		want    string
		cloud   bool
	}{
		{"one of the two signatures missing", func() {
			os.Remove(filepath.Join(release, "SHA256SUMS.sigs"))
		}, func() {
			copyTestContent(t, filepath.Join(release, "SHA256SUMS.sigs"), signature)
		}, nil, "release verify refuses", false},
		{"a release with no cloud images", func() {
			os.Remove(filepath.Join(release, "ur-cloud-images.json"))
		}, func() {
			copyTestContent(t, filepath.Join(release, "ur-cloud-images.json"), signedManifest)
		}, nil, "holds no ur-cloud-images.json", false},
		{"a region blocking public AMIs", func() {}, func() {}, []string{"FAKE_BPA_eu_west_1=block-new-sharing"}, "blocks public AMIs", true},
		{"a GCP image replaced since the import", func() {
			copyTestContent(t, replaced, "ur enclave "+urTestVersion+" sha256:"+strings.Repeat("0", 64)+"\n")
		}, func() {
			copyTestContent(t, replaced, original)
		}, nil, "not the image the signed manifest names", true},
		{"a manifest the sums do not list", func() {
			copyTestContent(t, filepath.Join(release, "ur-cloud-images.json"), signedManifest+" ")
		}, func() {
			copyTestContent(t, filepath.Join(release, "ur-cloud-images.json"), signedManifest)
		}, nil, "release verify refuses", false},
		{"an enclave image that Secure Boot lets start another file", func() {
			copyTestContent(t, bootList, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 124)))
		}, func() {
			copyTestContent(t, bootList, oneFile)
		}, nil, "does not allow exactly one boot file", true},
		{"measurements the sums do not list", func() {
			copyTestContent(t, filepath.Join(release, "enclave-measurements.json"), "measured other\n")
		}, func() {
			copyTestContent(t, filepath.Join(release, "enclave-measurements.json"), signedMeasurements)
		}, nil, "release verify refuses", false},
		{"another object at the device template's key", func() {
			copyTestContent(t, filepath.Join(pipeline.cloud.state, "s3", cloudTestTemplateBucket, "ur", urTestVersion, "ur-cloud-aws-device-"+urTestVersion+".json"), "b3RoZXI=\n")
		}, func() {
			os.RemoveAll(filepath.Join(pipeline.cloud.state, "s3"))
		}, nil, "already holds other bytes", true},
		{"another object at the template's key", func() {
			copyTestContent(t, filepath.Join(pipeline.cloud.state, "s3", cloudTestTemplateBucket, "ur", urTestVersion, "ur-cloud-aws-"+urTestVersion+".json"), "b3RoZXI=\n")
		}, func() {
			os.RemoveAll(filepath.Join(pipeline.cloud.state, "s3"))
		}, nil, "already holds other bytes", true},
	} {
		test.prepare()
		calls := len(pipeline.cloud.calls(t))
		result := runCloudPublish(t, pipeline.cloud, release, urTestVersion, test.extra...)
		if result.exitCode != 1 || !strings.Contains(result.output, test.want) {
			t.Errorf("%s: %+v, want a refusal naming %q", test.name, result, test.want)
		}
		asked := pipeline.cloud.calls(t)[calls:]
		if (0 < len(asked)) != test.cloud {
			t.Errorf("%s: %d calls to the clouds", test.name, len(asked))
		}
		for _, call := range asked {
			if cloudPublishingAct(call) {
				t.Errorf("%s: a refused release was published: %s", test.name, call)
			}
		}
		test.restore()
	}
}

// An import never replaces an image or AMI of the release's name that holds other bytes, and reuses
// one that holds the same.
func TestCloudImageImportNeverReplacesAnImage(t *testing.T) {
	cloud := newFakeCloud(t)
	raw := filepath.Join(t.TempDir(), "ur-indexer.raw")
	copyTestContent(t, raw, "raw disk\n")
	environment := cloud.environment()
	for _, provider := range []struct {
		script    string
		arguments []string
	}{
		{"gcp-publish.zsh", []string{"import", "indexer", urTestVersion, raw}},
		{"aws-publish.zsh", []string{"import", "indexer", urTestVersion, raw, "us-west-2", "eu-west-1"}},
	} {
		first := runCloudScript(t, environment, provider.script, provider.arguments...)
		again := runCloudScript(t, environment, provider.script, provider.arguments...)
		if first.exitCode != 0 || again.exitCode != 0 || first.stdout != again.stdout {
			t.Errorf("%s: a second import of the same bytes is not the first's: %+v %+v", provider.script, first, again)
		}
	}
	calls := len(cloud.calls(t))
	copyTestContent(t, raw, "other raw disk\n")
	for _, provider := range []struct {
		script    string
		arguments []string
	}{
		{"gcp-publish.zsh", []string{"import", "indexer", urTestVersion, raw}},
		{"aws-publish.zsh", []string{"import", "indexer", urTestVersion, raw, "us-west-2", "eu-west-1"}},
	} {
		result := runCloudScript(t, environment, provider.script, provider.arguments...)
		if result.exitCode == 0 || !strings.Contains(result.stderr, "never") {
			t.Errorf("%s replaced an image of other bytes: %+v", provider.script, result)
		}
	}
	for _, call := range cloud.calls(t)[calls:] {
		if strings.Contains(call, "images create") || strings.Contains(call, "register-image") || strings.Contains(call, "copy-image") {
			t.Errorf("a refused import created an image: %s", call)
		}
	}
	for _, call := range cloud.calls(t) {
		if strings.Contains(call, "images create") && (!strings.Contains(call, "--family ur-indexer") ||
			!strings.Contains(call, "--guest-os-features GVNIC,UEFI_COMPATIBLE,VIRTIO_SCSI_MULTIQUEUE")) {
			t.Errorf("the indexer image was created outside its family or features: %s", call)
		}
		if strings.Contains(call, "register-image") && (!strings.Contains(call, "--boot-mode uefi") || !strings.Contains(call, "--imds-support v2.0") || strings.Contains(call, "--encrypted")) {
			t.Errorf("an AMI registered outside UEFI, IMDSv2 alone and unencrypted snapshots: %s", call)
		}
		if strings.Contains(call, "import-snapshot") && strings.Contains(call, "--encrypted") {
			t.Errorf("a public AMI's snapshot must be unencrypted: %s", call)
		}
	}
}

// The template upload never writes over another object and does nothing when its bytes are there.
func TestCloudImageTemplateIsNeverOverwritten(t *testing.T) {
	pipeline := runCloudPipeline(t, urTestVersion, strings.Repeat("a", 40), writeCloudTestTemplate(t))
	template := pipeline.template
	environment := pipeline.cloud.environment()
	object := filepath.Join(pipeline.cloud.state, "s3", cloudTestTemplateBucket, "ur", urTestVersion, "ur-cloud-aws-"+urTestVersion+".json")
	upload := func(arguments ...string) cloudScriptResult {
		return runCloudScript(t, environment, "aws-template-upload.zsh", append(arguments, urTestVersion, pipeline.manifest, template, pipeline.deviceTemplate)...)
	}
	countPuts := func() int {
		count := 0
		for _, call := range pipeline.cloud.calls(t) {
			if strings.Contains(call, "s3api put-object") {
				count++
				if !strings.Contains(call, "--if-none-match *") || !strings.Contains(call, "--checksum-sha256 ") {
					t.Errorf("an upload without If-None-Match and its checksum: %s", call)
				}
			}
		}
		return count
	}
	if result := upload("--check"); result.exitCode != 0 || countPuts() != 0 {
		t.Fatalf("a check uploaded or failed: %+v", result)
	}
	if result := upload(); result.exitCode != 0 || countPuts() != 2 {
		t.Fatalf("the first upload: %+v", result)
	}
	if result := upload(); result.exitCode != 0 || countPuts() != 2 {
		t.Fatalf("an upload of bytes already there wrote again: %+v", result)
	}
	copyTestContent(t, object, "b3RoZXI=\n")
	if result := upload(); result.exitCode == 0 || !strings.Contains(result.stderr, "never overwritten") || countPuts() != 2 {
		t.Fatalf("an upload over other bytes: %+v", result)
	}
	other := filepath.Join(t.TempDir(), "other.json")
	copyTestContent(t, other, "{\"Resources\": {}}\n")
	result := runCloudScript(t, environment, "aws-template-upload.zsh", urTestVersion, pipeline.manifest, other, pipeline.deviceTemplate)
	if result.exitCode == 0 || countPuts() != 2 {
		t.Fatalf("a template the manifest does not name was uploaded: %+v", result)
	}
}

// measure.zsh runs only the archive its lock pins and records only a 48-byte measurement per shape.
func TestCloudImageMeasureRunsOnlyThePinnedTool(t *testing.T) {
	cloud := newFakeCloud(t)
	archive, lock := fakeMeasureTool(t)
	directory := t.TempDir()
	firmware := filepath.Join(directory, "ovmf.fd")
	copyTestContent(t, firmware, "firmware\n")
	shapes := filepath.Join(directory, "shapes.txt")
	copyTestContent(t, shapes, "# two\nm6a.large 2\nc6a.12xlarge 48\n")
	output := filepath.Join(directory, "measurements.tsv")
	measure := func(extra ...string) cloudScriptResult {
		return runCloudScript(t, cloud.environment(extra...), "measure.zsh", firmware, shapes, output)
	}
	result := measure("UR_SEV_SNP_MEASURE_ARCHIVE="+archive, "UR_SEV_SNP_MEASURE_LOCK="+lock)
	if result.exitCode != 0 {
		t.Fatalf("measure: %+v", result)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	firmwareSum := sha256.Sum256([]byte("firmware\n"))
	archiveData, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	archiveSum := sha256.Sum256(archiveData)
	tool := "sev-snp-measure " + cloudTestToolVersion + " sha256:" + hex.EncodeToString(archiveSum[:])
	want := "m6a.large\t2\t" + fakeMeasurement([]byte("firmware\n"), "2") + "\t" + hex.EncodeToString(firmwareSum[:]) + "\t" + tool + "\n" +
		"c6a.12xlarge\t48\t" + fakeMeasurement([]byte("firmware\n"), "48") + "\t" + hex.EncodeToString(firmwareSum[:]) + "\t" + tool + "\n"
	if string(data) != want {
		t.Errorf("measurements:\n%s\nwant:\n%s", data, want)
	}

	otherLock := filepath.Join(directory, "other.lock")
	copyTestContent(t, otherLock, "version="+cloudTestToolVersion+"\nsha256="+strings.Repeat("0", 64)+"\n")
	for _, test := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"no lock", []string{"UR_SEV_SNP_MEASURE_ARCHIVE=" + archive, "UR_SEV_SNP_MEASURE_LOCK=" + filepath.Join(directory, "absent.lock")}, "owner pins"},
		{"another archive", []string{"UR_SEV_SNP_MEASURE_ARCHIVE=" + archive, "UR_SEV_SNP_MEASURE_LOCK=" + otherLock}, "not the archive"},
		{"no archive", []string{"UR_SEV_SNP_MEASURE_LOCK=" + lock}, "UR_SEV_SNP_MEASURE_ARCHIVE"},
		{"prose instead of a measurement", []string{"UR_SEV_SNP_MEASURE_ARCHIVE=" + archive, "UR_SEV_SNP_MEASURE_LOCK=" + lock, "FAKE_MEASURE_JUNK=1"}, "no 48-byte measurement"},
	} {
		os.Remove(output)
		result := measure(test.extra...)
		if result.exitCode == 0 || !strings.Contains(result.stderr, test.want) {
			t.Errorf("%s: %+v, want a refusal naming %q", test.name, result, test.want)
		}
		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Errorf("%s: a refused measurement left %s", test.name, output)
		}
	}
	if _, err := os.Stat(filepath.Join(rolloutRoot(t), "..", "cloud", "sev-snp-measure.lock")); !os.IsNotExist(err) {
		t.Error("a sev-snp-measure lock is committed: only the owner writes one, after reviewing the tool")
	}
}

// The ur region of run.sh, with the release's sidecar checkout, UR_CLOUD_IMAGES the pipeline's output and the
// real cloud/release-check.zsh over the real manifest tool. go records ursums' -also names.
func runCloudUrRegion(t *testing.T, sidecar string, images string, cloud *fakeCloud) componentResult {
	t.Helper()
	cloudScripts, err := filepath.Abs(filepath.Join(rolloutRoot(t), "..", "cloud"))
	if err != nil {
		t.Fatal(err)
	}
	setup := `unfunction git
rm -r "$BUILD_HOME/sidecar" "$BUILD_HOME/cloud"
ln -s "` + sidecar + `" "$BUILD_HOME/sidecar"
ln -s "` + cloudScripts + `" "$BUILD_HOME/cloud"
UR_CLOUD_IMAGES="` + images + `"
export UR_CLOUD_MANIFEST="` + cloud.manifest + `" UR_CLOUD_GCPMEASURE="` + filepath.Join(cloud.bin, "gcpmeasure") + `"
`
	return runUrRegion(t, setup)
}

// Where the own cloud's files are in the release's sidecar checkout: run.sh's go_mod_fork has moved the root module
// into its version directory by then.
const (
	cloudTestSourceFolder   = "v2026"
	cloudTestTemplateSource = cloudTestSourceFolder + "/cloud_aws_stack.json"
)

// A sidecar checkout whose one commit holds template as cloud_aws_stack.json, the device template and the
// release's values, and that commit.
func newCloudTestSidecar(t *testing.T, template string) (string, string) {
	t.Helper()
	sidecar := t.TempDir()
	copyTestContent(t, filepath.Join(sidecar, cloudTestTemplateSource), template)
	copyTestContent(t, filepath.Join(sidecar, cloudTestSourceFolder, "cloud_aws_device.json"), cloudTestDeviceTemplate)
	copyTestContent(t, filepath.Join(sidecar, cloudTestSourceFolder, "cloud_release_values.json"), cloudTestValues)
	copyTestContent(t, filepath.Join(sidecar, cloudTestSourceFolder, "infer_manifest.json"), "{}\n")
	for _, arguments := range [][]string{{"init", "-q", "-b", "sidecar"}, {"add", "-A"}, {"commit", "-q", "-m", "Release"}} {
		command := exec.Command("git", append([]string{"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, arguments...)...)
		command.Dir = sidecar
		command.Env = branchesGitEnvironment()
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", arguments, err, output)
		}
	}
	output, err := exec.Command("git", "-C", sidecar, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return sidecar, strings.TrimSpace(string(output))
}

// run.sh checks the pipeline's four files against the release and adds them to the sums, then uploads them
// after the sums are made.
func TestCloudImageRunAddsItsFilesToTheSums(t *testing.T) {
	sidecar, commit := newCloudTestSidecar(t, cloudTestTemplate)
	pipeline := runCloudPipeline(t, "0.0.0-123", commit, filepath.Join(sidecar, cloudTestTemplateSource))
	result := runCloudUrRegion(t, sidecar, filepath.Dir(pipeline.manifest), pipeline.cloud)
	if result.exitCode != 0 {
		t.Fatalf("the ur region failed: %+v", result)
	}
	sums := strings.Index(result.events, "sums\n")
	if sums < 0 {
		t.Fatalf("no sums were made: %+v", result)
	}
	after := result.events[sums:]
	for _, name := range cloudReleaseNames("0.0.0-123") {
		for _, step := range []string{"also:" + name, "asset:" + name} {
			if stepCount(after, step) != 1 {
				t.Errorf("expected one %s after the checksum step: %+v", step, result)
			}
		}
		if strings.Index(after, "asset:"+name+"\n") > strings.Index(after, "asset:SHA256SUMS\n") {
			t.Errorf("%s must be uploaded before the sums: %+v", name, result)
		}
	}
}

// A manifest of another sidecar commit, a release template filled from another source than the commit's,
// a missing release template, or a release commit without the template source stops the release before
// its sums.
func TestCloudImageRunRefusesAManifestNotOfThisRelease(t *testing.T) {
	sidecar, commit := newCloudTestSidecar(t, cloudTestTemplate)
	refused := func(name string, pipeline *cloudPipeline) {
		t.Helper()
		result := runCloudUrRegion(t, sidecar, filepath.Dir(pipeline.manifest), pipeline.cloud)
		if result.exitCode == 0 || stepCount(result.events, "sums") != 0 {
			t.Errorf("%s reached the sums: %+v", name, result)
		}
	}
	refused("a manifest of another commit", runCloudPipeline(t, "0.0.0-123", strings.Repeat("b", 40), filepath.Join(sidecar, cloudTestTemplateSource)))

	changed := filepath.Join(t.TempDir(), "cloud_aws_stack.json")
	copyTestContent(t, changed, strings.Replace(cloudTestTemplate, "AWS::EC2::VPC", "AWS::EC2::Subnet", 1))
	refused("a template filled from another source", runCloudPipeline(t, "0.0.0-123", commit, changed))

	missing := runCloudPipeline(t, "0.0.0-123", commit, filepath.Join(sidecar, cloudTestTemplateSource))
	if err := os.Remove(missing.template); err != nil {
		t.Fatal(err)
	}
	refused("a release without its filled template", missing)

	for name, change := range map[string]func(pipeline *cloudPipeline){
		"no folder":                          func(pipeline *cloudPipeline) { pipeline.manifest = "/ur-cloud-images.json" },
		"a release without its measurements": func(pipeline *cloudPipeline) { os.Remove(pipeline.measurements) },
		"measurements of another image": func(pipeline *cloudPipeline) {
			copyTestContent(t, pipeline.measurements, "measured "+strings.Repeat("0", 64)+" 0.0.0-123 "+commit+"\n")
		},
		"another template for devices": func(pipeline *cloudPipeline) { copyTestContent(t, pipeline.deviceTemplate, "{}\n") },
	} {
		pipeline := runCloudPipeline(t, "0.0.0-123", commit, filepath.Join(sidecar, cloudTestTemplateSource))
		change(pipeline)
		refused(name, pipeline)
	}
	values := filepath.Join(sidecar, cloudTestSourceFolder, "cloud_release_values.json")
	copyTestContent(t, values, strings.Replace(cloudTestValues, cloudTestProject, "another-project", 1))
	refused("apps that look for the images in another project", runCloudPipeline(t, "0.0.0-123", commit, filepath.Join(sidecar, cloudTestTemplateSource)))
	copyTestContent(t, values, cloudTestValues)

	ours := runCloudPipeline(t, "0.0.0-123", commit, filepath.Join(sidecar, cloudTestTemplateSource))
	if err := os.Remove(filepath.Join(sidecar, cloudTestTemplateSource)); err != nil {
		t.Fatal(err)
	}
	refused("a release commit without its template source", ours)
}

// The shapes measured are AWS's shared-tenancy SEV-SNP sizes that DESIGN-COMPUTE.md §11.3 lists, the
// wizard's three among them, each with its vCPU count.
func TestCloudImageShapesCoverTheWizard(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "..", "cloud", "aws-enclave-shapes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	largest := map[string]int{"m6a": 32, "c6a": 64, "r6a": 16}
	shapes := map[string]int{}
	size := regexp.MustCompile(`^(m6a|c6a|r6a)\.([0-9]*)(x?large)$`)
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		match := size.FindStringSubmatch(fields[0])
		if len(fields) != 2 || match == nil {
			t.Fatalf("%q is not an offered SEV-SNP shape", line)
		}
		vcpus, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatal(err)
		}
		want := 2
		if match[3] == "xlarge" {
			multiple := 1
			if match[2] != "" {
				multiple, _ = strconv.Atoi(match[2])
			}
			want = 4 * multiple
		}
		if vcpus != want || vcpus > largest[match[1]] {
			t.Errorf("%s: %d vCPUs, want %d and at most %s's %d", fields[0], vcpus, want, match[1], largest[match[1]])
		}
		shapes[fields[0]] = vcpus
	}
	for _, shape := range []string{"m6a.large", "m6a.xlarge", "m6a.2xlarge"} {
		if _, found := shapes[shape]; !found {
			t.Errorf("the wizard's %s is not measured", shape)
		}
	}
	if len(shapes) != 16 {
		t.Errorf("%d shapes, want the 16 sizes §11.3 lists", len(shapes))
	}
}

// The manifest tool builds with the release host's Go, as the controller's other modules do.
func TestCloudImageManifestModuleUsesTheReleaseGo(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "..", "cloud", "manifest", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	run, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	release := regexp.MustCompile(`"\$\(go version\)" != "go version go([0-9.]+) "\*`).FindSubmatch(run)
	module := regexp.MustCompile(`(?m)^go ([0-9.]+)$`).FindAllSubmatch(data, -1)
	if release == nil || len(module) != 1 || string(module[0][1]) != string(release[1]) {
		t.Errorf("cloud/manifest's go line %q differs from the release host's %q", module, release)
	}
	if bytes.Contains(data, []byte("require")) {
		t.Error("the manifest tool must need nothing beyond the standard library")
	}
}

// The indexer recipe: Debian 13 from the enclave recipe's snapshot, ur daemon as an unprivileged user on
// loopback with its state on the data disk, no console login, SSH or cloud-init, and two builds compared
// before the image is installed.
func TestCloudImageIndexerDefinitionLint(t *testing.T) {
	indexer := filepath.Join(rolloutRoot(t), "..", "cloud", "indexer")
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(indexer, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	requires := func(file string, content string, fields ...string) {
		t.Helper()
		for _, field := range fields {
			if !strings.Contains(content, field) {
				t.Errorf("%s needs %q", file, field)
			}
		}
	}
	snapshot := read("snapshot.conf")
	if sidecar := siblingSidecar(t); sidecar != "" {
		enclave, err := os.ReadFile(filepath.Join(sidecar, "enclave", "image", "snapshot.conf"))
		if err != nil {
			t.Fatal(err)
		}
		if snapshot != string(enclave) {
			t.Error("the indexer's snapshot differs from the enclave recipe's")
		}
	}
	requires("snapshot.conf", snapshot, "Mirror=https://snapshot.debian.org/archive/debian/", "RepositoryKeyCheck=yes", "Environment=SOURCE_DATE_EPOCH=")
	config := read("mkosi.conf")
	requires("mkosi.conf", config, "Distribution=debian", "Release=trixie", "Bootable=yes", "Bootloader=uki", "WithRecommends=no", "systemd.getty_auto=0")
	if strings.Contains(config, "Packages=") || strings.Contains(config, "Mirror=") {
		t.Error("mkosi.conf bypasses the package lock or snapshot")
	}
	packages := strings.Fields(read("packages"))
	for _, forbidden := range []string{"openssh-server", "dropbear", "cloud-init", "google-guest-agent", "amazon-ssm-agent", "qemu-guest-agent"} {
		for _, name := range packages {
			if name == forbidden {
				t.Errorf("the indexer installs %s", name)
			}
		}
	}
	daemon := read("ur-daemon@.service")
	requires("ur-daemon@.service", daemon, "ExecStart=/usr/bin/ur daemon --unit --listen 127.0.0.1 --cloud-boot=%i\n",
		"User=ur\n", "Requires=ur-data-format@%i.service var-lib-ur.mount", "NoNewPrivileges=yes", "ProtectSystem=strict",
		"ReadWritePaths=/var/lib/ur", "WantedBy=multi-user.target")
	if strings.Contains(daemon, "Environment=") || strings.Contains(daemon, "EnvironmentFile=") {
		t.Error("ur daemon must take nothing from its environment: cloud-boot enrolls from the metadata alone")
	}
	requires("var-lib-ur.mount", read("var-lib-ur.mount"), "What=/dev/disk/by-label/ur-data", "Where=/var/lib/ur", "Options=nodev,nosuid,noexec")
	requires("ur-data-format@.service", read("ur-data-format@.service"), "ConditionPathExists=!/dev/disk/by-label/ur-data", "Before=var-lib-ur.mount", "ExecStart=/usr/lib/ur/ur-data-format %i")
	format := read("ur-data-format")
	requires("ur-data-format", format, `test "$status" -eq 2 || continue`, "more than one blank data disk", `test "$disk" != "$root_disk" || continue`,
		"mkfs.ext4 -q -L ur-data", "Amazon Elastic Block Store", "nvme_card-pd", "PersistentDisk")
	finalize := read("mkosi.finalize")
	requires("mkosi.finalize", finalize, "cmp -s", "dpkg-query", "getty@.service", "serial-getty@.service", "console-getty.service",
		"ssh.socket", "cloud-init.service", "systemd-getty-generator", "systemd-ssh-generator", `"ur-daemon@$cloud.service"`, "usr/lib/systemd/system/*.socket")
	script := read("build.sh")
	requires("build.sh", script, "sha256sum --check --strict artifacts.sha256", "sort -cu", "openssh-server|dropbear", "Environment=UR_CLOUD=%s",
		`printf 'ur-indexer %s %s\n' "$version" "$cloud" > "$extra/etc/ur/image"`,
		`"$recipe/snapshot.conf"`, "build first", "build second")
	compare := strings.Index(script, `cmp -s "$work/first/ur-indexer.raw" "$work/second/ur-indexer.raw"`)
	install := strings.Index(script, `mv -fT -- "$publish" "$output/ur-indexer-$cloud.raw"`)
	if compare < 0 || install < compare {
		t.Error("the two indexer builds must be compared before the image is installed")
	}
	requires("timesyncd-gcp.conf", read("timesyncd-gcp.conf"), "NTP=169.254.169.254")
	requires("timesyncd-aws.conf", read("timesyncd-aws.conf"), "NTP=169.254.169.123")
	for _, arguments := range [][]string{{"/in", "/out", "1", "azure"}, {"/in", "/out", "1"}} {
		command := exec.Command("sh", append([]string{filepath.Join(indexer, "build.sh")}, arguments...)...)
		var exitError *exec.ExitError
		if output, err := command.CombinedOutput(); !errors.As(err, &exitError) || exitError.ExitCode() != 2 {
			t.Errorf("build.sh %v: %v, want usage refusal 2\n%s", arguments, err, output)
		}
	}
}

// build/enclave/build.sh builds AWS's Ubuntu variant on request and runs the Debian recipe as before.
func TestCloudImageEnclaveDoubleBuildTakesTheDistribution(t *testing.T) {
	path := filepath.Join(rolloutRoot(t), "..", "enclave", "build.sh")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	for _, field := range []string{`case "${7:-debian}" in`, `"${TMPDIR:-/tmp}" "${7:-debian}"`, `if distribution != "debian" or launch:`, "arguments.append(distribution)",
		`build(work / "first", seed, expected, version, distribution, launch)`, `build(work / "second", seed, expected, version, distribution, launch)`} {
		if !strings.Contains(script, field) {
			t.Errorf("build/enclave/build.sh needs %q", field)
		}
	}
	tools := t.TempDir()
	command := exec.Command("sh", path, "/repo", strings.Repeat("a", 40), "/in", "/out", "1", tools, "fedora")
	var exitError *exec.ExitError
	if output, err := command.CombinedOutput(); !errors.As(err, &exitError) || exitError.ExitCode() != 2 || !strings.Contains(string(output), "debian or ubuntu") {
		t.Errorf("an unknown distribution: %v\n%s", err, output)
	}
}

// The release template from sidecar's own cloud_aws_stack.json, the one the apps embed (cloud-aws). write
// fills its image mapping alone, a row for each region the release publishes AMIs in, naming each role's
// AMI there, and the template fits the release: its rules keep enclave stacks to the regions with the
// enclave AMI, its launch template reads only roles the mapping holds, and every machine type it allows is
// one aws-enclave-shapes.txt measures. run.sh takes the release from a sidecar commit holding that template.
func TestCloudImageReleaseTemplateIsSidecarsWithItsAmis(t *testing.T) {
	sidecar := siblingSidecar(t)
	if sidecar == "" {
		t.Skip("no sidecar checkout beside build to read cloud_aws_stack.json from")
	}
	source, err := os.ReadFile(filepath.Join(sidecar, "cloud_aws_stack.json"))
	if err != nil {
		t.Fatal(err)
	}
	checkout, commit := newCloudTestSidecar(t, string(source))
	pipeline := runCloudPipeline(t, "0.0.0-123", commit, filepath.Join(checkout, cloudTestTemplateSource))
	filled, err := os.ReadFile(pipeline.template)
	if err != nil {
		t.Fatal(err)
	}
	decode := func(data []byte) map[string]any {
		t.Helper()
		var template map[string]any
		if err := json.Unmarshal(data, &template); err != nil {
			t.Fatal(err)
		}
		return template
	}
	sourceTemplate, filledTemplate := decode(source), decode(filled)
	member := func(value any, names ...string) any {
		for _, name := range names {
			object, _ := value.(map[string]any)
			value = object[name]
		}
		return value
	}

	// The mapping: what manifest rows aws lists, per region and role, and the placeholder elsewhere.
	rows, err := exec.Command(pipeline.cloud.manifest, "rows", "-version", "0.0.0-123", pipeline.manifest, "aws").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{}
	enclaveRegions := []string{}
	for _, row := range strings.Split(strings.TrimSuffix(string(rows), "\n"), "\n") {
		fields := strings.Split(row, "\t")
		if len(fields) != 4 {
			t.Fatalf("rows aws: %q", row)
		}
		if want[fields[2]] == nil {
			want[fields[2]] = map[string]any{"enclave": "unpublished", "indexer": "unpublished"}
		}
		want[fields[2]].(map[string]any)[fields[0]] = fields[3]
		if fields[0] == "enclave" {
			enclaveRegions = append(enclaveRegions, fields[2])
		}
	}
	if mapping := member(filledTemplate, "Mappings", "Images"); !reflect.DeepEqual(mapping, want) {
		t.Errorf("the release template maps %v, want %v", mapping, want)
	}
	delete(member(sourceTemplate, "Mappings").(map[string]any), "Images")
	delete(member(filledTemplate, "Mappings").(map[string]any), "Images")
	if !reflect.DeepEqual(sourceTemplate, filledTemplate) {
		t.Error("the release template differs from sidecar's beyond its image mapping")
	}

	// The template's rules: an enclave stack only where AWS offers SEV-SNP, which is where the enclave AMI is.
	allowed := []string{}
	for _, assertion := range member(sourceTemplate, "Rules", "Enclaves", "Assertions").([]any) {
		if contains, found := member(assertion, "Assert", "Fn::Contains").([]any); found && len(contains) == 2 {
			regions, _ := contains[0].([]any)
			for _, region := range regions {
				name, _ := region.(string)
				allowed = append(allowed, name)
			}
		}
	}
	slices.Sort(allowed)
	slices.Sort(enclaveRegions)
	if len(allowed) == 0 || !slices.Equal(allowed, enclaveRegions) {
		t.Errorf("the template allows enclave stacks in %v, the release's enclave AMIs are in %v", allowed, enclaveRegions)
	}

	// The launch template reads the mapping for the two roles alone.
	roles := map[string]bool{}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if find, found := value["Fn::FindInMap"].([]any); found && len(find) == 3 && find[0] == "Images" {
				role, _ := find[2].(string)
				roles[role] = true
			}
			for _, each := range value {
				walk(each)
			}
		case []any:
			for _, each := range value {
				walk(each)
			}
		}
	}
	walk(sourceTemplate["Resources"])
	if !reflect.DeepEqual(roles, map[string]bool{"enclave": true, "indexer": true}) {
		t.Errorf("the template reads image roles %v from the mapping, want enclave and indexer", roles)
	}

	// Every machine type a stack may be created as is measured for the enclave.
	shapes, err := os.ReadFile(filepath.Join(rolloutRoot(t), "..", "cloud", "aws-enclave-shapes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	instanceTypes, _ := member(sourceTemplate, "Parameters", "InstanceType", "AllowedValues").([]any)
	if len(instanceTypes) == 0 {
		t.Error("the template allows no machine type")
	}
	for _, instanceType := range instanceTypes {
		name, _ := instanceType.(string)
		if name == "" || !regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(name)+` [0-9]+$`).Match(shapes) {
			t.Errorf("the template allows %v, which aws-enclave-shapes.txt does not measure", instanceType)
		}
	}

	result := runCloudUrRegion(t, checkout, filepath.Dir(pipeline.manifest), pipeline.cloud)
	if result.exitCode != 0 || stepCount(result.events, "also:ur-cloud-aws-0.0.0-123.json") != 1 {
		t.Errorf("run.sh refused the release template of sidecar's own source: %+v", result)
	}
}

// The release sidecar's device tests read, testdata/cloud/release/ur-cloud-images.json (cloud-attest's
// reader, cloud_images_release_test.go), is this pipeline's own manifest for fixed inputs: the stand-in
// template, AMIs in the two regions sidecar's AWS offer names, and a measurement for every shape
// aws-enclave-shapes.txt lists. So the device's fixture is the format write produces. After a deliberate
// change to the format or the shapes, UR_CLOUD_IMAGES_WRITE_FIXTURE=1 writes the fixture instead.
func TestCloudImageManifestIsTheDevicesFixture(t *testing.T) {
	sidecar := siblingSidecar(t)
	if sidecar == "" {
		t.Skip("no sidecar checkout beside build to compare the device's fixture with")
	}
	const version = "2026.12.16-1"
	cloud := newFakeCloud(t)
	directory := t.TempDir()
	write := func(name string, content string) string {
		path := filepath.Join(directory, name)
		copyTestContent(t, path, content)
		return path
	}
	arguments := []string{"write", "-version", version, "-sidecar-commit", strings.Repeat("c", 40), "-o", filepath.Join(directory, "out")}
	digests := map[string]string{}
	for _, key := range []string{"enclave/aws", "enclave/gcp", "indexer/aws", "indexer/gcp"} {
		content := "raw disk of " + key + "\n"
		sum := sha256.Sum256([]byte(content))
		digests[key] = hex.EncodeToString(sum[:])
		arguments = append(arguments, "-image", key+"="+write(strings.ReplaceAll(key, "/", "-")+".raw", content))
	}
	gcp := write("gcp.tsv", "enclave\t"+digests["enclave/gcp"]+"\tur-images-test\tur-enclave-2026-12-16-1\tur-enclave\tGVNIC,SEV_SNP_CAPABLE,TDX_CAPABLE,UEFI_COMPATIBLE,VIRTIO_SCSI_MULTIQUEUE\n"+
		"indexer\t"+digests["indexer/gcp"]+"\tur-images-test\tur-indexer-2026-12-16-1\tur-indexer\tGVNIC,UEFI_COMPATIBLE,VIRTIO_SCSI_MULTIQUEUE\n")
	aws := write("aws.tsv", "enclave\t"+digests["enclave/aws"]+"\tus-east-2\tami-0123456789abcdef0\tur-enclave-"+version+"\n"+
		"enclave\t"+digests["enclave/aws"]+"\teu-west-1\tami-0123456789abcdef1\tur-enclave-"+version+"\n"+
		"indexer\t"+digests["indexer/aws"]+"\tus-east-2\tami-0fedcba9876543210\tur-indexer-"+version+"\n"+
		"indexer\t"+digests["indexer/aws"]+"\teu-west-1\tami-0fedcba9876543211\tur-indexer-"+version+"\n")
	shapes := filepath.Join(rolloutRoot(t), "..", "cloud", "aws-enclave-shapes.txt")
	shapeData, err := os.ReadFile(shapes)
	if err != nil {
		t.Fatal(err)
	}
	firmware := []byte("AWS firmware built from its reproducible source\n")
	firmwareSum := sha256.Sum256(firmware)
	measured := strings.Builder{}
	for _, line := range strings.Split(string(shapeData), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.HasPrefix(line, "#") {
			continue
		}
		measured.WriteString(fields[0] + "\t" + fields[1] + "\t" + fakeMeasurement(firmware, fields[1]) + "\t" +
			hex.EncodeToString(firmwareSum[:]) + "\tsev-snp-measure " + cloudTestToolVersion + " sha256:" + strings.Repeat("e", 64) + "\n")
	}
	arguments = append(arguments, "-gcp", gcp, "-aws", aws, "-measurements", write("measurements.tsv", measured.String()),
		"-aws-enclave-shapes", shapes, "-aws-indexer-regions", "us-east-2,eu-west-1",
		"-template-source", write("cloud_aws_stack.json", cloudTestTemplate),
		"-template-bucket", cloudTestTemplateBucket, "-template-region", cloudTestTemplateRegion)
	if output, err := exec.Command(cloud.manifest, arguments...).CombinedOutput(); err != nil {
		t.Fatalf("manifest write: %v\n%s", err, output)
	}
	written, err := os.ReadFile(filepath.Join(directory, "out", "ur-cloud-images.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(sidecar, "testdata", "cloud", "release", "ur-cloud-images.json")
	if os.Getenv("UR_CLOUD_IMAGES_WRITE_FIXTURE") == "1" {
		copyTestContent(t, fixture, string(written))
		t.Logf("wrote %s", fixture)
		return
	}
	held, err := os.ReadFile(fixture)
	if err != nil || !bytes.Equal(held, written) {
		t.Errorf("sidecar's %s is not what manifest write produces now (%v); after a deliberate format change, rerun with UR_CLOUD_IMAGES_WRITE_FIXTURE=1", fixture, err)
	}
}
