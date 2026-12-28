// SPDX-License-Identifier: MPL-2.0

// gcpmeasure says what Google's enclave image of a release measures to, and writes it where a device reads it
// (DESIGN-COMPUTE.md §11.3, §11.7; sidecar's cloud_release_measurements.go). It reads the raw disk that the pipeline
// built twice and compared, so whoever builds the same image gets the same values. It has no key and dials nothing.
//
//	gcpmeasure image <raw disk>
//	    prints the digests the image gives, and the registers of the likeliest order of events
//	gcpmeasure db <raw disk> <file>
//	    writes Secure Boot's list of allowed files for this image: the boot file's digest and nothing else. The image is
//	    imported with it (gcp-publish.zsh), so its machines start this boot file and no other
//	gcpmeasure rows -version <v> -sidecar-commit <c> -payload-root <sha256> -image-sha256 <sha256>
//	    -shapes <gcp-enclave-shapes.txt> -boots <folder> -certificates <folder> -o <folder> <raw disk>
//	    writes enclave-measurements.json: a row for each machine type, whose registers follow from the image and equal
//	    those of a boot recorded on that type (record-boot.zsh). Without such a boot there is no row and no file
//	gcpmeasure check -version <v> [-sidecar-commit <c>] [-image-sha256 <sha256>] [-shapes <file>] <enclave-measurements.json>
//	gcpmeasure profiles -expires-ms <time> <enclave-measurements.json>
//	    prints the change set for the signed list (sidecarctl compute policy build), whose profiles hold the same
//	    registers. A machine passes only where the release's row and the list's profile say the same
//
// exit: 0 done; 1 refused or failed; 64 usage
package main

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	exitOk      = 0
	exitRefused = 1
	exitUsage   = 64
)

var errUsage = errors.New("usage: gcpmeasure image|db|rows|check|profiles (see the head of main.go)")

// EFI_CERT_SHA256_GUID, and the owner that our entries name, a constant of ours without a meaning.
var (
	efiCertSha256 = efiGuid("c1c41626-504c-4092-aca9-41f936934328")
	efiListOwner  = efiGuid("5a0c7be4-6ef0-4f2b-9d3a-6f1f0f1de2c7")
)

// EFI_SIGNATURE_LIST with one SHA-256: its type, its length, no header, the entry's length, the owner and the digest.
func signatureList(digest []byte) []byte {
	const entryByteCount = 16 + 32
	list := append([]byte{}, efiCertSha256...)
	for _, value := range []uint32{28 + entryByteCount, 0, entryByteCount} {
		list = append(list, byte(value), byte(value>>8), byte(value>>16), byte(value>>24))
	}
	return append(append(list, efiListOwner...), digest...)
}

