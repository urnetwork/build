// SPDX-License-Identifier: MPL-2.0

package main

import (
	"bytes"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The files' names and formats, which sidecar's cloud_release_measurements.go reads.
const (
	measurementsName   = "enclave-measurements.json"
	measurementsFormat = 2
	cpuTdx             = "tdx"
	cpuSnp             = "snp"
)

// The bounds a device reads the file with (sidecar's AttestSettings): the certificates' count and size.
const (
	maxCertificateCount     = 8
	maxCertificateByteCount = 16 << 10
	maxFileByteCount        = 1 << 20
)

// enclave-measurements.json, format 2: what Google's enclave image of a release measures to on each machine type.
type measurements struct {
	Format        int              `json:"format"`
	Version       string           `json:"version"`
	SidecarCommit string           `json:"sidecar_commit"`
	Gcp           *gcpMeasurements `json:"gcp"`
}

type gcpMeasurements struct {
	ImageSha256       string `json:"image_sha256"`
	PayloadRootSha256 string `json:"payload_root_sha256"`
	// Google's certificates, DER, under which it signs its endorsements and its machines' attestation keys.
	Certificates [][]byte      `json:"certificates"`
	Machines     []*gcpMachine `json:"machines"`
}

type gcpMachine struct {
	MachineType string              `json:"machine_type"`
	Vcpus       uint32              `json:"vcpus"`
	Cpu         string              `json:"cpu"`
	Rtmr0       string              `json:"rtmr0,omitempty"`
	Rtmr1       string              `json:"rtmr1,omitempty"`
	Rtmr2       string              `json:"rtmr2,omitempty"`
	Rtmr3       string              `json:"rtmr3,omitempty"`
	Replayed    []*replayedRegister `json:"replayed,omitempty"`
}

type replayedRegister struct {
	Register string   `json:"register"`
	Events   []string `json:"events"`
}

// One recorded boot, as sidecar's ur-enclave-record prints it.
type recordedBoot struct {
	Cloud        string            `json:"cloud"`
	Cpu          string            `json:"cpu"`
	Firmware     string            `json:"firmware"`
	Rtmrs        []string          `json:"rtmrs,omitempty"`
	Pcrs         map[string]string `json:"pcrs,omitempty"`
	Certificates [][]byte          `json:"certificates,omitempty"`
}

// One line of gcp-enclave-shapes.txt.
type shape struct {
	machineType string
	vcpus       uint32
	cpu         string
}

var (
	versionPattern  = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$`)
	commitPattern   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sha384Pattern   = regexp.MustCompile(`^[0-9a-f]{96}$`)
	machinePattern  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)+$`)
	registerPattern = regexp.MustCompile(`^pcr([0-9]|1[0-9]|2[0-3])$`)
)

// Google's extension with the project, zone and name of the machine whose attestation key a certificate is.
var gceInstanceExtension = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 11129, 2, 1, 21}

func readBounded(path string, maxByteCount int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxByteCount+1))
	if err == nil && maxByteCount < int64(len(data)) {
		err = fmt.Errorf("%s is past %d KiB", path, maxByteCount>>10)
	}
	return data, err
}

// Decodes one JSON document with no unknown field and nothing after it.
func decodeStrict(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("bytes follow it")
	}
	return nil
}

func encodeDocument(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	return append(data, '\n'), err
}

func readShapes(path string) ([]*shape, error) {
	data, err := readBounded(path, maxFileByteCount)
	if err != nil {
		return nil, err
	}
	shapes := []*shape{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || !machinePattern.MatchString(fields[0]) || fields[2] != cpuTdx && fields[2] != cpuSnp ||
			slices.ContainsFunc(shapes, func(known *shape) bool { return known.machineType == fields[0] }) {
			return nil, fmt.Errorf("%s: %q is not a machine type, its vCPUs and tdx or snp, once", path, line)
		}
		vcpus, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil || vcpus == 0 {
			return nil, fmt.Errorf("%s: %q names no count of vCPUs", path, line)
		}
		shapes = append(shapes, &shape{machineType: fields[0], vcpus: uint32(vcpus), cpu: fields[2]})
	}
	if len(shapes) == 0 {
		return nil, fmt.Errorf("%s names no machine type", path)
	}
	return shapes, nil
}

// The boots of a machine type: every <machine type>.<n>.json in folder.
func readBoots(folder string, machineType string) ([]*recordedBoot, error) {
	paths, err := filepath.Glob(filepath.Join(folder, machineType+".*.json"))
	if err != nil {
		return nil, err
	}
	boots := []*recordedBoot{}
	for _, path := range paths {
		data, err := readBounded(path, maxFileByteCount)
		if err != nil {
			return nil, err
		}
		boot := &recordedBoot{}
		if err := decodeStrict(data, boot); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if boot.Cloud != "gcp" {
			return nil, fmt.Errorf("%s was recorded at %q", path, boot.Cloud)
		}
		boots = append(boots, boot)
	}
	return boots, nil
}

