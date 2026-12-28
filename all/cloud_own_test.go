// SPDX-License-Identifier: MPL-2.0

// The own cloud's parts of a release that cloud_image_contract_test.go's pipeline doesn't run: the check before the
// build (cloud/release-check.zsh source), the recorded boots at Google (cloud/record-boot.zsh) and the proof on a real
// account (cloud/prove-own-cloud.zsh), each against stand-ins of the clouds. What matters in the last two is money: a
// machine that they start is deleted however they end, and what is left is said.

package allbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// A tool of build/cloud, built.
func buildCloudTool(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	build := exec.Command("go", "build", "-o", path, ".")
	build.Dir = filepath.Join(rolloutRoot(t), "..", "cloud", name)
	build.Env = environmentWith("GOWORK=off", "GOTOOLCHAIN=local", cloudTestGoFlags(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, output)
	}
	return path
}

// A source without one of its values, or with prices older than 35 days, is a test version.
func TestCloudOwnSourceIsARelease(t *testing.T) {
	environment := environmentWith("UR_CLOUD_MANIFEST="+buildCloudTool(t, "manifest"), "UR_CLOUD_AWSPRICES="+buildCloudTool(t, "awsprices"))
	prices := func(age time.Duration) string {
		return `{"format": 1, "date": "` + time.Now().UTC().Add(-age).Format(time.DateOnly) + `", "source": "synthetic", "vm_nano_usd_per_hour": {"us-east-2": {"m6a.large": 1}},` +
			` "disk_gib_nano_usd_per_hour": {}, "address_nano_usd_per_hour": {}}`
	}
	const day = 24 * time.Hour
	for _, test := range []struct{ name, values, prices, want string }{
		{"a release", cloudTestValues, prices(34 * day), ""},
		{"no client id", strings.Replace(cloudTestValues, "123456789012-synthetic.apps.googleusercontent.com", "", 1), prices(0), "[google_client_id]"},
		{"no bucket", strings.Replace(cloudTestValues, cloudTestTemplateBucket, "", 1), prices(0), "[aws_template_bucket]"},
		{"old prices", cloudTestValues, prices(37 * day), "older than 35 days"},
	} {
		sidecar := t.TempDir()
		copyTestContent(t, filepath.Join(sidecar, "cloud_release_values.json"), test.values)
		copyTestContent(t, filepath.Join(sidecar, "cloud_aws_prices.json"), test.prices)
		result := runCloudScript(t, environment, "release-check.zsh", "source", sidecar)
		if (result.exitCode == 0) != (test.want == "") || !strings.Contains(result.stderr, test.want) {
			t.Errorf("%s: %+v", test.name, result)
		}
	}
}

// The machine types measured at Google are the ones that sidecar's apps offer there for a sealed computer.
func TestCloudOwnGoogleShapesAreTheOffer(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "..", "cloud", "gcp-enclave-shapes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	measured := []string{}
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			measured = append(measured, strings.Fields(line)[0])
		}
	}
	sidecar := siblingSidecar(t)
	if sidecar == "" {
		t.Skip("no sidecar checkout beside build to read the offer from")
	}
	source, err := os.ReadFile(filepath.Join(sidecar, "cloud_settings.go"))
	if err != nil {
		t.Fatal(err)
	}
	offered := []string{}
	for _, match := range regexp.MustCompile(`"((?:n2d|c3|c4)-[a-z]+-[0-9]+)"`).FindAllStringSubmatch(string(source), -1) {
		if !slices.Contains(offered, match[1]) {
			offered = append(offered, match[1])
		}
	}
	slices.Sort(offered)
	slices.Sort(measured)
	if len(offered) == 0 || !slices.Equal(offered, measured) {
		t.Errorf("sidecar offers %v at Google, and gcp-enclave-shapes.txt measures %v", offered, measured)
	}
}

// The stand-in for gcloud, curl and ur-enclave-record while boots are recorded. A machine is a file under $state/vms.
// FAKE_BOOT: evidence (default), silent, refused (Google makes no machine) or stuck (a machine that can't be deleted).
const fakeRecordScript = `#!/usr/bin/env zsh
emulate -R zsh
state=$FAKE_CLOUD
print -r -- "${0:t} ${(j: :)argv}" >> "$state/log"
mkdir -p "$state/vms"
case "${0:t} $1 $2 $3" in
"gcloud compute images describe") print ur-enclave ;;
"gcloud auth print-access-token "*) print synthetic-token ;;
"gcloud compute instances get-serial-port-output") [[ "$FAKE_BOOT" == silent ]] && print "Linux version" || print "evidence" ;;
"gcloud compute instances delete") [[ "$FAKE_BOOT" == stuck ]] && exit 1; rm "$state/vms/$4" ;;
"gcloud compute instances list")
    for vm in "$state"/vms/*(N); do print -r -- "${vm:t}"; done ;;
"gcloud compute disks list") ;;
"curl "*)
    config=$(cat "$argv[$(( ${argv[(i)--config]} + 1 ))]")
    [[ "$config" == 'header = "Authorization: Bearer synthetic-token"' ]] || exit 3
    body=${argv[(r)@*]#@}
    [[ "$FAKE_BOOT" == refused ]] && { print "quota" > "$argv[$(( ${argv[(i)--output]} + 1 ))]"; exit 22 }
    cp "$body" "$state/vms/$(cat "$body")" ;;
"recorder launch "*) print launch > "$5/ur-bootstrap" ;;
"recorder machine "*) print -r -- "$6" ;;
"recorder read "*) grep -q evidence "$4" || { print -u2 "no whole answer"; exit 1 }; print '{"cloud": "gcp"}' ;;
*) exit 99 ;;
esac
`

