// The supply gate of the IP-database refresh (ip-databases.zsh,
// arin_supply_gate), run through refresh_ip_databases with the synthetic
// offline tools of ipDatabaseRefreshFixture.
package allbuild

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The database in force in every synthetic report.
const testSupplyChangePreviousEpoch = 1796780894

// A report of arindbctl supply-change whose largest change is change (risk,
// IPv4), against the database in force built at testSupplyChangePreviousEpoch.
func testSupplyChangeReport(change float64) string {
	report := map[string]any{
		"version":  1,
		"database": map[string]any{"path": "held/arin.mmdb", "build_epoch": 1796795911},
		"previous": map[string]any{"path": "in-force/arin.mmdb", "build_epoch": testSupplyChangePreviousEpoch},
		"risk": map[string]any{
			"ipv4": map[string]any{"previous": 77000000, "changed": 77000000 * change, "change": change},
			"ipv6": map[string]any{"previous": 2.6e12, "changed": 0, "change": 0},
		},
		"quality": map[string]any{
			"ipv4": map[string]any{"previous": 1.4e9, "changed": 0, "change": 0},
			"ipv6": map[string]any{"previous": 3e14, "changed": 0, "change": 0},
		},
		"change":  change,
		"largest": "risk ipv4",
		"sources": []any{map[string]any{"source": "cloudflare-warp", "ipv4": 77000000 * change, "ipv6": 0}},
		"summary": "synthetic risky space growth; newly risky by source: cloudflare-warp",
	}
	data, err := json.Marshal(report)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func readTestEvents(t *testing.T, dir string) string {
	t.Helper()
	events, err := os.ReadFile(filepath.Join(dir, "events"))
	if err != nil {
		t.Fatal(err)
	}
	return string(events)
}

// A held build publishes nothing: no GeoLite2 or ARIN release, no commit or
// push, no stage checkpoint (a resume measures again), and the ARIN release in
// force and its older directory stay.
func requireSupplyGateHeld(t *testing.T, dir string, warpHome string) string {
	t.Helper()
	for _, path := range []string{filepath.Join("mmdb", "1.2.3+4"), filepath.Join("arindb", "1.2.3+4")} {
		if _, err := os.Stat(filepath.Join(warpHome, "config", "all", path)); !os.IsNotExist(err) {
			t.Errorf("a held build published %s", path)
		}
	}
	for _, release := range []string{"1.0.0", "1.1.0"} {
		if _, err := os.Stat(filepath.Join(warpHome, "config", "all", "arindb", release, "arin.mmdb")); err != nil {
			t.Errorf("a held build removed ARIN release %s: %v", release, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "build tree", "out", "ip-databases", "release-1.2.3+4")); !os.IsNotExist(err) {
		t.Error("a held build wrote the stage checkpoint")
	}
	events := readTestEvents(t, dir)
	if strings.Contains(events, "git:") || strings.Contains(events, "push\n") {
		t.Errorf("a held build committed or pushed config: %s", events)
	}
	if strings.Contains(events, "databases refreshed") {
		t.Errorf("a held build announced a refresh: %s", events)
	}
	return events
}

// The root cause of 2026-11-29: a build that newly marks a large share of the
// address space in force as risky was published like any other, and only the
// canary saw the supply it removed, after deployment. A build whose risky
// space grows 10% is now held: the refresh fails the build, publishes
// nothing, keeps the release in force and says why, how to inspect it, and
// how to ship it anyway.
func TestIpDatabaseSupplyGateHoldsALargeChange(t *testing.T) {
	dir, warpHome, command := ipDatabaseRefreshFixture(t, false, "IP_DATABASE_TEST_SUPPLY="+testSupplyChangeReport(0.10))
	writeOlderIpDatabaseReleases(t, warpHome)
	if output, err := command.CombinedOutput(); err == nil {
		t.Fatalf("a build changing 10%% of the risky space was published: %s", output)
	}
	events := requireSupplyGateHeld(t, dir, warpHome)
	for _, want := range []string{
		"message:error: ARIN supply gate held `1.2.3-4`: its largest change against the database in force is 10% (risk ipv4), above the 5% limit, so nothing is published and the build stops.",
		"synthetic risky space growth; newly risky by source: cloudflare-warp",
		"against the database in force in-force/arin.mmdb (built at 1796780894)",
		"supply-change.json",
		"To ship it anyway, rerun once with ARIN_SUPPLY_GATE_ACCEPT=1796780894:11.",
	} {
		if !strings.Contains(events, want) {
			t.Errorf("held message lacks %q: %s", want, events)
		}
	}
	// the new build is measured against the database the environment selects
	args, err := os.ReadFile(filepath.Join(dir, "args.supply"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := filepath.Glob(filepath.Join(dir, "build tree", "out", "ip-databases", "refresh.*", "bundle", "arindb", "arin.mmdb"))
	if err != nil || len(held) != 1 {
		t.Fatalf("the held build was not kept for inspection: %v", held)
	}
	// the refresh names its output by its physical path
	heldPath, err := filepath.EvalSymlinks(held[0])
	if err != nil {
		t.Fatal(err)
	}
	want := "supply-change\n--database\n" + heldPath + "\n--previous-config\n" + filepath.Join(warpHome, "config") + "\n--previous-env\nmain\n"
	if string(args) != want {
		t.Errorf("supply-change arguments %q, want %q", args, want)
	}
}

// Ordinary churn ships, and the release message and the stage checkpoint
// carry the measured change.
func TestIpDatabaseSupplyGateShipsOrdinaryChurn(t *testing.T) {
	dir, warpHome, command := ipDatabaseRefreshFixture(t, false)
	writeOlderIpDatabaseReleases(t, warpHome)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("a build changing 0.5%% was held: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(warpHome, "config", "all", "arindb", "1.2.3+4", "arin.mmdb")); err != nil {
		t.Fatal(err)
	}
	events := readTestEvents(t, dir)
	if !strings.Contains(events, "push\n") || !strings.Contains(events, "; supply gate: largest change 0.5% (risk ipv4), limit 5%\n") {
		t.Fatalf("ordinary churn was not published with its measure: %s", events)
	}
	summary, err := os.ReadFile(filepath.Join(dir, "build tree", "out", "ip-databases", "release-1.2.3+4", "summary.txt"))
	if err != nil || !strings.Contains(string(summary), "supply gate: largest change 0.5% (risk ipv4), limit 5%") {
		t.Fatalf("checkpoint summary %q lacks the measure: %v", summary, err)
	}
}

// A change at the limit ships; without a database in force nothing is
// compared and the build ships.
func TestIpDatabaseSupplyGateShipsAtTheLimitAndWithoutADatabaseInForce(t *testing.T) {
	_, warpHome, command := ipDatabaseRefreshFixture(t, false, "IP_DATABASE_TEST_SUPPLY="+testSupplyChangeReport(0.05))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("a change of exactly 5%% was held: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(warpHome, "config", "all", "arindb", "1.2.3+4", "arin.mmdb")); err != nil {
		t.Fatal(err)
	}
	none := `{"version":1,"database":{"path":"held/arin.mmdb","build_epoch":1796795911},"previous":null,"change":0,"largest":"risk ipv4","sources":[],"summary":"no database is in force, so nothing is compared"}`
	dir, warpHome, command := ipDatabaseRefreshFixture(t, false, "IP_DATABASE_TEST_SUPPLY="+none)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("a build without a database in force was held: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(warpHome, "config", "all", "arindb", "1.2.3+4", "arin.mmdb")); err != nil {
		t.Fatal(err)
	}
	if events := readTestEvents(t, dir); !strings.Contains(events, "supply gate: largest change 0% (risk ipv4), limit 5%") {
		t.Fatalf("message lacks the measure: %s", events)
	}
}

// ARIN_SUPPLY_GATE_ACCEPT ships a held build only when it names the database
// in force and a change at least as large, and says so; any other value holds
// the build and says why.
func TestIpDatabaseSupplyGateAcceptsOnlyANamedRerun(t *testing.T) {
	dir, warpHome, command := ipDatabaseRefreshFixture(t, false, "IP_DATABASE_TEST_SUPPLY="+testSupplyChangeReport(0.10), "ARIN_SUPPLY_GATE_ACCEPT=1796780894:11")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("the named acceptance was refused: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(warpHome, "config", "all", "arindb", "1.2.3+4", "arin.mmdb")); err != nil {
		t.Fatal(err)
	}
	events := readTestEvents(t, dir)
	for _, want := range []string{
		"message:warning: ARIN supply gate: ARIN_SUPPLY_GATE_ACCEPT=1796780894:11 ships `1.2.3-4` although its largest change against the database in force (built at 1796780894, in-force/arin.mmdb) is 10% (risk ipv4), above the 5% limit",
		"; supply gate: largest change 10% (risk ipv4), above the 5% limit, accepted by ARIN_SUPPLY_GATE_ACCEPT=1796780894:11\n",
		"push\n",
	} {
		if !strings.Contains(events, want) {
			t.Errorf("accepted run lacks %q: %s", want, events)
		}
	}
	for _, accept := range []string{
		"1796000000:50", // another database in force
		"1796780894:9",  // a smaller change than measured
		"1796780894",    // no change named
		"yes",
	} {
		dir, warpHome, command := ipDatabaseRefreshFixture(t, false, "IP_DATABASE_TEST_SUPPLY="+testSupplyChangeReport(0.10), "ARIN_SUPPLY_GATE_ACCEPT="+accept)
		writeOlderIpDatabaseReleases(t, warpHome)
		if output, err := command.CombinedOutput(); err == nil {
			t.Errorf("ARIN_SUPPLY_GATE_ACCEPT=%s shipped a held build: %s", accept, output)
			continue
		}
		events := requireSupplyGateHeld(t, dir, warpHome)
		if !strings.Contains(events, "ARIN_SUPPLY_GATE_ACCEPT="+accept+" does not accept it: it must name the database in force, built at 1796780894, and a change of at least 10%.") {
			t.Errorf("ARIN_SUPPLY_GATE_ACCEPT=%s refusal not explained: %s", accept, events)
		}
	}
}

// A measure that fails or cannot be read holds the build: the gate fails
// closed.
func TestIpDatabaseSupplyGateFailsClosed(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		want string
	}{
		{"measure fails", []string{"IP_DATABASE_TEST_SUPPLY_STATUS=3"}, "message:error: ARIN supply gate: arindbctl supply-change could not measure `1.2.3-4` against the database in force (errors above), so nothing is published."},
		{"unreadable report", []string{"IP_DATABASE_TEST_SUPPLY=not a report"}, "message:error: ARIN supply gate: unreadable supply-change report"},
		{"report without a change", []string{`IP_DATABASE_TEST_SUPPLY={"version":1,"largest":"risk ipv4","summary":"no change field"}`}, "message:error: ARIN supply gate: unreadable supply-change report"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, warpHome, command := ipDatabaseRefreshFixture(t, false, c.env...)
			writeOlderIpDatabaseReleases(t, warpHome)
			if output, err := command.CombinedOutput(); err == nil {
				t.Fatalf("the build shipped: %s", output)
			}
			if events := requireSupplyGateHeld(t, dir, warpHome); !strings.Contains(events, c.want) {
				t.Errorf("events lack %q: %s", c.want, events)
			}
		})
	}
}