// Google's certificates of a folder's .pem, .crt, .cer and .der files, each once, in the order of their bytes.
func readCertificates(folder string) ([][]byte, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	certificates := [][]byte{}
	for _, entry := range entries {
		if !slices.Contains([]string{".pem", ".crt", ".cer", ".der"}, filepath.Ext(entry.Name())) {
			continue
		}
		data, err := readBounded(filepath.Join(folder, entry.Name()), maxFileByteCount)
		if err != nil {
			return nil, err
		}
		ders := [][]byte{}
		for rest := data; ; {
			var block *pem.Block
			if block, rest = pem.Decode(rest); block == nil {
				break
			}
			if block.Type != "CERTIFICATE" {
				return nil, fmt.Errorf("%s holds a %s", entry.Name(), block.Type)
			}
			ders = append(ders, block.Bytes)
		}
		if len(ders) == 0 {
			ders = append(ders, data)
		}
		for _, der := range ders {
			certificate, err := x509.ParseCertificate(der)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", entry.Name(), err)
			}
			if slices.ContainsFunc(certificate.Extensions, func(extension pkix.Extension) bool { return extension.Id.Equal(gceInstanceExtension) }) {
				// a machine's own certificate names somebody's project; only what Google signs with goes into a release
				return nil, fmt.Errorf("%s is one machine's own certificate", entry.Name())
			}
			certificates = append(certificates, der)
		}
	}
	slices.SortFunc(certificates, bytes.Compare)
	return slices.CompactFunc(certificates, bytes.Equal), nil
}

// A machine type's row. A TD needs two boots that agree on RTMR0, since nothing but the machine shows it; every other
// register follows from the image.
func machineRow(image *bootImage, shape *shape, boots []*recordedBoot) (*gcpMachine, error) {
	wantCount := 1
	if shape.cpu == cpuTdx {
		wantCount = 2
	}
	if len(boots) < wantCount {
		return nil, fmt.Errorf("%s: %d recorded boots, want %d (record-boot.zsh)", shape.machineType, len(boots), wantCount)
	}
	row := &gcpMachine{MachineType: shape.machineType, Vcpus: shape.vcpus, Cpu: shape.cpu}
	for _, boot := range boots {
		if boot.Cpu != shape.cpu {
			return nil, fmt.Errorf("%s: a boot shows %q, want %s", shape.machineType, boot.Cpu, shape.cpu)
		}
		if shape.cpu == cpuSnp {
			replayed, err := image.pcrs(boot.Pcrs)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", shape.machineType, err)
			}
			row.Replayed = replayed
			continue
		}
		if err := image.checkRtmrs(boot.Rtmrs); err != nil {
			return nil, fmt.Errorf("%s: %w", shape.machineType, err)
		}
		if row.Rtmr0 != "" && row.Rtmr0 != boot.Rtmrs[0] {
			return nil, fmt.Errorf("%s: two boots show another RTMR0, %s and %s", shape.machineType, row.Rtmr0, boot.Rtmrs[0])
		}
		row.Rtmr0, row.Rtmr1, row.Rtmr2, row.Rtmr3 = boot.Rtmrs[0], boot.Rtmrs[1], boot.Rtmrs[2], boot.Rtmrs[3]
	}
	return row, nil
}

