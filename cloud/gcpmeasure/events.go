// SPDX-License-Identifier: MPL-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"unicode/utf16"
	"unicode/utf8"
)

// What the image's boot measures, and in which registers. Every event below comes from the image or is a fixed text of
// UEFI's, so its digest is known without a machine:
//
//	PCR 4    "Calling EFI Application from Boot Option", the separator, the boot file (Authenticode), the kernel inside
//	         it, which systemd's stub starts as an EFI program of its own
//	PCR 5    the separator, the disk's partition table, "Exit Boot Services Invocation" and its success
//	PCR 9    the kernel's command line (UTF-16 with its end) and the initrd, measured by the kernel's own EFI stub
//	PCR 11   systemd's stub: each section of the boot file it uses, its name with a zero and then its bytes
//	PCR 15   nothing: the guest measures its keys into it, after everything else
//
// An SEV-SNP machine of Google's has them in its vTPM's SHA-256 bank. A TDX machine has the same events in SHA-384:
// PCR 2 to 6 in RTMR1 and PCR 8 to 15 in RTMR2, in the order in which they happen; RTMR3 stays zero.
//
// What the documents leave open is which of the optional events a given firmware, stub and kernel measure. So the tool
// doesn't assume it: bootOrders lists the orders that the published sources allow, and a boot recorded on a real machine
// says which one it was. A register that equals the digest of one order proves that order, since nobody finds another
// list of events with the same digest. A register that fits none is refused, and no row is written.

// UEFI's fixed events (TCG PC Client Platform Firmware Profile, 10.4).
const (
	eventCallingBoot  = "Calling EFI Application from Boot Option"
	eventExitCalled   = "Exit Boot Services Invocation"
	eventExitReturned = "Exit Boot Services Returned with Success"
)

var eventSeparator = []byte{0, 0, 0, 0}

// The boot file's sections that systemd's stub measures, in its order (systemd's src/fundamental/uki.h). .pcrsig is
// signed over the others and is never measured.
var measuredSections = []string{".linux", ".osrel", ".cmdline", ".initrd", ".ucode", ".splash", ".dtb", ".uname", ".sbat", ".pcrpkey"}

// Sections whose presence would make the stub measure more than this tool knows.
var unknownSections = []string{".profile", ".dtbauto", ".hwids", ".efifw"}

// One hash algorithm of a register: the vTPM's bank or a TD's.
type registerHash struct {
	name string
	new  func() hash.Hash
}

var (
	pcrHash  = registerHash{name: "sha256", new: sha256.New}
	rtmrHash = registerHash{name: "sha384", new: sha512.New384}
)

func (self registerHash) digest(data []byte) []byte {
	digest := self.new()
	digest.Write(data)
	return digest.Sum(nil)
}

// The register that events extend, from zeros.
func (self registerHash) extend(events [][]byte) []byte {
	register := make([]byte, self.new().Size())
	for _, event := range events {
		digest := self.new()
		digest.Write(register)
		digest.Write(event)
		register = digest.Sum(nil)
	}
	return register
}

// What the image itself gives to its measurements.
type bootImage struct {
	disk   *bootDisk
	uki    *peImage
	kernel *peImage
	// the kernel's command line as the stub hands it over, and the initrd
	loadOptions []byte
	initrd      []byte
}

func readBootImage(disk *bootDisk) (*bootImage, error) {
	uki, err := parsePe(disk.uki)
	if err != nil {
		return nil, fmt.Errorf("the boot file: %w", err)
	}
	for _, name := range unknownSections {
		if uki.section(name) != nil {
			return nil, fmt.Errorf("the boot file has a section %s, whose measurement this tool doesn't know", name)
		}
	}
	if uki.section(".pcrsig") != nil || uki.section(".pcrpkey") != nil {
		return nil, errors.New("the boot file carries PCR signatures, which the stub adds to the initrd")
	}
	kernel, err := parsePe(uki.section(".linux"))
	if err != nil {
		return nil, fmt.Errorf("the boot file's kernel: %w", err)
	}
	loadOptions, err := loadOptionsOf(uki.section(".cmdline"))
	if err != nil {
		return nil, err
	}
	initrd := uki.section(".initrd")
	if len(initrd) == 0 {
		return nil, errors.New("the boot file has no initrd")
	}
	return &bootImage{disk: disk, uki: uki, kernel: kernel, loadOptions: loadOptions, initrd: initrd}, nil
}

