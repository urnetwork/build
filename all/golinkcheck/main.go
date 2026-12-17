// SPDX-License-Identifier: MPL-2.0

// Refuses release artifacts in which one Go program links a URnetwork module
// twice: the same module path with and without a /vN major version element,
// or at two different ones, such as github.com/urnetwork/glog beside
// github.com/urnetwork/glog/v2026. Each copy runs its own package init, and a
// second copy of glog registers its flags again and panics as the library
// loads, before any app code runs (2026.12.6 Android, "flag redefined:
// log_dir").
//
// Arguments are files and directories, which are walked. A zip archive (aar,
// apk, aab, ipa, zip) is read entry by entry, one level deep. Every Go
// program found is checked on its own: an executable, a shared library, a
// c-archive (gomobile's apple frameworks, thin or fat) or a wasm module. Its
// module list is the module info the go command links into every program,
// found between its sentinels in the raw bytes. `go version -m` reads the
// same text, but only from executables and shared libraries.
//
// An argument in which no Go program is found fails, so a wrong path or an
// unreadable format can never pass. Exit status 1 refuses, 2 is a usage error.
//
//	go -C all run ./golinkcheck <artifact>...
package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The go command links module info between these sentinels in every build
// mode (cmd/go/internal/modload infoStart and infoEnd).
var (
	modInfoStart = []byte{0x30, 0x77, 0xaf, 0x0c, 0x92, 0x74, 0x08, 0x02, 0x41, 0xe1, 0xc1, 0x07, 0xe6, 0xd6, 0x18, 0xe6}
	modInfoEnd   = []byte{0xf9, 0x32, 0x43, 0x31, 0x86, 0x18, 0x20, 0x72, 0x00, 0x82, 0x42, 0x10, 0x41, 0x16, 0xd8, 0xf2}
)

// Module info is tens of KiB. A start sentinel with no end this close is not
// module info the go command wrote.
const maxModInfoLength = 4 * 1024 * 1024

// Owners of the modules a release renames to their /vN paths.
var urnetworkModulePrefixes = []string{"github.com/urnetwork/", "github.com/urfoundation/"}

var majorVersionElement = regexp.MustCompile(`^v[0-9]+$`)

var zipMagic = []byte("PK\x03\x04")

// A module a program links, as its module info lists it.
type linkedModule struct {
	path    string
	version string
	// the replacement, "=> path version", or empty
	replace string
}

// One Go program in an artifact. source names the file, or archive!entry.
type goProgram struct {
	source        string
	linkedModules []linkedModule
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: golinkcheck <artifact>...")
		os.Exit(2)
	}
	refused := false
	for _, artifactPath := range os.Args[1:] {
		programs, err := artifactPrograms(artifactPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "golinkcheck: %s: %v\n", artifactPath, err)
			refused = true
			continue
		}
		if len(programs) == 0 {
			fmt.Fprintf(os.Stderr, "golinkcheck: %s: no Go program found\n", artifactPath)
			refused = true
			continue
		}
		for _, program := range programs {
			duplicates := duplicateModules(program.linkedModules)
			if len(duplicates) == 0 {
				fmt.Printf("golinkcheck: %s: each URnetwork module linked once\n", program.source)
				continue
			}
			refused = true
			for _, modules := range duplicates {
				fmt.Fprintf(os.Stderr, "golinkcheck: %s links one module at %d paths, so its package init runs %d times:\n", program.source, len(modules), len(modules))
				for _, module := range modules {
					fmt.Fprintf(os.Stderr, "\t%s %s%s\n", module.path, module.version, module.replace)
				}
			}
		}
	}
	if refused {
		os.Exit(1)
	}
}

// The Go programs in a file or a directory tree.
func artifactPrograms(artifactPath string) ([]*goProgram, error) {
	// the walk does not follow links, so start from the target of one
	resolvedPath, err := filepath.EvalSymlinks(artifactPath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(resolvedPath)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return filePrograms(resolvedPath)
	}
	programs := []*goProgram{}
	err = filepath.WalkDir(resolvedPath, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// a framework's symlinks name files the walk reaches by their real path
		if !entry.Type().IsRegular() {
			return nil
		}
		pathPrograms, err := filePrograms(path)
		if err != nil {
			return err
		}
		programs = append(programs, pathPrograms...)
		return nil
	})
	return programs, err
}

