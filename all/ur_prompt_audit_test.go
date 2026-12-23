// The audit of what a release's ur says to a model is kept with the release (sidecar DESIGN-COMPUTE §42.19, HSTR-15).
package allbuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The audit's step of run.sh over a make that keeps report, or none where it is empty.
func runUrPromptAudit(t *testing.T, report string, overrides ...string) componentResult {
	t.Helper()
	region := componentRegion(t, "UR_PROMPT_AUDIT=", `builder_message "ur prompt audit `)
	setup := `mkdir -p "$BUILD_HOME/sidecar" "$BUILD_OUT"
make() {
    [[ "$PWD" == "$BUILD_HOME/sidecar" && $# == 3 && "$1" == release-audit && "$2" == "RELEASE=0.0.0-123" ]] || return 41
    record_component_step prompt-audit || return $?
    local output="${3#RELEASE_AUDIT=}"
    [[ "$output" == "$BUILD_OUT/ur-prompt-audit-0.0.0-123.json" && ! -e "$output" ]] || return 42
    printf '%s' "` + report + `" > "$output"
}
printf 'an earlier attempt' > "$BUILD_OUT/ur-prompt-audit-0.0.0-123.json"
`
	return runComponent(t, region, setup, overrides...)
}

func TestUrPromptAuditIsKeptWithTheRelease(t *testing.T) {
	const asset = "asset:ur-prompt-audit-0.0.0-123.json"
	kept := runUrPromptAudit(t, "report")
	if kept.exitCode != 0 || stepCount(kept.events, "prompt-audit") != 1 || stepCount(kept.events, asset) != 1 ||
		strings.Index(kept.events, asset) < strings.Index(kept.events, "prompt-audit") {
		t.Fatalf("the release does not keep its prompt audit: %+v", kept)
	}
	for name, failed := range map[string]componentResult{
		"no report": runUrPromptAudit(t, ""), "a failed audit": runUrPromptAudit(t, "report", "FAIL_STEP=prompt-audit"),
	} {
		if failed.exitCode == 0 || stepCount(failed.events, asset) != 0 {
			t.Errorf("%s: the release goes on: %+v", name, failed)
		}
	}

	// the target the step runs, in the sidecar checkout beside this one
	makefile, err := os.ReadFile(filepath.Join(rolloutRoot(t), "..", "..", "sidecar", "Makefile"))
	if os.IsNotExist(err) {
		return
	}
	if err != nil || !strings.Contains(string(makefile), "\nrelease-audit:\n") {
		t.Errorf("sidecar's Makefile has no release-audit: %v", err)
	}
}
