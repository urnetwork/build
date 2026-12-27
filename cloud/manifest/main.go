// SPDX-License-Identifier: MPL-2.0

// manifest writes and reads ur-cloud-images.json, a release's record of its cloud images (DESIGN.md §19.11's
// cloud images and template, D-OPS-25; DESIGN-COMPUTE.md §11.3, §11.5 and D-ENC-22; STORAGE-814's T72). It
// holds each image's raw-disk digest and cloud ids: a GCP image name in the publishing project, and an AWS AMI
// for each region. It also holds the SEV-SNP launch measurement for each offered machine type of AWS's
// enclave image, and the CloudFormation template's name, digest and S3 location. run.sh puts this file and
// the template in the release's SHA256SUMS with ursums' -also. The release is signed over those sums, and
// all/ur-cloud-publish.zsh makes the images public and uploads the template only after both signatures
// verify. A device admits a measurement only when the signed sums and the signed policy both hold it (FS-145).
//
//	manifest write -version <v> -sidecar-commit <c> -o <directory>
//	    -image <role>/<cloud>=<raw disk>... -gcp <gcp.tsv> -aws <aws.tsv>
//	    -measurements <measurements.tsv> -aws-enclave-shapes <aws-enclave-shapes.txt>
//	    -aws-indexer-regions <region,...> -template-source <cloud_aws_stack.json>
//	    -template-bucket <bucket> -template-region <region>
//	manifest check -version <v> [-sidecar-commit <c>] [-template <ur-cloud-aws-<v>.json>
//	    [-template-source <cloud_aws_stack.json>]] <ur-cloud-images.json>
//	manifest rows -version <v> <ur-cloud-images.json> gcp|aws|template
//	manifest values [-version <v> -manifest <ur-cloud-images.json>] <cloud_release_values.json>  (values.go)
//
// write takes the rows that gcp-publish.zsh and aws-publish.zsh print when they import an image privately.
// It also takes the rows that measure.zsh prints. It hashes each raw disk itself and refuses a row whose
// digest is not that image's. check and rows decode strictly: no unknown field, no trailing bytes, and only
// the canonical bytes write produces. rows prints tab-separated lines for the publishing scripts, so no
// shell script parses JSON: gcp prints role, digest, project and image name; aws prints role, digest, region
// and AMI; template prints name, digest, bucket, region, key and URL. A manifest is all or nothing: every image, cloud id, measurement and the
// template, or a refusal.
//
// The template. sidecar's cloud_aws_stack.json, which the apps embed, names no image: its Images mapping
// holds one placeholder row and no region, so a stack made from it fails at its launch template. write
// fills that mapping with the release's AMIs, one row per region naming the indexer and enclave AMI there,
// and writes the result as ur-cloud-aws-<v>.json beside the manifest. Every other byte of the source is
// kept, so the release copy differs from the commit's template in that mapping alone. The manifest holds
// the release copy's digest. check -template-source fills the source again and requires the release copy's
// exact bytes, so run.sh refuses a template that is not the release commit's with this manifest's AMIs.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The manifest's file name, which the sums list and cloud_release.go reads.
const manifestName = "ur-cloud-images.json"

// The manifest's format, the first field a reader checks.
const manifestFormat = 1

// Image roles and clouds.
const (
	roleEnclave = "enclave"
	roleIndexer = "indexer"
	cloudGcp    = "gcp"
	cloudAws    = "aws"
)

// The VMM type sev-snp-measure takes for EC2 (DESIGN-COMPUTE.md §11.3).
const vmmTypeEc2 = "ec2"

// One image a release publishes.
type manifestImageSetting struct {
	Role  string
	Cloud string
	// The distribution and release it is built on, such as debian-13.
	Os string
}

// What a manifest must hold. Only defaultManifestSettings sets these values (QD-702).
type manifestSettings struct {
	// The four images, one per role and cloud. AWS's enclave image is Ubuntu 24.04 LTS because AWS lists no
	// Debian release for SEV-SNP. The indexer stays on Debian 13 (D-ENC-22).
	Images []manifestImageSetting
	// The regions that receive AWS's enclave AMI: its two shared-tenancy SEV-SNP regions (DESIGN-COMPUTE.md
	// §11.3).
	AwsEnclaveRegions []string
	// The guest OS features of the GCP enclave image. A confidential VM requires them (DESIGN.md §19.11).
	GcpEnclaveGuestOsFeatures []string
	// The guest OS features of the GCP indexer image. It runs as a plain VM.
	GcpIndexerGuestOsFeatures []string
	// The S3 key prefix of the template. Each release has its own object below it, and no object is
	// overwritten.
	TemplateKeyPrefix string
	// The member path of the template's image mapping, which the launch template reads with
	// Fn::FindInMap [Images, AWS::Region, <role>]: Mappings, then Images.
	TemplateImagesPath []string
	// The image a region's row names for a role the release publishes no AMI of there, the source
	// template's own placeholder. The template's Rules keep an enclave stack out of a region without an
	// enclave AMI, and a row naming both roles keeps every Fn::FindInMap defined.
	TemplateUnpublishedImage string
	// The largest template source and release copy that write and check read.
	MaxTemplateByteCount int64
	// The length of an SEV-SNP MEASUREMENT, in bytes. It is SEV-SNP's 48 bytes.
	SnpMeasurementByteCount int
	// The longest input line accepted.
	MaxLineByteCount int
	// The largest manifest that check and rows read.
	MaxManifestByteCount int64
}

