// SPDX-License-Identifier: MPL-2.0

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// The raw disk as the firmware reads it: a GPT, whose EFI system partition holds the one boot file on a FAT volume.
// sidecar's enclave/image/verify-built-uki.py checks a build's disk in depth; this reads the bytes the machine measures.

// GPT's identifiers and the sizes of its structures (UEFI 2.10, 5.3).
const (
	gptSignature       = "EFI PART"
	gptHeaderByteCount = 92
	diskSectorSize     = 512
)

// The EFI system partition's type, as the disk stores a GUID.
var espType = efiGuid("c12a7328-f81f-11d2-ba4b-00a0c93ec93b")

// The most partition entries and bytes of one read, past every image we build.
const (
	maxGptEntryCount    = 1024
	maxBootFileByteSize = 1 << 30
)

// The one boot file's path, each part in FAT's short form.
var bootPath = []string{"EFI        ", "BOOT       ", "BOOTX64 EFI"}

// What a disk holds of the boot.
type bootDisk struct {
	// The partition table as the firmware measures it (UEFI_GPT_DATA): the header, the count of entries in use, and
	// those entries.
	gptEvent []byte
	// The boot file, a unified kernel image.
	uki []byte
}

// A GUID's bytes as EFI stores it: its first three parts little-endian.
func efiGuid(text string) []byte {
	raw := make([]byte, 0, 16)
	for i, part := range strings.Split(text, "-") {
		value := []byte{}
		for j := 0; j < len(part); j += 2 {
			var b byte
			fmt.Sscanf(part[j:j+2], "%02x", &b)
			value = append(value, b)
		}
		if i < 3 {
			slices.Reverse(value)
		}
		raw = append(raw, value...)
	}
	return raw
}

func readAt(source io.ReaderAt, offset int64, byteCount int64) ([]byte, error) {
	data := make([]byte, byteCount)
	if _, err := source.ReadAt(data, offset); err != nil {
		return nil, fmt.Errorf("reading %d bytes at %d: %w", byteCount, offset, err)
	}
	return data, nil
}

func readBootDisk(source io.ReaderAt) (*bootDisk, error) {
	header, err := readAt(source, diskSectorSize, gptHeaderByteCount)
	if err != nil {
		return nil, err
	}
	if string(header[:8]) != gptSignature || binary.LittleEndian.Uint32(header[12:]) != gptHeaderByteCount {
		return nil, errors.New("the disk has no GPT of 512-byte sectors")
	}
	entriesAt := int64(binary.LittleEndian.Uint64(header[72:])) * diskSectorSize
	entryCount := int64(binary.LittleEndian.Uint32(header[80:]))
	entrySize := int64(binary.LittleEndian.Uint32(header[84:]))
	if entriesAt <= 0 || entryCount == 0 || maxGptEntryCount < entryCount || entrySize < 128 || 4096 < entrySize {
		return nil, errors.New("the disk's GPT names its entries out of form")
	}
	entries, err := readAt(source, entriesAt, entryCount*entrySize)
	if err != nil {
		return nil, err
	}
	used := []byte{}
	usedCount := uint64(0)
	espStart, espEnd := int64(0), int64(0)
	for entry := range slices.Chunk(entries, int(entrySize)) {
		if bytes.Equal(entry[:16], make([]byte, 16)) {
			continue
		}
		used = append(used, entry...)
		usedCount += 1
		if bytes.Equal(entry[:16], espType) {
			if espStart != 0 {
				return nil, errors.New("the disk has two EFI system partitions")
			}
			espStart = int64(binary.LittleEndian.Uint64(entry[32:])) * diskSectorSize
			espEnd = (int64(binary.LittleEndian.Uint64(entry[40:])) + 1) * diskSectorSize
		}
	}
	if espStart <= 0 || espEnd <= espStart {
		return nil, errors.New("the disk has no EFI system partition")
	}
	uki, err := readFatFile(io.NewSectionReader(source, espStart, espEnd-espStart), bootPath)
	if err != nil {
		return nil, fmt.Errorf("the EFI system partition: %w", err)
	}
	gptEvent := binary.LittleEndian.AppendUint64(slices.Clone(header), usedCount)
	return &bootDisk{gptEvent: append(gptEvent, used...), uki: uki}, nil
}

// A FAT volume's geometry, FAT12 to FAT32 by its count of clusters.
type fatVolume struct {
	source        io.ReaderAt
	sectorSize    int64
	clusterSize   int64
	fatAt         int64
	fatByteCount  int64
	rootAt        int64
	rootByteCount int64
	dataAt        int64
	clusterCount  int64
	bits          int64
	rootCluster   int64
	fat           []byte
}

