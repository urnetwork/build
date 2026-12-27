// SPDX-License-Identifier: MPL-2.0

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"slices"
	"strings"
)

// An x86-64 PE32+ image, a UKI or the kernel inside it.
type peImage struct {
	data []byte
	// where the checksum and the certificate table's directory entry lie, which no digest covers
	checksumAt, certificatesAt int
	certificateByteCount       int
	headerByteCount            int
	sections                   []*peSection
}

type peSection struct {
	name                string
	virtualByteCount    int
	rawAt, rawByteCount int
}

func parsePe(data []byte) (*peImage, error) {
	refuse := errors.New("not an x86-64 PE32+ image")
	if len(data) < 64 || string(data[:2]) != "MZ" {
		return nil, refuse
	}
	at := int(binary.LittleEndian.Uint32(data[60:]))
	if at < 0 || len(data) < at+24 || string(data[at:at+4]) != "PE\x00\x00" || binary.LittleEndian.Uint16(data[at+4:]) != 0x8664 {
		return nil, refuse
	}
	sectionCount, optionalByteCount := int(binary.LittleEndian.Uint16(data[at+6:])), int(binary.LittleEndian.Uint16(data[at+20:]))
	optionalAt := at + 24
	sectionsAt := optionalAt + optionalByteCount
	if optionalByteCount < 112 || len(data) < sectionsAt+40*sectionCount || binary.LittleEndian.Uint16(data[optionalAt:]) != 0x20b {
		return nil, refuse
	}
	image := &peImage{data: data, checksumAt: optionalAt + 64, headerByteCount: int(binary.LittleEndian.Uint32(data[optionalAt+60:]))}
	// the certificate table is the fifth data directory
	if directoryCount := int(binary.LittleEndian.Uint32(data[optionalAt+108:])); 4 < directoryCount && 152 <= optionalByteCount {
		image.certificatesAt = optionalAt + 144
		image.certificateByteCount = int(binary.LittleEndian.Uint32(data[image.certificatesAt+4:]))
	}
	if image.headerByteCount < sectionsAt+40*sectionCount || len(data) < image.headerByteCount || len(data) < image.certificateByteCount {
		return nil, refuse
	}
	for i := range sectionCount {
		header := data[sectionsAt+40*i:]
		section := &peSection{
			name:             strings.TrimRight(string(header[:8]), "\x00"),
			virtualByteCount: int(binary.LittleEndian.Uint32(header[8:])),
			rawByteCount:     int(binary.LittleEndian.Uint32(header[16:])),
			rawAt:            int(binary.LittleEndian.Uint32(header[20:])),
		}
		if 0 < section.rawByteCount && len(data) < section.rawAt+section.rawByteCount || maxBootFileByteSize < section.virtualByteCount {
			return nil, fmt.Errorf("section %s runs past the image", section.name)
		}
		image.sections = append(image.sections, section)
	}
	return image, nil
}

// The digest that UEFI measures and that Secure Boot's list of allowed files holds (Authenticode's, as the firmware
// computes it): the headers without the checksum and the certificate table's entry, the sections in the file's order,
// and what follows them without the certificates.
func (self *peImage) authenticode(digest hash.Hash) []byte {
	digest.Write(self.data[:self.checksumAt])
	rest := self.checksumAt + 4
	if self.certificatesAt != 0 {
		digest.Write(self.data[rest:self.certificatesAt])
		rest = self.certificatesAt + 8
	}
	digest.Write(self.data[rest:self.headerByteCount])
	hashed := self.headerByteCount
	sections := slices.Clone(self.sections)
	slices.SortStableFunc(sections, func(a *peSection, b *peSection) int { return a.rawAt - b.rawAt })
	for _, section := range sections {
		if section.rawByteCount != 0 {
			digest.Write(self.data[section.rawAt : section.rawAt+section.rawByteCount])
			hashed += section.rawByteCount
		}
	}
	if end := len(self.data) - self.certificateByteCount; hashed < end {
		digest.Write(self.data[hashed:end])
	}
	return digest.Sum(nil)
}

// A section's bytes as they lie in memory, or nil where the image has none of that name: its virtual size, zeros past
// what the file gives.
func (self *peImage) section(name string) []byte {
	i := slices.IndexFunc(self.sections, func(section *peSection) bool { return section.name == name })
	if i < 0 {
		return nil
	}
	section := self.sections[i]
	content := make([]byte, section.virtualByteCount)
	if section.rawByteCount != 0 {
		copy(content, self.data[section.rawAt:section.rawAt+section.rawByteCount])
	}
	return content
}
