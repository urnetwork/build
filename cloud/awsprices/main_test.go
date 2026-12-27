// SPDX-License-Identifier: MPL-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

// A folder of price files as AWS lays them out, for one region.
type testPrices struct {
	folder   string
	products map[string]map[string]any
	terms    map[string]map[string]any
}

func newTestPrices(t *testing.T) *testPrices {
	prices := &testPrices{folder: t.TempDir(), products: map[string]map[string]any{"AmazonEC2": {}, "AmazonVPC": {}}, terms: map[string]map[string]any{"AmazonEC2": {}, "AmazonVPC": {}}}
	machine := func(sku string, price string, edit ...string) {
		attributes := map[string]string{"instanceType": "m6a.large", "operatingSystem": "Linux", "tenancy": "Shared", "preInstalledSw": "NA",
			"capacitystatus": "Used", "regionCode": "us-east-2", "usagetype": "USE2-BoxUsage:m6a.large"}
		for i := 0; i < len(edit); i += 2 {
			attributes[edit[i]] = edit[i+1]
		}
		prices.add("AmazonEC2", sku, "Compute Instance", "Hrs", price, attributes)
	}
	machine("LINUX", "0.0864000000")
	// others of the same machine type, whose prices are never taken
	machine("WINDOWS", "0.1784000000", "operatingSystem", "Windows")
	machine("DEDICATED", "0.0950000000", "tenancy", "Dedicated")
	machine("RESERVED", "0.0000000000", "capacitystatus", "UnusedCapacityReservation")
	machine("SQL", "0.5664000000", "preInstalledSw", "SQL Web")
	prices.add("AmazonEC2", "GP3", "Storage", "GB-Mo", "0.0800000000", map[string]string{"volumeApiName": "gp3", "regionCode": "us-east-2", "usagetype": "USE2-EBS:VolumeUsage.gp3"})
	prices.add("AmazonEC2", "GP2", "Storage", "GB-Mo", "0.1000000000", map[string]string{"volumeApiName": "gp2", "regionCode": "us-east-2", "usagetype": "USE2-EBS:VolumeUsage.gp2"})
	// AWS names no family for its addresses
	for sku, usage := range map[string]string{"INUSE": "InUseAddress", "IDLE": "IdleAddress", "BLOCK": "ContiguousBlock"} {
		prices.add("AmazonVPC", sku, "", "Hrs", "0.0050000000", map[string]string{"regionCode": "us-east-2", "group": "VPCPublicIPv4Address", "usagetype": "USE2-PublicIPv4:" + usage})
		delete(prices.products["AmazonVPC"][sku].(map[string]any), "productFamily")
	}
	prices.write(t)
	return prices
}

func (self *testPrices) add(service string, sku string, family string, unit string, price string, attributes map[string]string) {
	self.products[service][sku] = map[string]any{"sku": sku, "productFamily": family, "attributes": attributes}
	self.terms[service][sku] = map[string]any{sku + ".TERM": map[string]any{"offerTermCode": "TERM", "sku": sku, "priceDimensions": map[string]any{
		sku + ".TERM.RATE": map[string]any{"unit": unit, "pricePerUnit": map[string]string{"USD": price}, "beginRange": "0", "endRange": "Inf", "appliesTo": []string{}}}}}
}