// A record-boot run against the stand-ins, in a folder that may hold records already.
func runRecordBoot(t *testing.T, state string, folder string, boot string, arguments ...string) cloudScriptResult {
	t.Helper()
	bin := t.TempDir()
	for _, name := range []string{"gcloud", "curl", "recorder"} {
		writeTestScript(t, filepath.Join(bin, name), fakeRecordScript)
	}
	root := filepath.Join(bin, "roothash")
	copyTestContent(t, root, strings.Repeat("5a", 32)+"\n")
	shapes := filepath.Join(bin, "shapes.txt")
	copyTestContent(t, shapes, "# two\nn2d-standard-2 2 snp\nc3-standard-4 4 tdx\n")
	environment := environmentWith("FAKE_CLOUD="+state, "FAKE_BOOT="+boot, "UR_GCLOUD="+filepath.Join(bin, "gcloud"), "UR_CURL="+filepath.Join(bin, "curl"),
		"UR_ENCLAVE_RECORD="+filepath.Join(bin, "recorder"), "UR_CLOUD_GCP_PROJECT="+cloudTestProject, "UR_RECORD_WAIT_SECONDS=1", "UR_RECORD_POLL_SECONDS=0")
	return runCloudScript(t, environment, "record-boot.zsh", append(arguments, urTestVersion, root, shapes, folder)...)
}

