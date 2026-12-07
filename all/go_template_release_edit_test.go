// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The gobind template the sdk embeds (sdk/build/cmd/gobind), as it imports glog.
const gobindCallbackTemplate = `// Code written by sdk/build/cmd/gobind. DO NOT EDIT.

package main

import "C"

import "github.com/urnetwork/glog"

//export callbackExceptionThrown
func callbackExceptionThrown(stack *C.char) {
	glog.Errorf("[callback]a callback threw: %s", C.GoString(stack))
}
`

// The sdk's gobind writes callback_exception_android.go.txt into the android
// binding, so the template is Go source the release builds. The release left
// its glog import unversioned, the bind resolved github.com/urnetwork/glog
// from the module proxy beside glog/v2026, and from 2026.12.5 on libgojni.so
// linked both and panicked at load. Run the sdk/build and sdk stages' module
// edits from run.sh, in run.sh's order, on a toy of the sdk's layout.
func TestSdkReleaseVersionsTheGobindTemplateImport(t *testing.T) {
	root := t.TempDir()
	template := filepath.Join("build", "cmd", "gobind", "callback_exception_android.go.txt")
	writeFixtureFiles(t, root, map[string]string{
		"go.mod": "module github.com/urnetwork/sdk\n\ngo 1.27.4\n\n" +
			"require github.com/urnetwork/glog v0.0.0\n\n" +
			"replace github.com/urnetwork/glog => ../glog\n",
		"sdk.go": "package sdk\n\nimport \"github.com/urnetwork/glog\"\n\nvar _ = glog.Infof\n",
		"build/go.mod": "module github.com/urnetwork/sdk/build\n\ngo 1.27.4\n\n" +
			"require github.com/urnetwork/sdk v0.0.0\n\n" +
			"require github.com/urnetwork/glog v0.0.0 // indirect\n\n" +
			"replace github.com/urnetwork/sdk => ..\n\n" +
			"replace github.com/urnetwork/glog => ../../glog\n",
		"build/cmd/gobind/main.go": "package main\n\nimport _ \"embed\"\n\n//go:embed callback_exception_android.go.txt\nvar callbackExceptionGo string\n\nfunc main() {}\n",
		template:                   gobindCallbackTemplate,
	})

	runReleaseModuleEdits(t, filepath.Join(root, "build"), runStageModuleEdits(t, "(cd $BUILD_HOME/sdk/build &&\n", "sdk build edit"))
	runReleaseModuleEdits(t, root, runStageModuleEdits(t, "(cd $BUILD_HOME/sdk &&\n    go_mod_edit_module github.com/urnetwork/sdk &&", "sdk edit"))

	released := readFixtureFile(t, filepath.Join(root, template))
	if strings.Contains(released, "\"github.com/urnetwork/glog\"") || strings.Count(released, "import \"github.com/urnetwork/glog/v2026\"") != 1 {
		t.Fatalf("the released gobind template does not import glog/v2026 once, so the android binding links a second glog:\n%s", released)
	}
	if want := strings.Replace(gobindCallbackTemplate, "\"github.com/urnetwork/glog\"", "\"github.com/urnetwork/glog/v2026\"", 1); released != want {
		t.Errorf("the release edit changed more of the template than its import:\n%s", released)
	}
	if sdk := readFixtureFile(t, filepath.Join(root, "sdk.go")); !strings.Contains(sdk, "import \"github.com/urnetwork/glog/v2026\"") {
		t.Errorf("the released sdk does not import glog/v2026:\n%s", sdk)
	}
}

// Go source kept under a second extension (*.go.*) is rewritten like Go source
// by both helpers, and so are Makefiles; prose and data that merely quote a
// module path are left alone.
func TestGoEditRequireRewritesGoSourceTemplates(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"glog.go":                "package x\n\nimport \"github.com/urnetwork/glog\"\n",
		"gen/binding.go.txt":     "package main\n\nimport (\n\t\"github.com/urnetwork/glog\"\n\t\"github.com/urnetwork/connect/protocol\"\n)\n",
		"gen/client.go.tmpl":     "package {{.Package}}\n\nimport \"github.com/urnetwork/connect\"\n",
		"Makefile":               "bind:\n\tgomobile bind \"github.com/urnetwork/connect\"\n",
		"README.md":              "Import \"github.com/urnetwork/glog\" and \"github.com/urnetwork/connect\".\n",
		"evidence/manifest.json": "{\"module\": \"github.com/urnetwork/connect\", \"log\": \"github.com/urnetwork/glog\"}\n",
	}
	writeFixtureFiles(t, root, files)
	harness := `
set -eu
GO_MOD_SUFFIX=/v2026
BUILD_SED="$1"
eval "$2"
eval "$3"
go_edit_require github.com/urnetwork/glog
go_edit_require_subpackages github.com/urnetwork/connect
`
	command := exec.Command(
		"zsh", "-c", harness, "go-template-release-edit-test",
		buildSed(t),
		runFunction(t, "go_edit_require"),
		runFunction(t, "go_edit_require_subpackages"),
	)
	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("release require edits failed: %v\n%s", err, output)
	}
	for name, want := range map[string]string{
		"glog.go":            "package x\n\nimport \"github.com/urnetwork/glog/v2026\"\n",
		"gen/binding.go.txt": "package main\n\nimport (\n\t\"github.com/urnetwork/glog/v2026\"\n\t\"github.com/urnetwork/connect/v2026/protocol\"\n)\n",
		"gen/client.go.tmpl": "package {{.Package}}\n\nimport \"github.com/urnetwork/connect/v2026\"\n",
		"Makefile":           "bind:\n\tgomobile bind \"github.com/urnetwork/connect/v2026\"\n",
		// unchanged
		"README.md":              files["README.md"],
		"evidence/manifest.json": files["evidence/manifest.json"],
	} {
		if got := readFixtureFile(t, filepath.Join(root, name)); got != want {
			t.Errorf("%s after the release edits:\n%s\nwant:\n%s", name, got, want)
		}
	}
}
