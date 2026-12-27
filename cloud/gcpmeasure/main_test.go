// SPDX-License-Identifier: MPL-2.0

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A synthetic PE: headers of 0x400 bytes, then each section's bytes filled up to 0x200, in the order given, and tail.
func testPe(checksum uint32, tail []byte, sections ...any) []byte {
	const headerByteCount = 0x400
	header := make([]byte, headerByteCount)
	copy(header, "MZ")
	binary.LittleEndian.PutUint32(header[60:], 0x80)
	copy(header[0x80:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(header[0x84:], 0x8664)
	binary.LittleEndian.PutUint16(header[0x86:], uint16(len(sections)/2))
	binary.LittleEndian.PutUint16(header[0x94:], 240)
	binary.LittleEndian.PutUint16(header[0x98:], 0x20b)
	binary.LittleEndian.PutUint32(header[0x98+60:], headerByteCount)
	binary.LittleEndian.PutUint32(header[0x98+64:], checksum)
	binary.LittleEndian.PutUint32(header[0x98+108:], 16)
	body := []byte{}
	for i := 0; i < len(sections); i += 2 {
		name, content := sections[i].(string), sections[i+1].([]byte)
		entry := header[0x98+240+20*i:]
		copy(entry[:8], name)
		raw := append(bytes.Clone(content), make([]byte, (0x200-len(content)%0x200)%0x200)...)
		binary.LittleEndian.PutUint32(entry[8:], uint32(len(content)))
		binary.LittleEndian.PutUint32(entry[16:], uint32(len(raw)))
		binary.LittleEndian.PutUint32(entry[20:], uint32(headerByteCount+len(body)))
		body = append(body, raw...)
	}
	return append(append(header, body...), tail...)
}

// A FAT volume of bits 16 or 32 that holds file at EFI/BOOT/BOOTX64.EFI, its clusters of 512 bytes laid out backwards,
// so that a reader has to follow the table.
func testFat(bits int, file []byte) []byte {
	const reserved, sector = 32, 512
	clusterCount := 5000
	if bits == 32 {
		clusterCount = 66000
	}
	fatSectors := ((clusterCount+2)*bits/8 + sector - 1) / sector
	rootSectors := 0
	if bits == 16 {
		rootSectors = 1
	}
	sectors := reserved + 2*fatSectors + rootSectors + clusterCount
	volume := make([]byte, sectors*sector)
	put16 := func(at int, value int) { binary.LittleEndian.PutUint16(volume[at:], uint16(value)) }
	put32 := func(at int, value int) { binary.LittleEndian.PutUint32(volume[at:], uint32(value)) }
	put16(11, sector)
	volume[13], volume[16] = 1, 2
	put16(14, reserved)
	put32(32, sectors)
	volume[510], volume[511] = 0x55, 0xaa
	if bits == 16 {
		put16(17, 16*rootSectors)
		put16(22, fatSectors)
	} else {
		put32(36, fatSectors)
		put32(44, 2)
	}
	end := 1<<min(bits, 28) - 1
	link := func(cluster int, next int) {
		if bits == 16 {
			put16(reserved*sector+cluster*2, next)
		} else {
			put32(reserved*sector+cluster*4, next)
		}
	}
	dataAt := (reserved + 2*fatSectors + rootSectors) * sector
	entry := func(at int, name string, attributes byte, cluster int, byteCount int) {
		copy(volume[at:], name)
		volume[at+11] = attributes
		put16(at+20, cluster>>16)
		put16(at+26, cluster)
		put32(at+28, byteCount)
	}
	rootAt := dataAt
	if bits == 16 {
		rootAt -= rootSectors * sector
	} else {
		link(2, end)
	}
	entry(rootAt, "UR         ", 0x08, 0, 0)
	entry(rootAt+32, bootPath[0], 0x10, 3, 0)
	link(3, end)
	entry(dataAt+1*sector, bootPath[1], 0x10, 4, 0)
	link(4, end)
	count := (len(file) + sector - 1) / sector
	entry(dataAt+2*sector, bootPath[2], 0x20, 5+count-1, len(file))
	for i := range count {
		cluster := 5 + count - 1 - i
		copy(volume[dataAt+(cluster-2)*sector:], file[i*sector:min(len(file), (i+1)*sector)])
		if i == count-1 {
			link(cluster, end)
		} else {
			link(cluster, cluster-1)
		}
	}
	return volume
}

// A disk whose GPT has the volume as its second partition.
func testDisk(volume []byte) []byte {
	const first, espAt = 34, 2048
	disk := make([]byte, espAt*diskSectorSize+len(volume)+1<<20)
	header := disk[diskSectorSize:]
	copy(header, gptSignature)
	binary.LittleEndian.PutUint32(header[8:], 0x10000)
	binary.LittleEndian.PutUint32(header[12:], gptHeaderByteCount)
	binary.LittleEndian.PutUint64(header[72:], 2)
	binary.LittleEndian.PutUint32(header[80:], 128)
	binary.LittleEndian.PutUint32(header[84:], 128)
	partition := func(i int, kind []byte, start int, end int) {
		entry := disk[2*diskSectorSize+128*i:]
		copy(entry, kind)
		entry[16] = byte(i + 1)
		binary.LittleEndian.PutUint64(entry[32:], uint64(start))
		binary.LittleEndian.PutUint64(entry[40:], uint64(end))
	}
	partition(0, efiGuid("4f68bce3-e8cd-4db1-96e7-fbcaf984b709"), first, espAt-1)
	partition(3, espType, espAt, espAt+len(volume)/diskSectorSize-1)
	copy(disk[espAt*diskSectorSize:], volume)
	return disk
}

var testKernel = testPe(7, nil, ".text", bytes.Repeat([]byte("kernel"), 300))

func testUki(edit ...any) []byte {
	sections := append([]any{".text", []byte("stub"), ".osrel", []byte("ID=synthetic\n"), ".cmdline", []byte("ro root=/dev/mapper/root \n"),
		".uname", []byte("6.12.0"), ".sbat", []byte("sbat,1\n"), ".initrd", bytes.Repeat([]byte("initrd!"), 501), ".linux", testKernel}, edit...)
	return testPe(9, nil, sections...)
}

func testImage(t *testing.T, disk []byte) *bootImage {
	t.Helper()
	read, err := readBootDisk(bytes.NewReader(disk))
	if err != nil {
		t.Fatal(err)
	}
	image, err := readBootImage(read)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func sha(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// The boot file is read from FAT16 and FAT32 alike, whichever way its clusters lie, and the partition table is measured
// as UEFI measures it: the header, the count, the entries in use.
func TestDiskGivesTheBootFile(t *testing.T) {
	uki := testUki()
	for _, bits := range []int{16, 32} {
		disk := testDisk(testFat(bits, uki))
		read, err := readBootDisk(bytes.NewReader(disk))
		if err != nil {
			t.Fatalf("FAT%d: %v", bits, err)
		}
		if !bytes.Equal(read.uki, uki) {
			t.Errorf("FAT%d: %d bytes of the boot file, want %d", bits, len(read.uki), len(uki))
		}
		want := slices.Concat(disk[512:512+92], []byte{2, 0, 0, 0, 0, 0, 0, 0}, disk[1024:1024+128], disk[1024+3*128:1024+4*128])
		if !bytes.Equal(read.gptEvent, want) {
			t.Errorf("FAT%d: the partition table's event differs", bits)
		}
	}
	broken := testDisk(testFat(16, uki))
	copy(broken[512:], "EFI TRAP")
	if _, err := readBootDisk(bytes.NewReader(broken)); err == nil {
		t.Error("a disk without a GPT was read")
	}
	if _, err := readBootDisk(bytes.NewReader(testDisk(make([]byte, 1<<20)))); err == nil {
		t.Error("an empty EFI system partition was read")
	}
	if _, err := readBootDisk(bytes.NewReader(broken[:4096])); err == nil {
		t.Error("half a disk was read")
	}
}

// Authenticode leaves the checksum and the certificates out, and nothing else.
func TestAuthenticode(t *testing.T) {
	digest := func(data []byte) string {
		image, err := parsePe(data)
		if err != nil {
			t.Fatal(err)
		}
		return hex.EncodeToString(image.authenticode(sha256.New()))
	}
	plain := testPe(1, nil, ".text", []byte("text"), ".data", []byte("data"))
	want := sha(slices.Concat(plain[:0x98+64], plain[0x98+68:0x98+144], plain[0x98+152:]))
	if digest(plain) != want {
		t.Error("the digest is not that of the bytes without the checksum and the certificates' entry")
	}
	if digest(testPe(2, nil, ".text", []byte("text"), ".data", []byte("data"))) != want {
		t.Error("the checksum is in the digest")
	}
	signed := append(bytes.Clone(plain), bytes.Repeat([]byte{0x30}, 64)...)
	binary.LittleEndian.PutUint32(signed[0x98+144:], uint32(len(plain)))
	binary.LittleEndian.PutUint32(signed[0x98+148:], 64)
	if digest(signed) != want {
		t.Error("the certificates are in the digest")
	}
	if digest(testPe(1, []byte("tail"), ".text", []byte("text"), ".data", []byte("data"))) == want {
		t.Error("bytes after the sections are not in the digest")
	}
	for i := range 0x98 + 240 {
		// no header of any bytes brings the reader down
		broken := bytes.Clone(plain)
		broken[i] = 0xff
		if image, err := parsePe(broken); err == nil {
			image.authenticode(sha256.New())
		}
	}
}

// The command line goes to the kernel in UTF-16 without the spaces around it, and with its end.
func TestLoadOptions(t *testing.T) {
	options, err := loadOptionsOf([]byte(" ro\tquiet\n\x00"))
	if err != nil || string(options) != "r\x00o\x00 \x00q\x00u\x00i\x00e\x00t\x00\x00\x00" {
		t.Errorf("%q %v", options, err)
	}
	for _, line := range []string{"", "\x00", "a\x00b", "\xff"} {
		if _, err := loadOptionsOf([]byte(line)); err == nil {
			t.Errorf("%q was taken", line)
		}
	}
}

// What a stub measures beyond this tool's knowledge refuses the image.
func TestUnknownSectionsRefused(t *testing.T) {
	for _, name := range []string{".profile", ".pcrsig", ".hwids"} {
		if _, err := readBootImage(&bootDisk{uki: testUki(name, []byte("x"))}); err == nil {
			t.Errorf("a boot file with %s was taken", name)
		}
	}
	if _, err := readBootImage(&bootDisk{uki: testPe(1, nil, ".cmdline", []byte("ro"), ".initrd", []byte("x"))}); err == nil {
		t.Error("a boot file without a kernel was taken")
	}
}

// Boots of image as a machine would show them, with the orders given.
func testSnpBoot(image *bootImage, firmware bootOrder, kernel bootOrder) *recordedBoot {
	register := func(events [][]byte) string { return hex.EncodeToString(pcrHash.extend(events)) }
	return &recordedBoot{Cloud: "gcp", Cpu: cpuSnp, Firmware: strings.Repeat("55", 48), Pcrs: map[string]string{
		"pcr4": register(image.firmwareEvents(pcrHash, firmware)), "pcr9": register(image.kernelEvents(pcrHash, kernel)),
		"pcr11": register(image.sectionEvents(pcrHash)), "pcr15": strings.Repeat("ab", 32),
	}}
}

func testTdxBoot(image *bootImage, rtmr0 string, firmware bootOrder, kernel bootOrder) *recordedBoot {
	register := func(events [][]byte) string { return hex.EncodeToString(rtmrHash.extend(events)) }
	return &recordedBoot{Cloud: "gcp", Cpu: cpuTdx, Firmware: strings.Repeat("66", 48), Rtmrs: []string{
		rtmr0, register(image.firmwareEvents(rtmrHash, firmware)),
		register(append(image.sectionEvents(rtmrHash), image.kernelEvents(rtmrHash, kernel)...)), strings.Repeat("00", 48),
	}}
}

// Every order that the tool knows is found again from its register alone, and a boot of another image fits none.
func TestOrdersAreProvenByTheMachine(t *testing.T) {
	image := testImage(t, testDisk(testFat(16, testUki())))
	for _, firmware := range firmwareOrders(false) {
		for _, kernel := range kernelOrders(false) {
			registers, err := image.pcrs(testSnpBoot(image, firmware, kernel).Pcrs)
			if err != nil {
				t.Fatal(err)
			}
			if want := hexEvents(image.firmwareEvents(pcrHash, firmware)); !slices.Equal(registers[0].Events, want) {
				t.Fatalf("PCR 4's events are %v, want %v", registers[0].Events, want)
			}
		}
	}
	for _, firmware := range firmwareOrders(true) {
		if err := image.checkRtmrs(testTdxBoot(image, strings.Repeat("77", 48), firmware, kernelOrders(true)[0]).Rtmrs); err != nil {
			t.Fatal(err)
		}
	}

	other := testImage(t, testDisk(testFat(16, testUki(".splash", []byte("bmp")))))
	if _, err := image.pcrs(testSnpBoot(other, firmwareOrders(false)[0], kernelOrders(false)[0]).Pcrs); err == nil || !strings.Contains(err.Error(), "PCR 4") {
		t.Errorf("another boot file's PCR 4 was taken: %v", err)
	}
	// a command line or an initrd that nothing measured never makes a row
	for _, kernel := range []bootOrder{{options: 1}, {initrd: 1}} {
		if _, err := image.pcrs(testSnpBoot(image, firmwareOrders(false)[0], kernel).Pcrs); err == nil || !strings.Contains(err.Error(), "PCR 9") {
			t.Errorf("%+v was taken: %v", kernel, err)
		}
	}
	boot := testTdxBoot(image, strings.Repeat("77", 48), firmwareOrders(true)[0], kernelOrders(true)[0])
	boot.Rtmrs[3] = strings.Repeat("01", 48)
	if err := image.checkRtmrs(boot.Rtmrs); err == nil {
		t.Error("an RTMR3 with something in it was taken")
	}
}

// Secure Boot's list is one EFI_SIGNATURE_LIST of one SHA-256, the boot file's.
func TestSecureBootList(t *testing.T) {
	digest := sha256.Sum256([]byte("synthetic boot file"))
	list := signatureList(digest[:])
	if len(list) != 76 || hex.EncodeToString(list[:28]) != "2616c4c14c509240aca941f936934328"+"4c000000"+"00000000"+"30000000" || !bytes.Equal(list[44:], digest[:]) {
		t.Errorf("%x", list)
	}
}

func testCertificate(t *testing.T, name string, extensions ...pkix.Extension) []byte {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Unix(1, 0), NotAfter: time.Unix(1<<33, 0), ExtraExtensions: extensions}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// The whole way: the list for the import, a row for each machine type from the boots recorded there, the file read back
// as a device reads it, and the signed list's profiles, one where two machine types show the same.
func TestRowsCheckAndProfiles(t *testing.T) {
	folder := t.TempDir()
	path := func(name string) string { return filepath.Join(folder, name) }
	write := func(name string, data []byte) string {
		if err := os.MkdirAll(filepath.Dir(path(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path(name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path(name)
	}
	tool := func(arguments ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(arguments, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	raw := testDisk(testFat(32, testUki()))
	disk := write("ur-enclave.raw", raw)
	image := testImage(t, raw)
	if code, _, stderr := tool("db", disk, path("db")); code != exitOk {
		t.Fatal(stderr)
	}
	if list, _ := os.ReadFile(path("db")); !bytes.Equal(list, signatureList(image.uki.authenticode(sha256.New()))) {
		t.Error("the list is not of the boot file")
	}
	if code, _, _ := tool("db", disk, path("db")); code != exitRefused {
		t.Error("a list was written over another file")
	}
	if code, stdout, stderr := tool("image", disk); code != exitOk || !strings.Contains(stdout, hex.EncodeToString(image.kernel.authenticode(sha256.New()))) {
		t.Errorf("%d %s", code, stderr)
	}

	boot := func(name string, boot *recordedBoot) {
		data, err := json.Marshal(boot)
		if err != nil {
			t.Fatal(err)
		}
		write("boots/"+name, data)
	}
	snp := testSnpBoot(image, firmwareOrders(false)[0], kernelOrders(false)[0])
	tdx := testTdxBoot(image, strings.Repeat("77", 48), firmwareOrders(true)[0], kernelOrders(true)[0])
	shapes := write("shapes", []byte("# the types\nn2d-standard-2 2 snp\nn2d-standard-4 4 snp\nc3-standard-4 4 tdx\n"))
	write("certificates/root.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: testCertificate(t, "synthetic root")}))
	write("certificates/signer.der", testCertificate(t, "synthetic signer"))
	write("certificates/notes.txt", []byte("no certificate"))
	commit, root := strings.Repeat("c", 40), strings.Repeat("d", 64)
	out := path("out")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	rows := func(edit ...string) (int, string) {
		arguments := []string{"rows", "-version", "2026.12.27-1", "-sidecar-commit", commit, "-payload-root", root, "-image-sha256", sha(raw),
			"-shapes", shapes, "-boots", path("boots"), "-certificates", path("certificates"), "-o", out}
		code, _, stderr := tool(append(append(arguments, edit...), disk)...)
		return code, stderr
	}
	refused := func(why string, edit ...string) {
		t.Helper()
		if code, stderr := rows(edit...); code != exitRefused || !strings.Contains(stderr, why) {
			t.Errorf("want a refusal for %q, got %d %s", why, code, stderr)
		}
		if _, err := os.Stat(filepath.Join(out, measurementsName)); err == nil {
			t.Fatalf("a file was written despite %q", why)
		}
	}
	boot("n2d-standard-2.1.json", snp)
	boot("n2d-standard-4.1.json", snp)
	boot("c3-standard-4.1.json", tdx)
	refused("want 2")
	other := *tdx
	other.Rtmrs = append([]string{strings.Repeat("78", 48)}, tdx.Rtmrs[1:]...)
	boot("c3-standard-4.2.json", &other)
	refused("another RTMR0")
	boot("c3-standard-4.2.json", tdx)
	refused("not the release's", "-image-sha256", root)
	extension, _ := hex.DecodeString("3000")
	own := write("certificates/own.der", testCertificate(t, "synthetic machine", pkix.Extension{Id: gceInstanceExtension, Value: extension}))
	refused("one machine's own")
	if err := os.Remove(own); err != nil {
		t.Fatal(err)
	}
	if code, stderr := rows(); code != exitOk {
		t.Fatal(stderr)
	}
	written := filepath.Join(out, measurementsName)
	check := func(edit ...string) (int, string) {
		code, _, stderr := tool(append(append([]string{"check", "-version", "2026.12.27-1", "-sidecar-commit", commit, "-image-sha256", sha(raw), "-shapes", shapes}, edit...), written)...)
		return code, stderr
	}
	if code, stderr := check(); code != exitOk {
		t.Fatal(stderr)
	}
	for _, edit := range [][]string{{"-version", "2026.12.28-1"}, {"-sidecar-commit", strings.Repeat("e", 40)}, {"-image-sha256", root},
		{"-shapes", write("more", []byte("n2d-standard-8 8 snp\n"))}} {
		if code, _ := check(edit...); code != exitRefused {
			t.Errorf("%q passed", edit)
		}
	}

	code, stdout, stderr := tool("profiles", "-expires-ms", fmt.Sprint(time.Now().Add(time.Hour).UnixMilli()), written)
	changes := &policyChangeSet{}
	if code != exitOk || json.Unmarshal([]byte(stdout), changes) != nil || len(changes.Profiles) != 2 {
		t.Fatalf("%d %s%s", code, stdout, stderr)
	}
	first, second := changes.Profiles[0].Profile, changes.Profiles[1].Profile
	if first.Cpu != cpuSnp || first.Id != "ur-enclave-2026.12.27-1-gcp-n2d-standard-2" || len(first.Replayed) != 4 || first.Replayed[3].Events == nil ||
		first.Rtmr0 != "" || first.Endorsement != "gce" || first.Measurement != "" || first.Review != "reproduced" {
		t.Errorf("%+v", first)
	}
	if second.Cpu != cpuTdx || second.Rtmr0 != tdx.Rtmrs[0] || second.Rtmr3 != tdx.Rtmrs[3] || len(second.Replayed) != 0 || second.Mrtd != "" {
		t.Errorf("%+v", second)
	}
	if code, _, _ := tool("profiles", "-expires-ms", "1", written); code != exitRefused {
		t.Error("profiles that passed long ago were written")
	}

	// a file that any other hand wrote, even with the same values, is no file of this tool
	data, _ := os.ReadFile(written)
	for name, edited := range map[string][]byte{
		"spaces":  append(bytes.Clone(data), '\n'),
		"unknown": bytes.Replace(data, []byte(`"format": 2,`), []byte(`"format": 2, "note": "x",`), 1),
		"events":  bytes.Replace(data, []byte(`"events": []`), []byte(`"events": null`), 1),
		"format":  bytes.Replace(data, []byte(`"format": 2,`), []byte(`"format": 1,`), 1),
	} {
		if err := os.WriteFile(written, edited, 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _ := check(); code != exitRefused {
			t.Errorf("%s passed", name)
		}
	}
	for _, arguments := range [][]string{{}, {"image"}, {"rows"}, {"check"}, {"weigh", disk}} {
		if code, _, _ := tool(arguments...); code != exitUsage {
			t.Errorf("%q is not usage", arguments)
		}
	}
}