func readFatFile(source io.ReaderAt, path []string) ([]byte, error) {
	boot, err := readAt(source, 0, 512)
	if err != nil {
		return nil, err
	}
	u16 := func(at int) int64 { return int64(binary.LittleEndian.Uint16(boot[at:])) }
	u32 := func(at int) int64 { return int64(binary.LittleEndian.Uint32(boot[at:])) }
	volume := &fatVolume{source: source, sectorSize: u16(11)}
	if boot[510] != 0x55 || boot[511] != 0xaa || !slices.Contains([]int64{512, 1024, 2048, 4096}, volume.sectorSize) || boot[13] == 0 || boot[16] == 0 {
		return nil, errors.New("not a FAT volume")
	}
	volume.clusterSize = int64(boot[13]) * volume.sectorSize
	fatSectors, sectors := u16(22), u16(19)
	if fatSectors == 0 {
		fatSectors = u32(36)
	}
	if sectors == 0 {
		sectors = u32(32)
	}
	volume.fatAt = u16(14) * volume.sectorSize
	volume.fatByteCount = fatSectors * volume.sectorSize
	volume.rootAt = volume.fatAt + int64(boot[16])*volume.fatByteCount
	volume.rootByteCount = (u16(17)*32 + volume.sectorSize - 1) / volume.sectorSize * volume.sectorSize
	volume.dataAt = volume.rootAt + volume.rootByteCount
	volume.clusterCount = (sectors*volume.sectorSize - volume.dataAt) / volume.clusterSize
	switch {
	case volume.clusterCount <= 0:
		return nil, errors.New("a FAT volume without clusters")
	case volume.clusterCount < 4085:
		volume.bits = 12
	case volume.clusterCount < 65525:
		volume.bits = 16
	default:
		volume.bits, volume.rootCluster = 32, u32(44)
	}
	if volume.fatByteCount*8 < (volume.clusterCount+2)*volume.bits {
		return nil, errors.New("a FAT volume whose table is too short")
	}
	if volume.fat, err = readAt(source, volume.fatAt, volume.fatByteCount); err != nil {
		return nil, err
	}
	var folder []byte
	if volume.bits == 32 {
		folder, err = volume.chain(volume.rootCluster, -1)
	} else {
		folder, err = readAt(source, volume.rootAt, volume.rootByteCount)
	}
	if err != nil {
		return nil, err
	}
	for i, name := range path {
		isFile := i == len(path)-1
		entry := fatEntry(folder, name, isFile)
		if entry == nil {
			return nil, fmt.Errorf("no %q", strings.TrimSpace(name))
		}
		cluster := int64(binary.LittleEndian.Uint16(entry[20:]))<<16 | int64(binary.LittleEndian.Uint16(entry[26:]))
		byteCount := int64(-1)
		if isFile {
			byteCount = int64(binary.LittleEndian.Uint32(entry[28:]))
		}
		if folder, err = volume.chain(cluster, byteCount); err != nil {
			return nil, fmt.Errorf("%q: %w", strings.TrimSpace(name), err)
		}
	}
	return folder, nil
}

// The folder's entry of a short name, or nil: a file's or a folder's, never a deleted one, a long name's part or the
// volume's label.
func fatEntry(folder []byte, name string, isFile bool) []byte {
	const attributeFolder, attributeLabel = 0x10, 0x08
	for entry := range slices.Chunk(folder, 32) {
		if len(entry) < 32 || entry[0] == 0 {
			return nil
		}
		if entry[0] != 0xe5 && entry[11]&attributeLabel == 0 && (entry[11]&attributeFolder == 0) == isFile && string(entry[:11]) == name {
			return entry
		}
	}
	return nil
}

func (self *fatVolume) next(cluster int64) int64 {
	switch self.bits {
	case 12:
		pair := int64(binary.LittleEndian.Uint16(self.fat[cluster*3/2:]))
		if cluster%2 == 1 {
			return pair >> 4
		}
		return pair & 0xfff
	case 16:
		return int64(binary.LittleEndian.Uint16(self.fat[cluster*2:]))
	}
	return int64(binary.LittleEndian.Uint32(self.fat[cluster*4:])) & 0x0fffffff
}

// The bytes of a chain from cluster on: byteCount of them, or all for -1. A chain that runs into itself ends at the
// volume's count of clusters.
func (self *fatVolume) chain(cluster int64, byteCount int64) ([]byte, error) {
	if maxBootFileByteSize < byteCount {
		return nil, fmt.Errorf("%d bytes are past every boot file", byteCount)
	}
	data := []byte{}
	for step := int64(0); byteCount < 0 || int64(len(data)) < byteCount; step += 1 {
		if cluster < 2 || self.clusterCount+2 <= cluster || self.clusterCount < step || maxBootFileByteSize < int64(len(data)) {
			return nil, errors.New("its chain of clusters is broken")
		}
		content, err := readAt(self.source, self.dataAt+(cluster-2)*self.clusterSize, self.clusterSize)
		if err != nil {
			return nil, err
		}
		data = append(data, content...)
		cluster = self.next(cluster)
		if end := int64(1)<<min(self.bits, 28) - 8; byteCount < 0 && end <= cluster {
			return data, nil
		}
	}
	return data[:byteCount], nil
}