func defaultManifestSettings() *manifestSettings {
	return &manifestSettings{
		Images: []manifestImageSetting{
			{Role: roleEnclave, Cloud: cloudAws, Os: "ubuntu-24.04"},
			{Role: roleEnclave, Cloud: cloudGcp, Os: "debian-13"},
			{Role: roleIndexer, Cloud: cloudAws, Os: "debian-13"},
			{Role: roleIndexer, Cloud: cloudGcp, Os: "debian-13"},
		},
		AwsEnclaveRegions:         []string{"eu-west-1", "us-east-2"},
		GcpEnclaveGuestOsFeatures: []string{"GVNIC", "SEV_SNP_CAPABLE", "TDX_CAPABLE", "UEFI_COMPATIBLE", "VIRTIO_SCSI_MULTIQUEUE"},
		GcpIndexerGuestOsFeatures: []string{"GVNIC", "UEFI_COMPATIBLE", "VIRTIO_SCSI_MULTIQUEUE"},
		TemplateKeyPrefix:         "ur/",
		TemplateImagesPath:        []string{"Mappings", "Images"},
		TemplateUnpublishedImage:  "unpublished",
		MaxTemplateByteCount:      1 << 20,
		SnpMeasurementByteCount:   48,
		MaxLineByteCount:          4096,
		MaxManifestByteCount:      1 << 20,
	}
}

// ur-cloud-images.json.
type cloudImages struct {
	Format  int    `json:"format"`
	Version string `json:"version"`
	// The sidecar commit the images were built from, which the release pins.
	SidecarCommit string         `json:"sidecar_commit"`
	Images        []*cloudImage  `json:"images"`
	Template      *cloudTemplate `json:"template"`
}

// One image, in canonical order by role and then cloud.
type cloudImage struct {
	Role  string `json:"role"`
	Cloud string `json:"cloud"`
	Os    string `json:"os"`
	// SHA-256 of the raw disk the pipeline built twice and compared.
	Sha256 string `json:"sha256"`
	// For a GCP image only.
	Gcp *cloudImageGcp `json:"gcp,omitempty"`
	// For an AWS image only, by region.
	AwsAmis []*cloudImageAwsAmi `json:"aws_amis,omitempty"`
	// For AWS's enclave image only, by machine type. The launch measurement covers AWS's firmware and the VM's
	// first state, so it varies with the vCPU count (DESIGN-COMPUTE.md §11.3).
	SnpMeasurements []*cloudImageSnpMeasurement `json:"snp_measurements,omitempty"`
}

// A GCP image in URnetwork's publishing project. It is found only by its exact name because a shared image
// appears in no one's image list.
type cloudImageGcp struct {
	Project         string   `json:"project"`
	Name            string   `json:"name"`
	Family          string   `json:"family"`
	GuestOsFeatures []string `json:"guest_os_features"`
}

// An AMI in one region.
type cloudImageAwsAmi struct {
	Region string `json:"region"`
	Name   string `json:"name"`
	Ami    string `json:"ami"`
}

// The expected SEV-SNP launch measurement for one offered machine type.
type cloudImageSnpMeasurement struct {
	MachineType string `json:"machine_type"`
	Vcpus       uint32 `json:"vcpus"`
	VmmType     string `json:"vmm_type"`
	// MEASUREMENT, 48 bytes in lowercase hex, as the policy's profile holds it.
	Measurement string `json:"measurement"`
	// SHA-256 of AWS's firmware built from its reproducible source, which the measurement covers.
	FirmwareSha256 string `json:"firmware_sha256"`
	// The pinned measurement tool and its digest, as measure.zsh recorded them.
	Tool string `json:"tool"`
}

// The CloudFormation template that a quick-create link names. Its S3 URL is fixed by the release.
type cloudTemplate struct {
	Name   string `json:"name"`
	Sha256 string `json:"sha256"`
	Bucket string `json:"bucket"`
	Region string `json:"region"`
	Key    string `json:"key"`
	Url    string `json:"url"`
}