// The Go programs in one file, or in each entry of a zip archive.
func filePrograms(path string) ([]*goProgram, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	magic := make([]byte, len(zipMagic))
	if _, err := io.ReadFull(file, magic); err != nil || !bytes.Equal(magic, zipMagic) {
		data := make([]byte, info.Size())
		if _, err := file.ReadAt(data, 0); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return dataPrograms(path, data)
	}
	// an apk or a bundle is hundreds of MiB: read one entry at a time
	archive, err := zip.NewReader(file, info.Size())
	if err != nil {
		return nil, fmt.Errorf("%s: unreadable zip: %w", path, err)
	}
	programs := []*goProgram{}
	for _, entry := range archive.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		entryData, err := func() ([]byte, error) {
			reader, err := entry.Open()
			if err != nil {
				return nil, err
			}
			defer reader.Close()
			return io.ReadAll(reader)
		}()
		if err != nil {
			return nil, fmt.Errorf("%s!%s: %w", path, entry.Name, err)
		}
		entryPrograms, err := dataPrograms(path+"!"+entry.Name, entryData)
		if err != nil {
			return nil, err
		}
		programs = append(programs, entryPrograms...)
	}
	return programs, nil
}

// One program per distinct module info in data. A c-archive holds the same
// module info more than once, and a fat binary once per architecture.
func dataPrograms(source string, data []byte) ([]*goProgram, error) {
	programs := []*goProgram{}
	seenModInfos := map[string]bool{}
	for offset := 0; ; {
		start := bytes.Index(data[offset:], modInfoStart)
		if start < 0 {
			return programs, nil
		}
		textStart := offset + start + len(modInfoStart)
		window := data[textStart:min(len(data), textStart+maxModInfoLength)]
		length := bytes.Index(window, modInfoEnd)
		if length < 0 {
			return nil, fmt.Errorf("%s: Go module info has no end", source)
		}
		modInfo := string(window[:length])
		offset = textStart + length + len(modInfoEnd)
		if seenModInfos[modInfo] {
			continue
		}
		seenModInfos[modInfo] = true
		linkedModules, err := parseModInfo(modInfo)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", source, err)
		}
		programs = append(programs, &goProgram{source: source, linkedModules: linkedModules})
	}
}

// The main module (mod) and the dependencies (dep) of module info text, each
// with the replacement (=>) the line after it names. Other lines (path, build,
// and any a later go command adds) do not name linked modules.
func parseModInfo(modInfo string) ([]linkedModule, error) {
	linkedModules := []linkedModule{}
	for _, line := range strings.Split(modInfo, "\n") {
		fields := strings.Split(line, "\t")
		switch fields[0] {
		case "mod", "dep":
			if len(fields) < 3 || fields[1] == "" {
				return nil, fmt.Errorf("malformed Go module info line %q", line)
			}
			linkedModules = append(linkedModules, linkedModule{path: fields[1], version: fields[2]})
		case "=>":
			if len(fields) < 3 || len(linkedModules) == 0 {
				return nil, fmt.Errorf("malformed Go module info line %q", line)
			}
			linkedModules[len(linkedModules)-1].replace = " => " + fields[1] + " " + fields[2]
		}
	}
	if len(linkedModules) == 0 {
		return nil, errors.New("Go module info names no module")
	}
	return linkedModules, nil
}

// Each group of URnetwork modules that are one module at different major
// version paths, in path order.
func duplicateModules(linkedModules []linkedModule) [][]linkedModule {
	keyModules := map[string][]linkedModule{}
	for _, module := range linkedModules {
		owned := false
		for _, prefix := range urnetworkModulePrefixes {
			owned = owned || strings.HasPrefix(module.path, prefix)
		}
		if !owned {
			continue
		}
		// the path without its /vN elements; host, owner and repository stay
		elements := strings.Split(module.path, "/")
		keyElements := []string{}
		for i, element := range elements {
			if 3 <= i && majorVersionElement.MatchString(element) {
				continue
			}
			keyElements = append(keyElements, element)
		}
		key := strings.Join(keyElements, "/")
		keyModules[key] = append(keyModules[key], module)
	}
	duplicates := [][]linkedModule{}
	for _, modules := range keyModules {
		if len(modules) < 2 {
			continue
		}
		sort.Slice(modules, func(i int, j int) bool {
			return modules[i].path < modules[j].path
		})
		duplicates = append(duplicates, modules)
	}
	sort.Slice(duplicates, func(i int, j int) bool {
		return duplicates[i][0].path < duplicates[j][0].path
	})
	return duplicates
}
