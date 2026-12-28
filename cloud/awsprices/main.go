// SPDX-License-Identifier: MPL-2.0

// awsprices keeps sidecar's cloud_aws_prices.json, the prices that the apps show before a person makes a computer in
// their own AWS account. AWS answers prices only to a signed-in account, so each build carries this table with the date
// AWS gave it, and the apps say that date beside the price. The tool reads AWS's public price files, which need no
// account and no key:
//
//	awsprices write [-from <url or folder>] <cloud_aws_prices.json>
//	    writes the table new, for the regions and machine types that the file lists already. Commit it to sidecar
//	awsprices compare [-from <url or folder>] <cloud_aws_prices.json>
//	    says what changed since, and fails where anything did
//	awsprices check -max-age-days <n> <cloud_aws_prices.json>
//	    reads nothing but the file: fails where its date is older. run.sh asks for at most 35 days, so a release never
//	    shows older prices
//
// A price is taken only where the files give exactly one for what it is of: on demand, Linux, shared tenancy; gp3's
// storage by the month; a public address in use. None or two are refused, never guessed. Prices are stored in
// billionths of a dollar and rounded up.
//
// exit: 0 done; 1 refused, changed or failed; 64 usage
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	exitOk      = 0
	exitRefused = 1
	exitUsage   = 64
)

// AWS's public price files, one for each service and region.
const publicPrices = "https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws"

const (
	tableFormat = 1
	// EC2's file for one region is some hundred MB.
	maxPriceFileByteCount = 2 << 30
	fetchTimeout          = 15 * time.Minute
	// AWS counts a month as 730 hours.
	hoursPerMonth = 730
	tableSource   = "https://aws.amazon.com/ec2/pricing/on-demand/, https://aws.amazon.com/ebs/pricing/ and https://aws.amazon.com/vpc/pricing/: on demand, Linux, shared tenancy, in USD without tax"
)

var errUsage = errors.New("usage: awsprices write|compare [-from <url or folder>] <cloud_aws_prices.json>\n       awsprices check -max-age-days <n> <cloud_aws_prices.json>")

// cloud_aws_prices.json, as sidecar reads it (cloud_aws_prices.go).
type priceTable struct {
	Format                int                         `json:"format"`
	Date                  string                      `json:"date"`
	Source                string                      `json:"source"`
	VmNanoUsdPerHour      map[string]map[string]int64 `json:"vm_nano_usd_per_hour"`
	DiskGibNanoUsdPerHour map[string]int64            `json:"disk_gib_nano_usd_per_hour"`
	AddressNanoUsdPerHour map[string]int64            `json:"address_nano_usd_per_hour"`
}

// The parts of a price file that this reads. AWS adds others at will.
type priceProduct struct {
	ProductFamily string            `json:"productFamily"`
	Attributes    map[string]string `json:"attributes"`
}

type priceTerm struct {
	PriceDimensions map[string]*struct {
		Unit         string            `json:"unit"`
		PricePerUnit map[string]string `json:"pricePerUnit"`
	} `json:"priceDimensions"`
}