// Every rule the file must meet, as a device reads it. shapes, where given, are the machine types it must list.
func checkMeasurements(document *measurements, shapes []*shape) error {
	gcp := document.Gcp
	switch {
	case document.Format != measurementsFormat:
		return fmt.Errorf("format %d is not %d", document.Format, measurementsFormat)
	case !versionPattern.MatchString(document.Version):
		return fmt.Errorf("%q is not a release version yyyy.m.d-code", document.Version)
	case !commitPattern.MatchString(document.SidecarCommit):
		return fmt.Errorf("%q is not a full sidecar commit id", document.SidecarCommit)
	case gcp == nil || !sha256Pattern.MatchString(gcp.ImageSha256) || !sha256Pattern.MatchString(gcp.PayloadRootSha256):
		return errors.New("it names no image and payload root of Google's")
	case len(gcp.Certificates) == 0 || maxCertificateCount < len(gcp.Certificates):
		return fmt.Errorf("%d certificates, want 1 to %d", len(gcp.Certificates), maxCertificateCount)
	}
	for _, der := range gcp.Certificates {
		if _, err := x509.ParseCertificate(der); err != nil || maxCertificateByteCount < len(der) {
			return fmt.Errorf("a certificate does not parse, or is past %d KiB", maxCertificateByteCount>>10)
		}
	}
	seen := map[string]*gcpMachine{}
	for _, machine := range gcp.Machines {
		if machine == nil || !machinePattern.MatchString(machine.MachineType) || machine.Vcpus == 0 || seen[machine.MachineType] != nil {
			return errors.New("a machine type is out of form, or listed twice")
		}
		seen[machine.MachineType] = machine
		rtmrs := []string{machine.Rtmr0, machine.Rtmr1, machine.Rtmr2, machine.Rtmr3}
		switch machine.Cpu {
		case cpuTdx:
			if len(machine.Replayed) != 0 || slices.ContainsFunc(rtmrs, func(rtmr string) bool { return !sha384Pattern.MatchString(rtmr) }) {
				return fmt.Errorf("%s does not list RTMR0 to RTMR3 alone", machine.MachineType)
			}
		case cpuSnp:
			registers := []string{}
			for _, replayed := range machine.Replayed {
				if replayed == nil || !registerPattern.MatchString(replayed.Register) || slices.Contains(registers, replayed.Register) ||
					replayed.Events == nil || len(replayed.Events) == 0 && replayed.Register != "pcr15" ||
					slices.ContainsFunc(replayed.Events, func(event string) bool { return !sha256Pattern.MatchString(event) }) {
					return fmt.Errorf("%s lists a register out of form, twice or without an event", machine.MachineType)
				}
				registers = append(registers, replayed.Register)
			}
			if !slices.Equal(rtmrs, make([]string, 4)) || !slices.Contains(registers, "pcr15") || len(registers) < 2 {
				return fmt.Errorf("%s does not list the vTPM's boot registers and PCR 15 alone", machine.MachineType)
			}
		default:
			return fmt.Errorf("%s is of no CPU type %q", machine.MachineType, machine.Cpu)
		}
	}
	for _, shape := range shapes {
		if machine := seen[shape.machineType]; machine == nil || machine.Vcpus != shape.vcpus || machine.Cpu != shape.cpu {
			return fmt.Errorf("it has no row for %s with %d vCPUs on %s", shape.machineType, shape.vcpus, shape.cpu)
		}
	}
	if len(seen) == 0 {
		return errors.New("it lists no machine type")
	}
	return nil
}

func readMeasurements(path string, shapes []*shape) (*measurements, error) {
	data, err := readBounded(path, maxFileByteCount)
	if err != nil {
		return nil, err
	}
	document := &measurements{}
	if err := decodeStrict(data, document); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := checkMeasurements(document, shapes); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	canonical, err := encodeDocument(document)
	if err != nil || !bytes.Equal(canonical, data) {
		return nil, fmt.Errorf("%s is not in the form that rows writes", path)
	}
	return document, nil
}

// The signed list's change set with one profile for each different set of registers (sidecarctl compute policy build's
// profiles): the enclave provider gcp, Google's endorsement in place of the firmware's own measurement.
type policyProfile struct {
	Id                string              `json:"id"`
	GuestVersion      string              `json:"guest_version"`
	Cpu               string              `json:"cpu"`
	Mrtd              string              `json:"mrtd"`
	Rtmr0             string              `json:"rtmr0"`
	Rtmr1             string              `json:"rtmr1"`
	Rtmr2             string              `json:"rtmr2"`
	Rtmr3             string              `json:"rtmr3"`
	Xfam              string              `json:"xfam"`
	Measurement       string              `json:"measurement"`
	Endorsement       string              `json:"endorsement"`
	SingleSocket      bool                `json:"single_socket"`
	GpuModel          string              `json:"gpu_model"`
	GpuCount          uint32              `json:"gpu_count"`
	PayloadRootSha256 string              `json:"payload_root_sha256"`
	ExpiresMs         int64               `json:"expires_ms"`
	Replayed          []*replayedRegister `json:"replayed"`
	Review            string              `json:"review"`
	ReviewListSha256  string              `json:"review_list_sha256"`
}

type policyProfileChange struct {
	Provider string         `json:"provider"`
	Profile  *policyProfile `json:"profile"`
}

type policyChangeSet struct {
	Profiles []*policyProfileChange `json:"profiles"`
}

func policyProfiles(document *measurements, expiresMs int64) (*policyChangeSet, error) {
	changes := &policyChangeSet{}
	seen := []string{}
	for _, machine := range document.Gcp.Machines {
		registers := *machine
		registers.MachineType, registers.Vcpus = "", 0
		same, err := json.Marshal(registers)
		if err != nil {
			return nil, err
		}
		if slices.Contains(seen, string(same)) {
			continue
		}
		seen = append(seen, string(same))
		replayed := machine.Replayed
		if replayed == nil {
			replayed = []*replayedRegister{}
		}
		changes.Profiles = append(changes.Profiles, &policyProfileChange{Provider: "gcp", Profile: &policyProfile{
			Id:           "ur-enclave-" + document.Version + "-gcp-" + machine.MachineType,
			GuestVersion: document.Version, Cpu: machine.Cpu,
			Rtmr0: machine.Rtmr0, Rtmr1: machine.Rtmr1, Rtmr2: machine.Rtmr2, Rtmr3: machine.Rtmr3,
			Endorsement: "gce", PayloadRootSha256: document.Gcp.PayloadRootSha256, ExpiresMs: expiresMs,
			Replayed: replayed, Review: "reproduced",
		}})
	}
	return changes, nil
}
