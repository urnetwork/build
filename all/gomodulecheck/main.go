// SPDX-License-Identifier: MPL-2.0

// Builds and starts a program with a Go module of this release, as a project
// outside our repositories does. It runs before the module's tag is pushed,
// because a pushed version can't be taken back.
//
// Our own builds can't notice what this looks for. connect and the sdk replace
// some modules (gvisor, sctp, yamux) with our versions of them, and go ignores a
// dependency's replace lines: a project that requires our module gets the public
// ones. From 2026.12.3 to 2026.12.24 no such project could build connect or the
// sdk, while every build of ours passed.
//
// The repository's files, as the release is about to commit them, become a commit
// with the release's tag in a repository of its own. An empty project then runs
// `go get <module>@<version>`, and go takes the module from there, by the same
// steps as later from GitHub. Every other module comes from where a user gets it,
// ours by the tags this release has pushed already. The project builds every
// package of the module and starts a program that opens the tunnel's network
// layer and sends data through it.
//
// Exit status 0: all of that worked. Anything else: treat the version as broken.
//
//	go -C all run ./gomodulecheck <module path> <version> <repository>
package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// The first build of a night compiles everything, which takes minutes.
	checkTimeout   = 30 * time.Minute
	programTimeout = time.Minute
	getTries       = 3
	getPause       = 10 * time.Second
)

// The program of the project outside. It is compiled against the module only.
//
//go:embed outside.go.txt
var outsideProgram string

// Owners whose modules come from their repositories, not from a module proxy.
const ownModules = "github.com/urnetwork,github.com/urfoundation"

// Every package is built for this machine, and for the two other systems that
// people run Go programs on.
var buildSystems = [][]string{nil, {"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0"}, {"GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0"}}

var majorVersion = regexp.MustCompile(`^v([0-9]+)$`)

// The build's environment has the keys of the places it publishes to. go and git
// fetch public modules here and need none of them. Only git's settings look like
// one and stay: GIT_CONFIG_KEY_0.
var (
	keyName    = regexp.MustCompile(`(?i)token|password|passphrase|secret|credential|webhook|key|username`)
	gitSetting = regexp.MustCompile(`^GIT_CONFIG_`)
)

// What the program outside gets of the build's environment, which is all it
// needs: it runs other people's modules.
var programNames = []string{"PATH", "TMPDIR", "LANG"}

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: gomodulecheck <module path> <version> <repository>")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	start := time.Now()
	result, err := check(ctx, os.Args[1], os.Args[2], os.Args[3])
	fmt.Printf("the check of %s took %s\n", os.Args[1], time.Since(start).Round(time.Second))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(result)
}

func check(ctx context.Context, module, version, repository string) (string, error) {
	dir, err := os.MkdirTemp("", "urnetwork-go-module.")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	origin := filepath.Join(dir, "origin.git")
	if err := tagCopy(ctx, repository, version, origin); err != nil {
		return "", err
	}
	env, err := outsideEnv(ctx, dir, module, origin)
	if err != nil {
		return "", err
	}
	project := filepath.Join(dir, "project")
	if err := os.Mkdir(project, 0o755); err != nil {
		return "", err
	}
	program, wants := projectProgram(module, version)
	if err := os.WriteFile(filepath.Join(project, "main.go"), []byte(program), 0o644); err != nil {
		return "", err
	}
	goRun := func(args ...string) (string, error) { return run(ctx, project, env, "go", args...) }

	if _, err := goRun("mod", "init", "outside.example/project"); err != nil {
		return "", err
	}
	if err := get(ctx, goRun, module+"/...@"+version); err != nil {
		return "", err
	}
	got, err := goRun("list", "-m", "-f", "{{.Version}}{{with .Replace}} replaced{{end}}", module)
	if err != nil {
		return "", err
	}
	if got = strings.TrimSpace(got); got != version {
		return "", fmt.Errorf("the project has %s %s, not %s", module, got, version)
	}
	built := 0
	for _, system := range buildSystems {
		goFor := func(args ...string) (string, error) {
			return run(ctx, project, append(slices.Clone(env), system...), "go", args...)
		}
		packages, err := importable(goFor, module)
		if err != nil {
			return "", err
		}
		if _, err := goFor(append([]string{"build"}, packages...)...); err != nil {
			return "", errors.Join(fmt.Errorf("for %s", cmpOr(strings.Join(system, " "), "this machine")), err)
		}
		built = max(built, len(packages))
	}
	binary := filepath.Join(dir, "program")
	if _, err := goRun("build", "-o", binary, "."); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, programTimeout)
	defer cancel()
	out, err := run(ctx, project, programEnv(project), binary)
	if err != nil {
		return "", fmt.Errorf("the program outside our repositories builds and then fails: %w", err)
	}
	if strings.TrimSpace(out) != wants {
		return "", fmt.Errorf("the program outside our repositories printed %q, not %q", strings.TrimSpace(out), wants)
	}
	return fmt.Sprintf("%s %s: %d packages build outside our repositories, and a program with them runs", module, version, built), nil
}

