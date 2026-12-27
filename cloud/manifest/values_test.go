// SPDX-License-Identifier: MPL-2.0

package main

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Values as the owner fills them, for the project and the bucket that newTestRelease publishes in.
const testValues = `{
  "format": 1,
  "google_client_id": "123456789012-synthetic.apps.googleusercontent.com",
  "google_client_secret": "synthetic-desktop-client",
  "google_browser_client_id": "123456789012-page.apps.googleusercontent.com",
  "google_image_project": "` + testProject + `",
  "aws_template_bucket": "` + testBucket + `",
  "aws_template_region": "us-east-1"
}
`

func runValues(t *testing.T, content string, arguments ...string) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cloud_release_values.json")
	writeTestFile(t, path, content)
	return defaultManifestSettings().run(append(append([]string{"values"}, arguments...), path), &bytes.Buffer{})
}

// A source with an empty value is a test version: every one of the six stops a release, alone and by its name.
func TestCloudReleaseNeedsEveryValue(t *testing.T) {
	if err := runValues(t, testValues); err != nil {
		t.Fatal(err)
	}
	names := []string{"google_client_id", "google_client_secret", "google_browser_client_id", "google_image_project", "aws_template_bucket", "aws_template_region"}
	for _, name := range names {
		lines := strings.Split(testValues, "\n")
		for i, line := range lines {
			if strings.Contains(line, `"`+name+`"`) {
				before, _, _ := strings.Cut(line, ": ")
				lines[i] = before + `: ""`
				if strings.HasSuffix(line, ",") {
					lines[i] += ","
				}
			}
		}
		err := runValues(t, strings.Join(lines, "\n"))
		if err == nil || !strings.Contains(err.Error(), "["+name+"]") || !strings.Contains(err.Error(), "never a release") {
			t.Errorf("without %s: %v", name, err)
		}
	}
	if err := runValues(t, `{"format": 1}`); err == nil || !strings.Contains(err.Error(), fmt.Sprint(names)) {
		t.Errorf("a source with no value: %v", err)
	}
	for name, content := range map[string]string{
		"another format":  strings.Replace(testValues, `"format": 1`, `"format": 2`, 1),
		"a field more":    strings.Replace(testValues, `"format": 1`, `"format": 1, "note": "x"`, 1),
		"two documents":   testValues + testValues,
		"a made-up id":    strings.Replace(testValues, "123456789012-synthetic.apps.googleusercontent.com", "soon", 1),
		"the same client": strings.Replace(testValues, "123456789012-page.", "123456789012-synthetic.", 1),
		"no region":       strings.Replace(testValues, "us-east-1", "everywhere", 1),
	} {
		if err := runValues(t, content); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}

// The apps look for the images and the template where the release's own manifest puts them.
func TestCloudReleaseValuesNameThisRelease(t *testing.T) {
	manifest := newTestRelease(t).write(t)
	of := []string{"-version", testVersion, "-manifest", manifest}
	if err := runValues(t, testValues, of...); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"project": strings.Replace(testValues, testProject, "another-project", 1),
		"bucket":  strings.Replace(testValues, testBucket, "another-bucket", 1),
		"region":  strings.Replace(testValues, "us-east-1", "eu-west-1", 1),
	} {
		if err := runValues(t, content, of...); err == nil || !strings.Contains(err.Error(), "the apps l") {
			t.Errorf("another %s: %v", name, err)
		}
	}
	if err := runValues(t, testValues, "-manifest", manifest); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("a manifest without its version: %v", err)
	}
}