// The command line as systemd's stub hands it to the kernel: the spaces around it cut, control characters made spaces,
// in UTF-16 with its end.
func loadOptionsOf(commandLine []byte) ([]byte, error) {
	commandLine = bytes.TrimRight(commandLine, "\x00")
	if len(commandLine) == 0 || !utf8.Valid(commandLine) || bytes.IndexByte(commandLine, 0) >= 0 {
		return nil, errors.New("the boot file's command line is empty or no text")
	}
	line := bytes.TrimFunc(bytes.Map(func(r rune) rune {
		if r < ' ' {
			return ' '
		}
		return r
	}, commandLine), func(r rune) bool { return r == ' ' })
	encoded := []byte{}
	for _, unit := range append(utf16.Encode([]rune(string(line))), 0) {
		encoded = binary.LittleEndian.AppendUint16(encoded, unit)
	}
	return encoded, nil
}

// One order of the optional events. The zero value is none of them.
type bootOrder struct {
	// where "Calling EFI Application" lies: 0 nowhere, 1 before the separator, 2 after it
	calling int
	// how many separators the register holds: PCR 4 one, a TD's one or one for each PCR
	separators int
	partitions bool
	kernel     bool
	// 0 none, 1 the call, 2 the call and its success
	exits int
	// 0 none, 1 before the initrd, 2 after it
	options int
	// 0 none, 1 as it is, 2 filled up to four bytes, as the stub joins several
	initrd int
}

type bootOrders []bootOrder

// Every order of what the firmware and the stub measure before the kernel runs (PCR 4, or RTMR1).
func firmwareOrders(isTd bool) bootOrders {
	orders := bootOrders{}
	for _, kernel := range []bool{true, false} {
		for _, calling := range []int{1, 2, 0} {
			if !isTd {
				orders = append(orders, bootOrder{calling: calling, separators: 1, kernel: kernel})
				continue
			}
			for _, separators := range []int{1, 5, 2, 3, 4, 0} {
				for _, partitions := range []bool{true, false} {
					for _, exits := range []int{2, 1, 0} {
						orders = append(orders, bootOrder{calling: calling, separators: separators, partitions: partitions, kernel: kernel, exits: exits})
					}
				}
			}
		}
	}
	return orders
}

// Every order of what the kernel's EFI stub measures (PCR 9, or RTMR2 after the sections). RTMR2 holds whatever else the
// stub was given too, and a list with more in it fits no order. PCR 9 has only the kernel's own two events, so there
// both are asked for: a command line or an initrd that a host slipped in shows in nothing else that the row lists.
func kernelOrders(isTd bool) bootOrders {
	orders := bootOrders{}
	for _, options := range []int{1, 2, 0} {
		for _, initrd := range []int{1, 2, 0} {
			if !isTd && (options == 0 || initrd == 0) {
				continue
			}
			orders = append(orders, bootOrder{options: options, initrd: initrd})
		}
	}
	return orders
}

// The events of PCR 4, or of RTMR1 for a TD.
func (self *bootImage) firmwareEvents(algorithm registerHash, order bootOrder) [][]byte {
	events := [][]byte{}
	calling := algorithm.digest([]byte(eventCallingBoot))
	if order.calling == 1 {
		events = append(events, calling)
	}
	for range order.separators {
		events = append(events, algorithm.digest(eventSeparator))
	}
	if order.calling == 2 {
		events = append(events, calling)
	}
	if order.partitions {
		events = append(events, algorithm.digest(self.disk.gptEvent))
	}
	events = append(events, self.uki.authenticode(algorithm.new()))
	if order.kernel {
		events = append(events, self.kernel.authenticode(algorithm.new()))
	}
	if 1 <= order.exits {
		events = append(events, algorithm.digest([]byte(eventExitCalled)))
	}
	if 2 <= order.exits {
		events = append(events, algorithm.digest([]byte(eventExitReturned)))
	}
	return events
}