// tagCopy commits the repository's files as they are now, ignored ones left out,
// and gives that commit the release's tag in a new repository. The repository
// itself keeps its index, its branch and its tags.
func tagCopy(ctx context.Context, repository, version, origin string) error {
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=check", "GIT_AUTHOR_EMAIL=check@invalid",
		"GIT_COMMITTER_NAME=check", "GIT_COMMITTER_EMAIL=check@invalid")
	git := func(args ...string) (string, error) {
		out, err := run(ctx, repository, env, "git", append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
		return strings.TrimSpace(out), err
	}
	// a copy of the index knows the tracked files that .gitignore names
	index, err := git("rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return err
	}
	b, err := os.ReadFile(index)
	if err != nil {
		return err
	}
	if err := os.WriteFile(origin+".index", b, 0o644); err != nil {
		return err
	}
	env = append(env, "GIT_INDEX_FILE="+origin+".index")
	if _, err := git("add", "--all", "."); err != nil {
		return err
	}
	tree, err := git("write-tree")
	if err != nil {
		return err
	}
	commit, err := git("commit-tree", "-m", version, tree)
	if err != nil {
		return err
	}
	if _, err := git("init", "--quiet", "--bare", origin); err != nil {
		return err
	}
	_, err = git("push", "--quiet", "file://"+origin, commit+":refs/tags/"+version, commit+":refs/heads/main")
	return err
}

// outsideEnv is the environment of the project: no workspace, no flags of ours,
// none of the build's keys, and a module cache of its own, so that nothing of
// this version stays in the build machine's. What that one has already of other modules isn't downloaded
// again.
func outsideEnv(ctx context.Context, dir, module, origin string) ([]string, error) {
	out, err := run(ctx, dir, os.Environ(), "go", "env", "GOMODCACHE", "GOPROXY", "GONOPROXY", "GONOSUMDB")
	if err != nil {
		return nil, err
	}
	settings := strings.Split(out, "\n")
	if len(settings) < 4 {
		return nil, fmt.Errorf("go env: %q", out)
	}
	owned := func(patterns string) string { return strings.Trim(patterns+","+ownModules, ",") }
	env := slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return name == "GIT_DIR" || name == "GIT_INDEX_FILE" || name == "GIT_WORK_TREE" ||
			keyName.MatchString(name) && !gitSetting.MatchString(name)
	})
	owner, name := path.Split(strings.TrimSuffix(module, "/"+path.Base(module)))
	if !majorVersion.MatchString(path.Base(module)) {
		owner, name = path.Split(module)
	}
	gitSettings, err := firstGitRule(ctx, dir, origin, "https://"+owner+name)
	if err != nil {
		return nil, err
	}
	return append(env,
		"GOWORK=off", "GOFLAGS=-trimpath -modcacherw", "GO111MODULE=on",
		"GOMODCACHE="+filepath.Join(dir, "modules"),
		"GOPROXY=file://"+filepath.Join(settings[0], "cache", "download")+","+settings[1],
		"GONOPROXY="+owned(settings[2]), "GONOSUMDB="+owned(settings[3]),
		"GIT_CONFIG_NOSYSTEM=0", "GIT_CONFIG_SYSTEM="+gitSettings,
	), nil
}