func readCloudLog(t *testing.T, state string) string {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(state, "log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(log)
}

// SNP boots once and TDX twice; each machine is deleted, the sign-in never stands in a command's arguments, and a second
// run starts nothing.
func TestCloudOwnRecordsEachBoot(t *testing.T) {
	state, folder := t.TempDir(), t.TempDir()
	if result := runRecordBoot(t, state, folder, "evidence", "--yes"); result.exitCode != 0 || !strings.Contains(result.stdout, "less than 1 US dollar") {
		t.Fatalf("%+v\n%s", result, readCloudLog(t, state))
	}
	for _, name := range []string{"n2d-standard-2.1.json", "c3-standard-4.1.json", "c3-standard-4.2.json"} {
		if data, err := os.ReadFile(filepath.Join(folder, name)); err != nil || !strings.Contains(string(data), "gcp") {
			t.Errorf("%s: %q %v", name, data, err)
		}
	}
	log := readCloudLog(t, state)
	if strings.Count(log, "\ncurl ") != 3 || strings.Count(log, "instances delete") != 3 || strings.Contains(log, "synthetic-token") || !strings.Contains(log, "--delete-disks all") {
		t.Errorf("three machines, each deleted with its disks, and no token in the arguments:\n%s", log)
	}
	if result := runRecordBoot(t, state, folder, "evidence", "--yes"); result.exitCode != 0 || strings.Count(readCloudLog(t, state), "\ncurl ") != 3 {
		t.Errorf("a finished folder started a machine: %+v", result)
	}
}

// Without a yes nothing starts. A boot that fails leaves no machine and no record, and one that can't be deleted is
// named with the place to delete it.
func TestCloudOwnRecordingLeavesNothing(t *testing.T) {
	for _, test := range []struct {
		boot      string
		arguments []string
		want      string
		left      int
		started   int
	}{
		{"evidence", nil, "nothing was started", 0, 0},
		{"silent", []string{"--yes"}, "wrote no evidence", 0, 1},
		{"refused", []string{"--yes"}, "Google didn't make the machine", 0, 1},
		{"stuck", []string{"--yes"}, "MAY STILL BE THERE AND COST MONEY", 1, 1},
	} {
		state, folder := t.TempDir(), t.TempDir()
		result := runRecordBoot(t, state, folder, test.boot, test.arguments...)
		if result.exitCode != 1 || !strings.Contains(result.stderr, test.want) {
			t.Errorf("%s: %+v", test.boot, result)
		}
		vms, _ := os.ReadDir(filepath.Join(state, "vms"))
		records, _ := filepath.Glob(filepath.Join(folder, "*.json"))
		if started := strings.Count(readCloudLog(t, state), "\ncurl "); len(vms) != test.left || len(records) != 0 || started != test.started {
			t.Errorf("%s: %d machines left, %d records, %d started", test.boot, len(vms), len(records), started)
		}
	}
}

// The stand-in for ur, gcloud and the AWS CLI while the own cloud is proved. $state/vm holds the computer's state.
// FAKE_PROVE: whole (default), refused (ur makes none) or left (the delete leaves the data disk).
const fakeProveScript = `#!/usr/bin/env zsh
emulate -R zsh
state=$FAKE_CLOUD
print -r -- "${0:t} ${(j: :)argv}" >> "$state/log"
vm=$(cat "$state/vm" 2> /dev/null)
id=0197aaaa-bbbb-cccc-dddd-eeeeffff0000
case "${0:t} $1 $2" in
"ur cloud --json")
    other='{"stack_id":"0197aaaa-0000-0000-0000-000000000000","running":true}'
    running=false; [[ "$vm" == RUNNING ]] && running=true
    [[ -n "$vm" ]] && print -r -- "[$other,{\"stack_id\":\"$id\",\"running\":$running,\"record\":{\"resources\":{\"account\":\"synthetic\",\"names\":{\"instance\":\"machine-1\",\"zone\":\"us-central1-a\"}}}}]" || print -r -- "[$other]" ;;
"ur cloud new") [[ "$FAKE_PROVE" == refused ]] && exit 1; print RUNNING > "$state/vm" ;;
"ur cloud stop") [[ "$3" == "$id" ]] && print TERMINATED > "$state/vm" ;;
"ur cloud start") [[ "$3" == "$id" ]] && print RUNNING > "$state/vm" ;;
"ur cloud delete") [[ "$3" == "$id" ]] && : > "$state/vm" ;;
"gcloud compute instances")
    case "$3 $*" in
    describe*confidentialInstanceType*) print SEV_SNP,true,3 ;;
    describe*) print -r -- "$vm" ;;
    esac ;;
"gcloud compute disks") [[ "$FAKE_PROVE" == left ]] && print "compute#disk ur-data" ;;
"gcloud compute "*|"gcloud iam "*) ;;
"aws ec2 describe-instances")
    case "$*" in
    *AmdSevSnp*) print "enabled\t3" ;;
    *--instance-ids*) print -r -- "${${vm/TERMINATED/stopped}/RUNNING/running}" ;;
    esac ;;
"aws ec2 describe-volumes") [[ "$FAKE_PROVE" == left ]] && print vol-1 ;;
"aws "*) ;;
*) exit 99 ;;
esac
exit 0
`

// The seven answers for both clouds, and what a person is told where something is left. Nothing is made without a yes.
func TestCloudOwnProof(t *testing.T) {
	for _, test := range []struct {
		cloud, mode, reply, want string
		answers                  string
	}{
		{"gcp", "whole", "yes\n", "", "made yes sealed yes disks yes stopped yes started yes deleted yes nothing yes"},
		{"aws", "whole", "yes\n", "", "made yes sealed yes disks yes stopped yes started yes deleted yes nothing yes"},
		{"gcp", "left", "yes\n", "compute#disk ur-data", "made yes sealed yes disks yes stopped yes started yes deleted yes nothing no"},
		{"aws", "left", "yes\n", "vol-1", "made yes sealed yes disks yes stopped yes started yes deleted yes nothing no"},
		{"gcp", "refused", "yes\n", "ur made no computer", "made no"},
		{"aws", "whole", "no\n", "nothing was made", ""},
	} {
		state, bin := t.TempDir(), t.TempDir()
		for _, name := range []string{"ur", "gcloud", "aws"} {
			writeTestScript(t, filepath.Join(bin, name), fakeProveScript)
		}
		answers := filepath.Join(state, "answers")
		command := exec.Command("zsh", filepath.Join(rolloutRoot(t), "..", "cloud", "prove-own-cloud.zsh"), test.cloud, answers)
		command.Env = environmentWith("FAKE_CLOUD="+state, "FAKE_PROVE="+test.mode, "UR="+filepath.Join(bin, "ur"), "UR_GCLOUD="+filepath.Join(bin, "gcloud"),
			"UR_AWS="+filepath.Join(bin, "aws"), "UR_PROVE_WAIT_SECONDS=1", "UR_PROVE_POLL_SECONDS=0")
		command.Stdin = strings.NewReader(test.reply)
		output, err := command.CombinedOutput()
		if (err == nil) != (test.want == "") || !strings.Contains(string(output), test.want) || !strings.Contains(string(output), "less than 0.20 US dollars") {
			t.Errorf("%s %s: %v\n%s\n%s", test.cloud, test.mode, err, output, readCloudLog(t, state))
		}
		if test.mode == "left" && !strings.Contains(string(output), "ur cloud delete 0197aaaa-bbbb-cccc-dddd-eeeeffff0000") {
			t.Errorf("%s: the person isn't told how to delete it:\n%s", test.cloud, output)
		}
		written, _ := os.ReadFile(answers)
		if got := strings.Join(strings.Fields(string(written)), " "); got != test.answers {
			t.Errorf("%s %s: %q\n%s", test.cloud, test.mode, got, output)
		}
		if test.reply != "yes\n" && strings.Contains(readCloudLog(t, state), "cloud new") {
			t.Error("a computer was made without a yes")
		}
	}
}