// The events of PCR 11: the boot file's sections.
func (self *bootImage) sectionEvents(algorithm registerHash) [][]byte {
	events := [][]byte{}
	for _, name := range measuredSections {
		if content := self.uki.section(name); content != nil {
			events = append(events, algorithm.digest(append([]byte(name), 0)), algorithm.digest(content))
		}
	}
	return events
}

// The events of PCR 9.
func (self *bootImage) kernelEvents(algorithm registerHash, order bootOrder) [][]byte {
	events := [][]byte{}
	options := algorithm.digest(self.loadOptions)
	if order.options == 1 {
		events = append(events, options)
	}
	switch order.initrd {
	case 1:
		events = append(events, algorithm.digest(self.initrd))
	case 2:
		events = append(events, algorithm.digest(append(bytes.Clone(self.initrd), make([]byte, (4-len(self.initrd)%4)%4)...)))
	}
	if order.options == 2 {
		events = append(events, options)
	}
	return events
}

// The events whose register is the recorded one, or an error with what the likeliest order gives.
func (self bootOrders) find(algorithm registerHash, name string, recorded string, events func(order bootOrder) [][]byte) ([][]byte, error) {
	for _, order := range self {
		if found := events(order); 0 < len(found) && hex.EncodeToString(algorithm.extend(found)) == recorded {
			return found, nil
		}
	}
	return nil, fmt.Errorf("%s is %s on the machine, and no known order of this image's events gives it; the likeliest gives %s, from %s",
		name, recorded, hex.EncodeToString(algorithm.extend(events(self[0]))), hexEvents(events(self[0])))
}

func hexEvents(events [][]byte) []string {
	texts := []string{}
	for _, event := range events {
		texts = append(texts, hex.EncodeToString(event))
	}
	return texts
}

// The vTPM's registers of one recorded boot, each with its events: PCR 4, 9, 11 and the binding's own, without one.
func (self *bootImage) pcrs(recorded map[string]string) ([]*replayedRegister, error) {
	firmware, err := firmwareOrders(false).find(pcrHash, "PCR 4", recorded["pcr4"], func(order bootOrder) [][]byte { return self.firmwareEvents(pcrHash, order) })
	if err != nil {
		return nil, err
	}
	kernel, err := kernelOrders(false).find(pcrHash, "PCR 9", recorded["pcr9"], func(order bootOrder) [][]byte { return self.kernelEvents(pcrHash, order) })
	if err != nil {
		return nil, err
	}
	sections, err := bootOrders{{}}.find(pcrHash, "PCR 11", recorded["pcr11"], func(bootOrder) [][]byte { return self.sectionEvents(pcrHash) })
	if err != nil {
		return nil, err
	}
	return []*replayedRegister{
		{Register: "pcr4", Events: hexEvents(firmware)},
		{Register: "pcr9", Events: hexEvents(kernel)},
		{Register: "pcr11", Events: hexEvents(sections)},
		{Register: "pcr15", Events: []string{}},
	}, nil
}

// Whether a TD's RTMR1 and RTMR2 follow from this image, and RTMR3 is empty. RTMR0 holds the machine's own firmware
// settings, which no image shows.
func (self *bootImage) checkRtmrs(recorded []string) error {
	if len(recorded) != 4 || recorded[3] != hex.EncodeToString(make([]byte, rtmrHash.new().Size())) {
		return errors.New("the boot doesn't show four RTMRs with the last one empty")
	}
	if _, err := firmwareOrders(true).find(rtmrHash, "RTMR1", recorded[1], func(order bootOrder) [][]byte { return self.firmwareEvents(rtmrHash, order) }); err != nil {
		return err
	}
	_, err := kernelOrders(true).find(rtmrHash, "RTMR2", recorded[2], func(order bootOrder) [][]byte {
		return append(self.sectionEvents(rtmrHash), self.kernelEvents(rtmrHash, order)...)
	})
	return err
}