// firstGitRule writes git settings that send address to origin, and returns the
// file. git takes the longest rule that matches, and of two equally long ones the
// first it reads. The file takes the place of the system's settings, which git
// reads first, and includes those after the rule. So no rule of the build or of
// the machine can send the project elsewhere.
func firstGitRule(ctx context.Context, dir, origin, address string) (string, error) {
	file := filepath.Join(dir, "gitconfig")
	settings := [][]string{{"url.file://" + origin + ".insteadOf", address}}
	// fails when the environment turns the system's settings off
	if system, err := run(ctx, dir, os.Environ(), "git", "var", "GIT_CONFIG_SYSTEM"); err == nil {
		settings = append(settings, []string{"include.path", strings.TrimSpace(system)})
	}
	for _, setting := range settings {
		if _, err := run(ctx, dir, os.Environ(), "git", "config", "--file", file, setting[0], setting[1]); err != nil {
			return "", err
		}
	}
	return file, nil
}

// programEnv is the environment of the program outside, with home as its home
// directory.
func programEnv(home string) []string {
	env := []string{"HOME=" + home}
	for _, name := range programNames {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func cmpOr(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// get downloads the module and what its packages need. A download that fails is
// tried again: a short network fault says nothing about the module.
func get(ctx context.Context, goRun func(...string) (string, error), pattern string) error {
	for try := 1; ; try++ {
		_, err := goRun("get", pattern)
		if err == nil || try == getTries {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(getPause):
		}
	}
}

// importable are the packages of the module that another module can import.
func importable(goRun func(...string) (string, error), module string) ([]string, error) {
	out, err := goRun("list", "-f", "{{if or .GoFiles .CgoFiles}}{{.Name}} {{.ImportPath}}{{end}}", module+"/...")
	if err != nil {
		return nil, err
	}
	var packages []string
	for line := range strings.Lines(out) {
		name, importPath, _ := strings.Cut(strings.TrimSpace(line), " ")
		if importPath != "" && name != "main" && !strings.Contains(importPath+"/", "/internal/") {
			packages = append(packages, importPath)
		}
	}
	if len(packages) == 0 {
		return nil, fmt.Errorf("%s has no package that another module can import", module)
	}
	return packages, nil
}

// projectProgram is the program for a module, and what it prints when it works.
// The sdk's also says the sdk's version, which a release writes into its source.
func projectProgram(module, version string) (program, prints string) {
	base, suffix := module, ""
	if last := path.Base(module); majorVersion.MatchString(last) {
		base, suffix = strings.TrimSuffix(module, "/"+last), "/"+last
	}
	program = strings.ReplaceAll(outsideProgram, "github.com/urnetwork/connect", "github.com/urnetwork/connect"+suffix)
	prints = "tunnel ok"
	if base == "github.com/urnetwork/sdk" {
		program = strings.ReplaceAll(program, `/* sdk */`, `sdk "`+module+`"`)
		program = strings.ReplaceAll(program, `/* version */ ""`, `sdk.Version + " "`)
		prints = strings.Replace(strings.TrimPrefix(version, "v"), "-", "+", 1) + " " + prints
	}
	return program, prints
}

func run(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = errors.Join(ctx.Err(), err)
		}
		return "", fmt.Errorf("%s %s: %w\n%s", filepath.Base(name), strings.Join(args[:min(len(args), 3)], " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