func readImage(path string) (*bootImage, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	disk, err := readBootDisk(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	image, err := readBootImage(disk)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return image, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(arguments []string, stdout io.Writer, stderr io.Writer) int {
	err := errUsage
	if 0 < len(arguments) {
		switch rest := arguments[1:]; arguments[0] {
		case "image":
			err = runImage(rest, stdout)
		case "db":
			err = runDb(rest)
		case "rows":
			err = runRows(rest, stderr)
		case "check":
			err = runCheck(rest, stderr)
		case "profiles":
			err = runProfiles(rest, stdout, stderr)
		}
	}
	switch {
	case err == nil:
		return exitOk
	case errors.Is(err, errUsage):
		fmt.Fprintln(stderr, err)
		return exitUsage
	}
	fmt.Fprintf(stderr, "gcpmeasure: %v\n", err)
	return exitRefused
}

func runImage(arguments []string, stdout io.Writer) error {
	if len(arguments) != 1 {
		return errUsage
	}
	image, err := readImage(arguments[0])
	if err != nil {
		return err
	}
	pcrs, rtmrs := map[string][]string{}, map[string][]string{}
	pcrs["pcr4"] = hexEvents(image.firmwareEvents(pcrHash, firmwareOrders(false)[0]))
	pcrs["pcr9"] = hexEvents(image.kernelEvents(pcrHash, kernelOrders(false)[0]))
	pcrs["pcr11"] = hexEvents(image.sectionEvents(pcrHash))
	rtmrs["rtmr1"] = hexEvents(image.firmwareEvents(rtmrHash, firmwareOrders(true)[0]))
	rtmrs["rtmr2"] = hexEvents(append(image.sectionEvents(rtmrHash), image.kernelEvents(rtmrHash, kernelOrders(true)[0])...))
	data, err := encodeDocument(map[string]any{
		"boot_file_sha256":        hex.EncodeToString(image.uki.authenticode(pcrHash.new())),
		"boot_file_sha384":        hex.EncodeToString(image.uki.authenticode(rtmrHash.new())),
		"kernel_sha256":           hex.EncodeToString(image.kernel.authenticode(pcrHash.new())),
		"partitions_sha256":       hex.EncodeToString(pcrHash.digest(image.disk.gptEvent)),
		"likeliest_pcr_events":    pcrs,
		"likeliest_rtmr_events":   rtmrs,
		"secure_boot_list_base64": base64.StdEncoding.EncodeToString(signatureList(image.uki.authenticode(pcrHash.new()))),
	})
	if err != nil {
		return err
	}
	_, err = stdout.Write(data)
	return err
}

func runDb(arguments []string) error {
	if len(arguments) != 2 {
		return errUsage
	}
	image, err := readImage(arguments[0])
	if err != nil {
		return err
	}
	return writeNew(arguments[1], signatureList(image.uki.authenticode(pcrHash.new())))
}

// Writes a file that isn't there.
func writeNew(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	return flags
}

func runRows(arguments []string, stderr io.Writer) error {
	flags := newFlags("rows", stderr)
	version := flags.String("version", "", "the release's version")
	commit := flags.String("sidecar-commit", "", "the sidecar commit the image was built from")
	payloadRoot := flags.String("payload-root", "", "the image's payload root hash, as enclave/build.sh prints it")
	imageSha256 := flags.String("image-sha256", "", "the raw disk's digest, as ur-cloud-images.json lists it")
	shapesPath := flags.String("shapes", "", "gcp-enclave-shapes.txt")
	bootsFolder := flags.String("boots", "", "the folder of recorded boots")
	certificatesFolder := flags.String("certificates", "", "the folder of Google's certificates")
	output := flags.String("o", "", "the folder the file is written into")
	if flags.Parse(arguments) != nil || flags.NArg() != 1 || *shapesPath == "" || *bootsFolder == "" || *certificatesFolder == "" || *output == "" {
		return errUsage
	}
	digest, err := fileSha256(flags.Arg(0))
	if err != nil {
		return err
	}
	if digest != *imageSha256 {
		return fmt.Errorf("%s is sha256:%s, not the release's %q", flags.Arg(0), digest, *imageSha256)
	}
	image, err := readImage(flags.Arg(0))
	if err != nil {
		return err
	}
	shapes, err := readShapes(*shapesPath)
	if err != nil {
		return err
	}
	certificates, err := readCertificates(*certificatesFolder)
	if err != nil {
		return err
	}
	document := &measurements{Format: measurementsFormat, Version: *version, SidecarCommit: *commit,
		Gcp: &gcpMeasurements{ImageSha256: digest, PayloadRootSha256: *payloadRoot, Certificates: certificates}}
	for _, shape := range shapes {
		boots, err := readBoots(*bootsFolder, shape.machineType)
		if err != nil {
			return err
		}
		row, err := machineRow(image, shape, boots)
		if err != nil {
			return err
		}
		document.Gcp.Machines = append(document.Gcp.Machines, row)
	}
	if err := checkMeasurements(document, shapes); err != nil {
		return err
	}
	data, err := encodeDocument(document)
	if err != nil {
		return err
	}
	return writeNew(filepath.Join(*output, measurementsName), data)
}

func fileSha256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := pcrHash.new()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func runCheck(arguments []string, stderr io.Writer) error {
	flags := newFlags("check", stderr)
	version := flags.String("version", "", "the release's version")
	commit := flags.String("sidecar-commit", "", "the release's sidecar commit")
	imageSha256 := flags.String("image-sha256", "", "the digest ur-cloud-images.json lists for Google's enclave image")
	shapesPath := flags.String("shapes", "", "gcp-enclave-shapes.txt")
	if flags.Parse(arguments) != nil || flags.NArg() != 1 || *version == "" {
		return errUsage
	}
	shapes := []*shape{}
	if *shapesPath != "" {
		read, err := readShapes(*shapesPath)
		if err != nil {
			return err
		}
		shapes = read
	}
	document, err := readMeasurements(flags.Arg(0), shapes)
	if err != nil {
		return err
	}
	switch {
	case document.Version != *version:
		return fmt.Errorf("%s is release %s's, not %s's", flags.Arg(0), document.Version, *version)
	case *commit != "" && document.SidecarCommit != *commit:
		return fmt.Errorf("%s is of sidecar %s, not %s", flags.Arg(0), document.SidecarCommit, *commit)
	case *imageSha256 != "" && document.Gcp.ImageSha256 != *imageSha256:
		return fmt.Errorf("%s measures sha256:%s, not the release's image %s", flags.Arg(0), document.Gcp.ImageSha256, *imageSha256)
	}
	return nil
}

func runProfiles(arguments []string, stdout io.Writer, stderr io.Writer) error {
	flags := newFlags("profiles", stderr)
	expiresMs := flags.Int64("expires-ms", 0, "when the profiles stop passing, in Unix milliseconds")
	if flags.Parse(arguments) != nil || flags.NArg() != 1 {
		return errUsage
	}
	if *expiresMs <= time.Now().UnixMilli() {
		return errors.New("-expires-ms must lie ahead")
	}
	document, err := readMeasurements(flags.Arg(0), nil)
	if err != nil {
		return err
	}
	changes, err := policyProfiles(document, *expiresMs)
	if err != nil {
		return err
	}
	data, err := encodeDocument(changes)
	if err != nil {
		return err
	}
	_, err = stdout.Write(data)
	return err
}