type priceFile struct {
	OfferCode       string                   `json:"offerCode"`
	PublicationDate time.Time                `json:"publicationDate"`
	Products        map[string]*priceProduct `json:"products"`
	Terms           struct {
		OnDemand map[string]map[string]*priceTerm `json:"OnDemand"`
	} `json:"terms"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, time.Now()))
}

func run(arguments []string, stdout io.Writer, stderr io.Writer, now time.Time) int {
	err := act(arguments, stdout, now)
	switch {
	case err == nil:
		return exitOk
	case errors.Is(err, errUsage):
		fmt.Fprintln(stderr, err)
		return exitUsage
	}
	fmt.Fprintf(stderr, "awsprices: %v\n", err)
	return exitRefused
}

func act(arguments []string, stdout io.Writer, now time.Time) error {
	if len(arguments) == 0 || !slices.Contains([]string{"write", "compare", "check"}, arguments[0]) {
		return errUsage
	}
	flags := flag.NewFlagSet("awsprices", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	from := flags.String("from", publicPrices, "where the price files are")
	maxAgeDays := flags.Int("max-age-days", 0, "the oldest table a release takes")
	if flags.Parse(arguments[1:]) != nil || flags.NArg() != 1 || (arguments[0] == "check") != (0 < *maxAgeDays) {
		return errUsage
	}
	path := flags.Arg(0)
	table, err := readTable(path)
	if err != nil {
		return err
	}
	if arguments[0] == "check" {
		return table.checkAge(now, *maxAgeDays)
	}
	fresh, err := table.read(*from)
	if err != nil {
		return err
	}
	changes := table.changes(fresh)
	for _, change := range changes {
		fmt.Fprintln(stdout, change)
	}
	if arguments[0] == "compare" {
		if len(changes) != 0 {
			return fmt.Errorf("%d prices changed since %s; run write and commit the table", len(changes), table.Date)
		}
		return nil
	}
	data, err := fresh.encode()
	if err != nil {
		return err
	}
	return writeTable(path, data)
}

func readTable(path string) (*priceTable, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	table := &priceTable{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(table); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := decoder.Token(); err != io.EOF || table.Format != tableFormat || len(table.VmNanoUsdPerHour) == 0 {
		return nil, fmt.Errorf("%s is no table of format %d", path, tableFormat)
	}
	return table, nil
}

func (self *priceTable) checkAge(now time.Time, maxAgeDays int) error {
	date, err := time.Parse(time.DateOnly, self.Date)
	if err != nil {
		return fmt.Errorf("the table's date %q is none", self.Date)
	}
	age := now.UTC().Sub(date)
	if age < -24*time.Hour {
		return fmt.Errorf("the table's date %s lies ahead", self.Date)
	}
	if time.Duration(maxAgeDays+1)*24*time.Hour <= age {
		return fmt.Errorf("AWS's prices are of %s, older than %d days: run build/cloud/awsprices write on sidecar's cloud_aws_prices.json and commit it", self.Date, maxAgeDays)
	}
	return nil
}

// The table with today's prices of the regions and machine types that self lists. Its date is the newest that the files
// give: each file is AWS's current one, and a service whose prices stand for months keeps its old date.
func (self *priceTable) read(from string) (*priceTable, error) {
	fresh := &priceTable{Format: tableFormat, Source: tableSource, VmNanoUsdPerHour: map[string]map[string]int64{},
		DiskGibNanoUsdPerHour: map[string]int64{}, AddressNanoUsdPerHour: map[string]int64{}}
	var date time.Time
	file := func(service string, region string) (*priceFile, error) {
		read, err := readPriceFile(from, service, region)
		if err == nil && read.PublicationDate.After(date) {
			date = read.PublicationDate
		}
		return read, err
	}
	for _, region := range slices.Sorted(maps.Keys(self.VmNanoUsdPerHour)) {
		ec2, err := file("AmazonEC2", region)
		if err != nil {
			return nil, err
		}
		fresh.VmNanoUsdPerHour[region] = map[string]int64{}
		for _, machineType := range slices.Sorted(maps.Keys(self.VmNanoUsdPerHour[region])) {
			price, err := ec2.one(region, machineType, "Hrs", 1, "Compute Instance", map[string]string{
				"instanceType": machineType, "operatingSystem": "Linux", "tenancy": "Shared", "preInstalledSw": "NA", "capacitystatus": "Used",
			}, "")
			if err != nil {
				return nil, err
			}
			fresh.VmNanoUsdPerHour[region][machineType] = price
		}
		if fresh.DiskGibNanoUsdPerHour[region], err = ec2.one(region, "gp3 storage", "GB-Mo", hoursPerMonth, "Storage", map[string]string{"volumeApiName": "gp3"}, ""); err != nil {
			return nil, err
		}
		vpc, err := file("AmazonVPC", region)
		if err != nil {
			return nil, err
		}
		// this product names no family in AWS's file
		if fresh.AddressNanoUsdPerHour[region], err = vpc.one(region, "a public address in use", "Hrs", 1, "", nil, "PublicIPv4:InUseAddress"); err != nil {
			return nil, err
		}
	}
	fresh.Date = date.UTC().Format(time.DateOnly)
	return fresh, nil
}

func readPriceFile(from string, service string, region string) (*priceFile, error) {
	name := service + "/current/" + region + "/index.json"
	var source io.ReadCloser
	if strings.HasPrefix(from, "https://") {
		client := &http.Client{Timeout: fetchTimeout}
		response, err := client.Get(from + "/" + name)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			return nil, fmt.Errorf("%s: %s", name, response.Status)
		}
		source = response.Body
	} else {
		file, err := os.Open(filepath.Join(from, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		source = file
	}
	defer source.Close()
	file := &priceFile{}
	if err := json.NewDecoder(io.LimitReader(source, maxPriceFileByteCount)).Decode(file); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if file.OfferCode != service || file.PublicationDate.IsZero() {
		return nil, fmt.Errorf("%s is no price file of %s with a date", name, service)
	}
	return file, nil
}

// The one on-demand price of the product with attributes in region, in billionths of a dollar for one hour, rounded up:
// its unit's price over divisor. usage, where given, is what the product's usagetype ends with.
func (self *priceFile) one(region string, what string, unit string, divisor int64, family string, attributes map[string]string, usage string) (int64, error) {
	prices := []*big.Rat{}
	for sku, product := range self.Products {
		if product == nil || family != "" && product.ProductFamily != family || product.Attributes["regionCode"] != region ||
			usage != "" && product.Attributes["usagetype"] != usage && !strings.HasSuffix(product.Attributes["usagetype"], "-"+usage) {
			continue
		}
		matches := true
		for name, value := range attributes {
			matches = matches && product.Attributes[name] == value
		}
		if !matches {
			continue
		}
		for _, term := range self.Terms.OnDemand[sku] {
			for _, dimension := range term.PriceDimensions {
				price, ok := new(big.Rat).SetString(dimension.PricePerUnit["USD"])
				if dimension.Unit != unit || !ok || price.Sign() < 0 {
					return 0, fmt.Errorf("%s in %s has a price by %q, want USD by %s", what, region, dimension.Unit, unit)
				}
				if price.Sign() != 0 {
					prices = append(prices, price)
				}
			}
		}
	}
	if len(prices) != 1 {
		return 0, fmt.Errorf("AWS's file has %d prices of %s in %s, want one", len(prices), what, region)
	}
	nanos := new(big.Rat).Mul(prices[0], big.NewRat(1_000_000_000, divisor))
	rounded, rest := new(big.Int).QuoRem(nanos.Num(), nanos.Denom(), new(big.Int))
	if rest.Sign() != 0 {
		rounded.Add(rounded, big.NewInt(1))
	}
	return rounded.Int64(), nil
}

// What differs in fresh, a line each.
func (self *priceTable) changes(fresh *priceTable) []string {
	lines := []string{}
	compare := func(what string, old int64, new int64) {
		if old != new {
			lines = append(lines, fmt.Sprintf("%s: %.6f to %.6f USD an hour", what, float64(old)/1e9, float64(new)/1e9))
		}
	}
	for _, region := range slices.Sorted(maps.Keys(fresh.VmNanoUsdPerHour)) {
		for _, machineType := range slices.Sorted(maps.Keys(fresh.VmNanoUsdPerHour[region])) {
			compare(region+" "+machineType, self.VmNanoUsdPerHour[region][machineType], fresh.VmNanoUsdPerHour[region][machineType])
		}
		compare(region+" one GiB of disk", self.DiskGibNanoUsdPerHour[region], fresh.DiskGibNanoUsdPerHour[region])
		compare(region+" the address", self.AddressNanoUsdPerHour[region], fresh.AddressNanoUsdPerHour[region])
	}
	return lines
}

func (self *priceTable) encode() ([]byte, error) {
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	err := encoder.Encode(self)
	return data.Bytes(), err
}

// Writes through a file beside it, so a failure leaves the old table whole.
func writeTable(path string, data []byte) error {
	temporary := path + ".new"
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}