func (self *testPrices) write(t *testing.T) {
	t.Helper()
	for service, date := range map[string]string{"AmazonEC2": "2026-12-24T20:05:31Z", "AmazonVPC": "2026-09-14T01:00:00Z"} {
		data, err := json.Marshal(map[string]any{"formatVersion": "v1.0", "offerCode": service, "version": "synthetic", "publicationDate": date,
			"products": self.products[service], "terms": map[string]any{"OnDemand": self.terms[service], "Reserved": map[string]any{}}, "attributesList": map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		folder := filepath.Join(self.folder, service, "current", "us-east-2")
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "index.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const testTable = `{
  "format": 1,
  "date": "2026-11-01",
  "source": "synthetic",
  "vm_nano_usd_per_hour": {"us-east-2": {"m6a.large": 80000000}},
  "disk_gib_nano_usd_per_hour": {"us-east-2": 109590},
  "address_nano_usd_per_hour": {"us-east-2": 5000000}
}
`

func testRun(arguments ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(arguments, &stdout, &stderr, testNow)
	return code, stdout.String(), stderr.String()
}

func writeTestTable(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cloud_aws_prices.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The new table has the price of each machine type listed, on demand and shared alone, the disk's month in hours rounded
// up, and the newest of the files' dates.
func TestWriteTakesTheOnePrice(t *testing.T) {
	prices, path := newTestPrices(t), writeTestTable(t, testTable)
	code, stdout, stderr := testRun("compare", "-from", prices.folder, path)
	if code != exitRefused || !strings.Contains(stdout, "us-east-2 m6a.large: 0.080000 to 0.086400 USD an hour") || !strings.Contains(stderr, "1 prices changed") {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
	if code, _, stderr := testRun("write", "-from", prices.folder, path); code != exitOk {
		t.Fatal(stderr)
	}
	table, err := readTable(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintln(table.Date, table.VmNanoUsdPerHour, table.DiskGibNanoUsdPerHour, table.AddressNanoUsdPerHour); got !=
		"2026-12-24 map[us-east-2:map[m6a.large:86400000]] map[us-east-2:109590] map[us-east-2:5000000]\n" {
		t.Error(got)
	}
	if code, stdout, stderr := testRun("compare", "-from", prices.folder, path); code != exitOk || stdout != "" {
		t.Errorf("%d %q %q", code, stdout, stderr)
	}
}

// No price, two prices, a price by another unit and a file of another service leave the table as it was.
func TestWriteNeverGuesses(t *testing.T) {
	for name, edit := range map[string]func(prices *testPrices){
		"none": func(prices *testPrices) { delete(prices.products["AmazonEC2"], "LINUX") },
		"two": func(prices *testPrices) {
			prices.add("AmazonEC2", "AGAIN", "Compute Instance", "Hrs", "0.0900000000", prices.products["AmazonEC2"]["LINUX"].(map[string]any)["attributes"].(map[string]string))
		},
		"unit": func(prices *testPrices) {
			prices.add("AmazonEC2", "GP3", "Storage", "GB-Hrs", "0.0800000000", map[string]string{"volumeApiName": "gp3", "regionCode": "us-east-2"})
		},
		"address": func(prices *testPrices) { delete(prices.products["AmazonVPC"], "INUSE") },
	} {
		prices, path := newTestPrices(t), writeTestTable(t, testTable)
		edit(prices)
		prices.write(t)
		if code, _, _ := testRun("write", "-from", prices.folder, path); code != exitRefused {
			t.Errorf("%s: a table was written", name)
		}
		if data, _ := os.ReadFile(path); string(data) != testTable {
			t.Errorf("%s: the table changed", name)
		}
	}
}

// A release takes a table of 35 days and none older, none from the days ahead, and none that doesn't read.
func TestCheckAge(t *testing.T) {
	for date, want := range map[string]int{"2026-12-27": exitOk, "2026-11-22": exitOk, "2026-11-21": exitRefused, "2026-12-30": exitRefused, "soon": exitRefused} {
		path := writeTestTable(t, strings.Replace(testTable, "2026-11-01", date, 1))
		if code, _, stderr := testRun("check", "-max-age-days", "35", path); code != want {
			t.Errorf("%s: %d %s", date, code, stderr)
		}
	}
	if code, _, _ := testRun("check", "-max-age-days", "35", writeTestTable(t, `{"format": 2}`)); code != exitRefused {
		t.Error("a table of another format passed")
	}
	for _, arguments := range [][]string{{}, {"check", "x"}, {"write"}, {"weigh", writeTestTable(t, testTable)}} {
		if code, _, _ := testRun(arguments...); code != exitUsage {
			t.Errorf("%q is not usage", arguments)
		}
	}
}