var (
	// run.sh's EXTERNAL_WARP_VERSION, yyyy.m.d-code.
	versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$`)
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hexPattern     = regexp.MustCompile(`^[0-9a-f]+$`)
	// A GCP project id.
	gcpProjectPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	// A GCP image name, at most 63 characters.
	gcpImageNamePattern = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)
	awsRegionPattern    = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	awsAmiPattern       = regexp.MustCompile(`^ami-([0-9a-f]{8}|[0-9a-f]{17})$`)
	awsMachinePattern   = regexp.MustCompile(`^[a-z][a-z0-9]*\.[0-9]*[a-z]+$`)
	// An S3 bucket name usable in a virtual-hosted HTTPS URL, which allows no dots.
	s3BucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
)

// GCP's name for a release image, ur-<role>-<version> with dots as hyphens.
func gcpImageName(role string, version string) string {
	return "ur-" + role + "-" + strings.ReplaceAll(version, ".", "-")
}

// An AMI's name, unique per region in the publishing account.
func awsImageName(role string, version string) string {
	return "ur-" + role + "-" + version
}

// The template's name in the release, as the sums list it.
func templateName(version string) string {
	return "ur-cloud-aws-" + version + ".json"
}

func imageKey(role string, cloud string) string {
	return role + "/" + cloud
}

// Orders images by role and then cloud.
func compareImages(a *cloudImage, b *cloudImage) int {
	return strings.Compare(imageKey(a.Role, a.Cloud), imageKey(b.Role, b.Cloud))
}

// Checks every rule a manifest must meet, so write and the readers agree on one definition.
func (self *manifestSettings) check(manifest *cloudImages) error {
	if manifest.Format != manifestFormat {
		return fmt.Errorf("format %d is not %d", manifest.Format, manifestFormat)
	}
	if !versionPattern.MatchString(manifest.Version) {
		return fmt.Errorf("%q is not a release version yyyy.m.d-code", manifest.Version)
	}
	if !commitPattern.MatchString(manifest.SidecarCommit) {
		return fmt.Errorf("%q is not a full sidecar commit id", manifest.SidecarCommit)
	}
	if len(manifest.Images) != len(self.Images) {
		return fmt.Errorf("%d images, want %d", len(manifest.Images), len(self.Images))
	}
	if !slices.IsSortedFunc(manifest.Images, compareImages) {
		return errors.New("images are not in role and cloud order")
	}
	settings := map[string]manifestImageSetting{}
	for _, image := range self.Images {
		settings[imageKey(image.Role, image.Cloud)] = image
	}
	seen := map[string]bool{}
	for _, image := range manifest.Images {
		key := imageKey(image.Role, image.Cloud)
		setting, known := settings[key]
		if !known {
			return fmt.Errorf("image %s is not one a release publishes", key)
		}
		if seen[key] {
			return fmt.Errorf("image %s is listed twice", key)
		}
		seen[key] = true
		if image.Os != setting.Os {
			return fmt.Errorf("image %s is built on %q, want %q", key, image.Os, setting.Os)
		}
		if !sha256Pattern.MatchString(image.Sha256) {
			return fmt.Errorf("image %s: %q is not a SHA-256 digest", key, image.Sha256)
		}
		if err := self.checkGcp(manifest.Version, image); err != nil {
			return fmt.Errorf("image %s: %w", key, err)
		}
		if err := self.checkAws(manifest.Version, image); err != nil {
			return fmt.Errorf("image %s: %w", key, err)
		}
		if err := self.checkSnp(image); err != nil {
			return fmt.Errorf("image %s: %w", key, err)
		}
	}
	return self.checkTemplate(manifest.Version, manifest.Template)
}

func (self *manifestSettings) checkGcp(version string, image *cloudImage) error {
	if image.Cloud != cloudGcp {
		if image.Gcp != nil {
			return errors.New("an image outside GCP has a GCP image")
		}
		return nil
	}
	gcp := image.Gcp
	if gcp == nil {
		return errors.New("no GCP image")
	}
	if !gcpProjectPattern.MatchString(gcp.Project) {
		return fmt.Errorf("%q is not a GCP project id", gcp.Project)
	}
	if want := gcpImageName(image.Role, version); gcp.Name != want || !gcpImageNamePattern.MatchString(gcp.Name) {
		return fmt.Errorf("GCP image name %q, want %q", gcp.Name, want)
	}
	if want := "ur-" + image.Role; gcp.Family != want {
		return fmt.Errorf("GCP image family %q, want %q", gcp.Family, want)
	}
	features := self.GcpIndexerGuestOsFeatures
	if image.Role == roleEnclave {
		features = self.GcpEnclaveGuestOsFeatures
	}
	if !slices.Equal(gcp.GuestOsFeatures, features) {
		return fmt.Errorf("GCP guest OS features %v, want %v", gcp.GuestOsFeatures, features)
	}
	return nil
}

func (self *manifestSettings) checkAws(version string, image *cloudImage) error {
	if image.Cloud != cloudAws {
		if len(image.AwsAmis) != 0 {
			return errors.New("an image outside AWS has AMIs")
		}
		return nil
	}
	if len(image.AwsAmis) == 0 {
		return errors.New("no AMI")
	}
	regions := []string{}
	for index, ami := range image.AwsAmis {
		if !awsRegionPattern.MatchString(ami.Region) {
			return fmt.Errorf("%q is not an AWS region", ami.Region)
		}
		if index > 0 && image.AwsAmis[index-1].Region >= ami.Region {
			return errors.New("AMIs are not in region order, or a region is repeated")
		}
		if want := awsImageName(image.Role, version); ami.Name != want {
			return fmt.Errorf("AMI name %q in %s, want %q", ami.Name, ami.Region, want)
		}
		if !awsAmiPattern.MatchString(ami.Ami) {
			return fmt.Errorf("%q in %s is not an AMI id", ami.Ami, ami.Region)
		}
		regions = append(regions, ami.Region)
	}
	if image.Role == roleEnclave && !slices.Equal(regions, self.AwsEnclaveRegions) {
		return fmt.Errorf("enclave AMIs in %v, want exactly %v", regions, self.AwsEnclaveRegions)
	}
	return nil
}

func (self *manifestSettings) checkSnp(image *cloudImage) error {
	if image.Role != roleEnclave || image.Cloud != cloudAws {
		if len(image.SnpMeasurements) != 0 {
			return errors.New("only AWS's enclave image carries offline SEV-SNP measurements")
		}
		return nil
	}
	if len(image.SnpMeasurements) == 0 {
		return errors.New("no SEV-SNP measurement")
	}
	firmware := image.SnpMeasurements[0].FirmwareSha256
	for index, measurement := range image.SnpMeasurements {
		if !awsMachinePattern.MatchString(measurement.MachineType) {
			return fmt.Errorf("%q is not an EC2 instance type", measurement.MachineType)
		}
		if index > 0 && image.SnpMeasurements[index-1].MachineType >= measurement.MachineType {
			return errors.New("measurements are not in machine type order, or one is repeated")
		}
		if measurement.Vcpus == 0 {
			return fmt.Errorf("%s has no vCPU count", measurement.MachineType)
		}
		if measurement.VmmType != vmmTypeEc2 {
			return fmt.Errorf("%s was measured for VMM type %q, want %q", measurement.MachineType, measurement.VmmType, vmmTypeEc2)
		}
		if len(measurement.Measurement) != 2*self.SnpMeasurementByteCount || !hexPattern.MatchString(measurement.Measurement) {
			return fmt.Errorf("%s: %q is not a %d-byte measurement in lowercase hex", measurement.MachineType, measurement.Measurement, self.SnpMeasurementByteCount)
		}
		if !sha256Pattern.MatchString(measurement.FirmwareSha256) || measurement.FirmwareSha256 != firmware {
			return fmt.Errorf("%s: the firmware digest is malformed or differs between rows", measurement.MachineType)
		}
		if measurement.Tool == "" || strings.ContainsAny(measurement.Tool, "\t\r\n") {
			return fmt.Errorf("%s: no measurement tool recorded", measurement.MachineType)
		}
	}
	return nil
}

func (self *manifestSettings) checkTemplate(version string, template *cloudTemplate) error {
	if template == nil {
		return errors.New("no template")
	}
	if want := templateName(version); template.Name != want {
		return fmt.Errorf("template name %q, want %q", template.Name, want)
	}
	if !sha256Pattern.MatchString(template.Sha256) {
		return fmt.Errorf("template: %q is not a SHA-256 digest", template.Sha256)
	}
	if !s3BucketPattern.MatchString(template.Bucket) {
		return fmt.Errorf("%q is not an S3 bucket name without dots", template.Bucket)
	}
	if !awsRegionPattern.MatchString(template.Region) {
		return fmt.Errorf("%q is not an AWS region", template.Region)
	}
	if want := self.TemplateKeyPrefix + version + "/" + template.Name; template.Key != want {
		return fmt.Errorf("template key %q, want %q", template.Key, want)
	}
	if want := "https://" + template.Bucket + ".s3." + template.Region + ".amazonaws.com/" + template.Key; template.Url != want {
		return fmt.Errorf("template URL %q, want %q", template.Url, want)
	}
	return nil
}

// The bytes write produces: two-space indented JSON and a final newline.
func canonical(manifest *cloudImages) ([]byte, error) {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// Hashes a nonempty regular file by streaming it, because a raw disk is gigabytes.
func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", fmt.Errorf("%s is not a nonempty file", path)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// Reads a nonempty file of at most limit bytes.
func readBounded(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit || len(data) == 0 {
		return nil, fmt.Errorf("%s is empty or larger than %d bytes", path, limit)
	}
	return data, nil
}

// The byte span of the image mapping's value in the template source. Each object on the way is walked in
// order, and a member named twice there is refused, so no reader takes another copy. Nothing may follow
// the template.
func (self *manifestSettings) templateImagesSpan(source []byte) (int, int, error) {
	path := self.TemplateImagesPath
	if len(path) == 0 {
		return 0, 0, errors.New("no image mapping path")
	}
	decoder := json.NewDecoder(bytes.NewReader(source))
	start, end := -1, -1
	var walk func(depth int) error
	walk = func(depth int) error {
		if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
			return fmt.Errorf("%s is not a JSON object", strings.Join(append([]string{"the template"}, path[:depth]...), "."))
		}
		seen := map[string]bool{}
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key, _ := token.(string)
			if seen[key] {
				return fmt.Errorf("the template names %q twice", key)
			}
			seen[key] = true
			if key == path[depth] && depth < len(path)-1 {
				if err := walk(depth + 1); err != nil {
					return err
				}
				continue
			}
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err != nil {
				return err
			}
			if key == path[depth] {
				end = int(decoder.InputOffset())
				start = end - len(raw)
				if start < 0 || !bytes.Equal(source[start:end], raw) {
					return errors.New("the image mapping's bytes could not be located")
				}
			}
		}
		if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
			return errors.New("the template does not close")
		}
		return nil
	}
	if err := walk(0); err != nil {
		return 0, 0, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return 0, 0, errors.New("the template has data after it")
	}
	if start < 0 {
		return 0, 0, fmt.Errorf("the template has no %s mapping", strings.Join(path, "."))
	}
	return start, end, nil
}

// The release copy of the template: source with its image mapping replaced by one row per region the
// release publishes an AWS image in, each naming the indexer and enclave AMI there, or the placeholder
// for a role it has none of there. The rest of source is kept byte for byte. A source that is not a
// CloudFormation template, or whose mapping already names a region, is refused, so the release copy is
// never filled twice or from another copy.
func (self *manifestSettings) fillTemplate(source []byte, images []*cloudImage) ([]byte, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(source, &object); err != nil {
		return nil, fmt.Errorf("the template is not a JSON object: %w", err)
	}
	if _, found := object["Resources"]; !found {
		return nil, errors.New("the template has no Resources, so it is not a CloudFormation template")
	}
	start, end, err := self.templateImagesSpan(source)
	if err != nil {
		return nil, err
	}
	var placeholder map[string]json.RawMessage
	if err := json.Unmarshal(source[start:end], &placeholder); err != nil {
		return nil, fmt.Errorf("the template's image mapping is not an object: %w", err)
	}
	for name := range placeholder {
		if awsRegionPattern.MatchString(name) {
			return nil, fmt.Errorf("the template's image mapping already names %s, so it is not the source", name)
		}
	}
	rows := map[string]map[string]string{}
	for _, image := range images {
		for _, ami := range image.AwsAmis {
			if rows[ami.Region] == nil {
				rows[ami.Region] = map[string]string{roleEnclave: self.TemplateUnpublishedImage, roleIndexer: self.TemplateUnpublishedImage}
			}
			rows[ami.Region][image.Role] = ami.Ami
		}
	}
	if len(rows) == 0 {
		return nil, errors.New("no AMI to fill the template's image mapping with")
	}
	// The rows are indented to the mapping's own line, so the release copy reads as the source does.
	line := source[bytes.LastIndexByte(source[:start], '\n')+1 : start]
	indent := line[:len(line)-len(bytes.TrimLeft(line, " "))]
	value, err := json.MarshalIndent(rows, string(indent), "  ")
	if err != nil {
		return nil, err
	}
	filled := slices.Concat(source[:start:start], value, source[end:])
	if !json.Valid(filled) {
		return nil, errors.New("the filled template is not JSON")
	}
	return filled, nil
}

// Reads a script's tab-separated rows, each with exactly fieldCount fields. A blank line is refused.
func (self *manifestSettings) readRows(path string, fieldCount int) ([][]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, self.MaxLineByteCount), self.MaxLineByteCount)
	rows := [][]string{}
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) != fieldCount || slices.Contains(fields, "") {
			return nil, fmt.Errorf("%s: %q is not %d tab-separated fields", path, scanner.Text(), fieldCount)
		}
		rows = append(rows, fields)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rows, nil
}

// The offered shapes of AWS's enclave: "<machine type> <vCPU count>" lines. A '#' line or blank line is skipped.
func (self *manifestSettings) readShapes(path string) (map[string]uint32, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, self.MaxLineByteCount), self.MaxLineByteCount)
	shapes := map[string]uint32{}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || !awsMachinePattern.MatchString(fields[0]) {
			return nil, fmt.Errorf("%s: %q is not a machine type and its vCPU count", path, line)
		}
		vcpus, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil || vcpus == 0 {
			return nil, fmt.Errorf("%s: %q has no vCPU count", path, line)
		}
		if _, taken := shapes[fields[0]]; taken {
			return nil, fmt.Errorf("%s: %s is listed twice", path, fields[0])
		}
		shapes[fields[0]] = uint32(vcpus)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(shapes) == 0 {
		return nil, fmt.Errorf("%s lists no shape", path)
	}
	return shapes, nil
}

// Repeatable role/cloud=path flags.
type imageFlags []string

func (self *imageFlags) String() string {
	return strings.Join(*self, ",")
}

func (self *imageFlags) Set(value string) error {
	*self = append(*self, value)
	return nil
}

// The arguments of write.
type writeArguments struct {
	Version           string
	SidecarCommit     string
	OutputDirectory   string
	Images            imageFlags
	GcpRows           string
	AwsRows           string
	MeasurementRows   string
	AwsEnclaveShapes  string
	AwsIndexerRegions string
	// sidecar's cloud_aws_stack.json at the release commit, which write fills with the AMIs.
	TemplateSource string
	TemplateBucket string
	TemplateRegion string
}

func (self *manifestSettings) write(arguments *writeArguments) error {
	if !versionPattern.MatchString(arguments.Version) {
		return fmt.Errorf("%q is not a release version yyyy.m.d-code", arguments.Version)
	}
	images := map[string]*cloudImage{}
	for _, setting := range self.Images {
		images[imageKey(setting.Role, setting.Cloud)] = &cloudImage{Role: setting.Role, Cloud: setting.Cloud, Os: setting.Os}
	}
	for _, entry := range arguments.Images {
		key, path, found := strings.Cut(entry, "=")
		image, known := images[key]
		if !found || !known || path == "" {
			return fmt.Errorf("-image %q is not <role>/<cloud>=<raw disk> for an image a release publishes", entry)
		}
		if image.Sha256 != "" {
			return fmt.Errorf("image %s is given twice", key)
		}
		digest, err := hashFile(path)
		if err != nil {
			return fmt.Errorf("image %s: %w", key, err)
		}
		image.Sha256 = digest
	}
	for key, image := range images {
		if image.Sha256 == "" {
			return fmt.Errorf("no raw disk for image %s", key)
		}
	}
	// A row names its image by role and the digest the importing script uploaded, so a row from another
	// build is refused.
	rowImage := func(role string, cloud string, digest string) (*cloudImage, error) {
		image, known := images[imageKey(role, cloud)]
		if !known {
			return nil, fmt.Errorf("a %s row names role %q", cloud, role)
		}
		if digest != image.Sha256 {
			return nil, fmt.Errorf("the %s row for %s names digest %s, but its raw disk is %s", cloud, imageKey(role, cloud), digest, image.Sha256)
		}
		return image, nil
	}

	gcpRows, err := self.readRows(arguments.GcpRows, 6)
	if err != nil {
		return err
	}
	for _, row := range gcpRows {
		image, err := rowImage(row[0], cloudGcp, row[1])
		if err != nil {
			return err
		}
		if image.Gcp != nil {
			return fmt.Errorf("two GCP rows for %s", imageKey(image.Role, image.Cloud))
		}
		image.Gcp = &cloudImageGcp{Project: row[2], Name: row[3], Family: row[4], GuestOsFeatures: strings.Split(row[5], ",")}
	}

	awsRows, err := self.readRows(arguments.AwsRows, 5)
	if err != nil {
		return err
	}
	for _, row := range awsRows {
		image, err := rowImage(row[0], cloudAws, row[1])
		if err != nil {
			return err
		}
		image.AwsAmis = append(image.AwsAmis, &cloudImageAwsAmi{Region: row[2], Ami: row[3], Name: row[4]})
	}
	for _, image := range images {
		slices.SortFunc(image.AwsAmis, func(a *cloudImageAwsAmi, b *cloudImageAwsAmi) int {
			return strings.Compare(a.Region, b.Region)
		})
	}
	indexerRegions := strings.Split(arguments.AwsIndexerRegions, ",")
	slices.Sort(indexerRegions)
	awsIndexerRegions := []string{}
	for _, ami := range images[imageKey(roleIndexer, cloudAws)].AwsAmis {
		awsIndexerRegions = append(awsIndexerRegions, ami.Region)
	}
	if !slices.Equal(awsIndexerRegions, indexerRegions) {
		return fmt.Errorf("indexer AMIs in %v, want the offered regions %v", awsIndexerRegions, indexerRegions)
	}

	shapes, err := self.readShapes(arguments.AwsEnclaveShapes)
	if err != nil {
		return err
	}
	measurementRows, err := self.readRows(arguments.MeasurementRows, 5)
	if err != nil {
		return err
	}
	enclave := images[imageKey(roleEnclave, cloudAws)]
	for _, row := range measurementRows {
		vcpus, offered := shapes[row[0]]
		if !offered {
			return fmt.Errorf("a measurement for %s, which the enclave is not offered on", row[0])
		}
		if row[1] != strconv.FormatUint(uint64(vcpus), 10) {
			return fmt.Errorf("%s was measured with %s vCPUs, but it has %d", row[0], row[1], vcpus)
		}
		delete(shapes, row[0])
		enclave.SnpMeasurements = append(enclave.SnpMeasurements, &cloudImageSnpMeasurement{
			MachineType:    row[0],
			Vcpus:          vcpus,
			VmmType:        vmmTypeEc2,
			Measurement:    row[2],
			FirmwareSha256: row[3],
			Tool:           row[4],
		})
	}
	if len(shapes) != 0 {
		return fmt.Errorf("no measurement for %v", slices.Sorted(func(yield func(string) bool) {
			for machineType := range shapes {
				if !yield(machineType) {
					return
				}
			}
		}))
	}
	slices.SortFunc(enclave.SnpMeasurements, func(a *cloudImageSnpMeasurement, b *cloudImageSnpMeasurement) int {
		return strings.Compare(a.MachineType, b.MachineType)
	})

	source, err := readBounded(arguments.TemplateSource, self.MaxTemplateByteCount)
	if err != nil {
		return fmt.Errorf("template: %w", err)
	}
	awsImages := []*cloudImage{}
	for _, image := range images {
		awsImages = append(awsImages, image)
	}
	slices.SortFunc(awsImages, compareImages)
	filled, err := self.fillTemplate(source, awsImages)
	if err != nil {
		return err
	}
	if int64(len(filled)) > self.MaxTemplateByteCount {
		return fmt.Errorf("the filled template is larger than %d bytes", self.MaxTemplateByteCount)
	}
	filledSum := sha256.Sum256(filled)
	templateDigest := hex.EncodeToString(filledSum[:])
	name := templateName(arguments.Version)
	key := self.TemplateKeyPrefix + arguments.Version + "/" + name
	manifest := &cloudImages{
		Format:        manifestFormat,
		Version:       arguments.Version,
		SidecarCommit: arguments.SidecarCommit,
		Template: &cloudTemplate{
			Name:   name,
			Sha256: templateDigest,
			Bucket: arguments.TemplateBucket,
			Region: arguments.TemplateRegion,
			Key:    key,
			Url:    "https://" + arguments.TemplateBucket + ".s3." + arguments.TemplateRegion + ".amazonaws.com/" + key,
		},
	}
	for _, image := range images {
		manifest.Images = append(manifest.Images, image)
	}
	slices.SortFunc(manifest.Images, compareImages)
	if err := self.check(manifest); err != nil {
		return err
	}
	data, err := canonical(manifest)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(arguments.OutputDirectory, 0o755); err != nil {
		return err
	}
	// The template first and the manifest last, so a manifest is only ever beside its template.
	templatePath := filepath.Join(arguments.OutputDirectory, name)
	if err := writeAtomically(templatePath, filled); err != nil {
		return err
	}
	if err := writeAtomically(filepath.Join(arguments.OutputDirectory, manifestName), data); err != nil {
		os.Remove(templatePath)
		return err
	}
	return nil
}

// Reads a manifest strictly: within its size bound, with no unknown field or trailing data, meeting every
// rule, in canonical bytes and for the release named.
func (self *manifestSettings) read(path string, version string) (*cloudImages, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, self.MaxManifestByteCount+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > self.MaxManifestByteCount {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, self.MaxManifestByteCount)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	manifest := &cloudImages{}
	if err := decoder.Decode(manifest); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s has data after the manifest", path)
	}
	if err := self.check(manifest); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	expected, err := canonical(manifest)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(expected, data) {
		return nil, fmt.Errorf("%s is not in the canonical form manifest write produces", path)
	}
	if manifest.Version != version {
		return nil, fmt.Errorf("%s is release %s's, not %s's", path, manifest.Version, version)
	}
	return manifest, nil
}

// Writes path through a temporary file beside it, so a failure leaves no partial manifest under its name.
func writeAtomically(path string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".manifest-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temporary.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

func (self *manifestSettings) run(arguments []string, output io.Writer) error {
	if len(arguments) == 0 {
		return errors.New("usage: manifest write|check|rows|values ...")
	}
	flags := flag.NewFlagSet("manifest "+arguments[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	version := flags.String("version", "", "EXTERNAL_WARP_VERSION")
	switch arguments[0] {
	case "write":
		write := &writeArguments{}
		flags.StringVar(&write.SidecarCommit, "sidecar-commit", "", "the sidecar commit the images were built from")
		flags.StringVar(&write.OutputDirectory, "o", "", "where "+manifestName+" goes")
		flags.Var(&write.Images, "image", "<role>/<cloud>=<raw disk>")
		flags.StringVar(&write.GcpRows, "gcp", "", "gcp-publish.zsh import's rows")
		flags.StringVar(&write.AwsRows, "aws", "", "aws-publish.zsh import's rows")
		flags.StringVar(&write.MeasurementRows, "measurements", "", "measure.zsh's rows")
		flags.StringVar(&write.AwsEnclaveShapes, "aws-enclave-shapes", "", "aws-enclave-shapes.txt")
		flags.StringVar(&write.AwsIndexerRegions, "aws-indexer-regions", "", "the regions the wizard offers indexers in")
		flags.StringVar(&write.TemplateSource, "template-source", "", "sidecar's cloud_aws_stack.json at the release commit")
		flags.StringVar(&write.TemplateBucket, "template-bucket", "", "the template's public S3 bucket")
		flags.StringVar(&write.TemplateRegion, "template-region", "", "the template bucket's region")
		if err := flags.Parse(arguments[1:]); err != nil {
			return err
		}
		write.Version = *version
		if flags.NArg() != 0 || write.OutputDirectory == "" || write.GcpRows == "" || write.AwsRows == "" ||
			write.MeasurementRows == "" || write.AwsEnclaveShapes == "" || write.AwsIndexerRegions == "" ||
			write.TemplateSource == "" {
			return errors.New("usage: manifest write -version <v> -sidecar-commit <c> -o <directory> -image <role>/<cloud>=<path>... -gcp <tsv> -aws <tsv> -measurements <tsv> -aws-enclave-shapes <file> -aws-indexer-regions <r,...> -template-source <path> -template-bucket <bucket> -template-region <region>")
		}
		return self.write(write)
	case "check":
		sidecarCommit := flags.String("sidecar-commit", "", "the sidecar commit the release pins")
		template := flags.String("template", "", "the release's template, which the sums list")
		templateSource := flags.String("template-source", "", "sidecar's cloud_aws_stack.json at the release commit")
		if err := flags.Parse(arguments[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 || (*templateSource != "" && *template == "") {
			return errors.New("usage: manifest check -version <v> [-sidecar-commit <c>] [-template <path> [-template-source <path>]] <manifest>")
		}
		manifest, err := self.read(flags.Arg(0), *version)
		if err != nil {
			return err
		}
		if *sidecarCommit != "" && manifest.SidecarCommit != *sidecarCommit {
			return fmt.Errorf("the images were built from sidecar %s, but the release pins %s", manifest.SidecarCommit, *sidecarCommit)
		}
		if *template != "" {
			filled, err := readBounded(*template, self.MaxTemplateByteCount)
			if err != nil {
				return fmt.Errorf("template: %w", err)
			}
			sum := sha256.Sum256(filled)
			if digest := hex.EncodeToString(sum[:]); digest != manifest.Template.Sha256 {
				return fmt.Errorf("the template is %s, but the manifest holds %s", digest, manifest.Template.Sha256)
			}
			if *templateSource != "" {
				source, err := readBounded(*templateSource, self.MaxTemplateByteCount)
				if err != nil {
					return fmt.Errorf("template source: %w", err)
				}
				expected, err := self.fillTemplate(source, manifest.Images)
				if err != nil {
					return err
				}
				if !bytes.Equal(expected, filled) {
					return errors.New("the template is not the source template filled with this manifest's AMIs")
				}
			}
		}
		return nil
	case "rows":
		if err := flags.Parse(arguments[1:]); err != nil {
			return err
		}
		if flags.NArg() != 2 {
			return errors.New("usage: manifest rows -version <v> <manifest> gcp|aws|template")
		}
		manifest, err := self.read(flags.Arg(0), *version)
		if err != nil {
			return err
		}
		listing := bytes.Buffer{}
		switch flags.Arg(1) {
		case cloudGcp:
			for _, image := range manifest.Images {
				if image.Gcp != nil {
					fmt.Fprintf(&listing, "%s\t%s\t%s\t%s\n", image.Role, image.Sha256, image.Gcp.Project, image.Gcp.Name)
				}
			}
		case cloudAws:
			for _, image := range manifest.Images {
				for _, ami := range image.AwsAmis {
					fmt.Fprintf(&listing, "%s\t%s\t%s\t%s\n", image.Role, image.Sha256, ami.Region, ami.Ami)
				}
			}
		case "template":
			template := manifest.Template
			fmt.Fprintf(&listing, "%s\t%s\t%s\t%s\t%s\t%s\n", template.Name, template.Sha256, template.Bucket, template.Region, template.Key, template.Url)
		default:
			return fmt.Errorf("%q is not gcp, aws or template", flags.Arg(1))
		}
		_, err = output.Write(listing.Bytes())
		return err
	case "values":
		manifestPath := flags.String("manifest", "", "the release's "+manifestName)
		if err := flags.Parse(arguments[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 || (*version == "") != (*manifestPath == "") {
			return errors.New("usage: manifest values [-version <v> -manifest <" + manifestName + ">] <cloud_release_values.json>")
		}
		values, err := self.readValues(flags.Arg(0))
		if err != nil {
			return err
		}
		if err := values.check(); err != nil {
			return err
		}
		if *manifestPath == "" {
			return nil
		}
		manifest, err := self.read(*manifestPath, *version)
		if err != nil {
			return err
		}
		return values.checkRelease(manifest)
	default:
		return fmt.Errorf("%q is not write, check, rows or values", arguments[0])
	}
}

func main() {
	if err := defaultManifestSettings().run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "manifest:", err)
		os.Exit(1)
	}
}
