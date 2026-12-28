// SPDX-License-Identifier: MPL-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
)

// What only the company behind the apps gives for the person's own cloud: sidecar's cloud_release_values.json, which
// every app and ur embed (cloud_release_values.go). None of it is a secret. An empty value in the source is a test
// version's, whose apps say so and offer nothing on that cloud, so no release is made of one:
//
//	manifest values <cloud_release_values.json>
//	    refuses an empty or malformed value, before a release builds anything
//	manifest values -version <v> -manifest <ur-cloud-images.json> <cloud_release_values.json>
//	    refuses too where the apps would look for the images or the template elsewhere than this release puts them
type releaseValues struct {
	Format                int    `json:"format"`
	GoogleClientId        string `json:"google_client_id"`
	GoogleClientSecret    string `json:"google_client_secret"`
	GoogleBrowserClientId string `json:"google_browser_client_id"`
	GoogleImageProject    string `json:"google_image_project"`
	AwsTemplateBucket     string `json:"aws_template_bucket"`
	AwsTemplateRegion     string `json:"aws_template_region"`
}

// The values file's format.
const releaseValuesFormat = 1

// Google's form of an OAuth client's id and secret.
var (
	googleClientIdPattern     = regexp.MustCompile(`^[0-9]+-[a-z0-9]+\.apps\.googleusercontent\.com$`)
	googleClientSecretPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
)

func (self *manifestSettings) readValues(path string) (*releaseValues, error) {
	data, err := readBounded(path, self.MaxManifestByteCount)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	values := &releaseValues{}
	if err := decoder.Decode(values); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := decoder.Token(); err != io.EOF || values.Format != releaseValuesFormat {
		return nil, fmt.Errorf("%s is not one document of format %d", path, releaseValuesFormat)
	}
	return values, nil
}

// Every value there and in its form.
func (self *releaseValues) check() error {
	value := reflect.ValueOf(*self)
	missing := []string{}
	for i := range value.NumField() {
		if value.Field(i).Kind() == reflect.String && value.Field(i).String() == "" {
			missing = append(missing, value.Type().Field(i).Tag.Get("json"))
		}
	}
	if len(missing) != 0 {
		return fmt.Errorf("sidecar's cloud_release_values.json has no %v: a source without them is a test version, never a release (plan OWNER-STEPS, the person's own cloud)", missing)
	}
	switch {
	case !googleClientIdPattern.MatchString(self.GoogleClientId) || !googleClientIdPattern.MatchString(self.GoogleBrowserClientId):
		return errors.New("a Google client id is not <number>-<name>.apps.googleusercontent.com")
	case self.GoogleClientId == self.GoogleBrowserClientId:
		return errors.New("ur.io's page needs a Google client of its own, not the apps'")
	case !googleClientSecretPattern.MatchString(self.GoogleClientSecret):
		return errors.New("google_client_secret is out of its form")
	case !gcpProjectPattern.MatchString(self.GoogleImageProject):
		return fmt.Errorf("%q is not a GCP project id", self.GoogleImageProject)
	case !s3BucketPattern.MatchString(self.AwsTemplateBucket):
		return fmt.Errorf("%q is not an S3 bucket name without dots", self.AwsTemplateBucket)
	case !awsRegionPattern.MatchString(self.AwsTemplateRegion):
		return fmt.Errorf("%q is not an AWS region", self.AwsTemplateRegion)
	}
	return nil
}

// Whether the apps look where manifest's release is.
func (self *releaseValues) checkRelease(manifest *cloudImages) error {
	for _, image := range manifest.Images {
		if image.Gcp != nil && image.Gcp.Project != self.GoogleImageProject {
			return fmt.Errorf("the %s image is in project %s, but the apps look in %s", image.Role, image.Gcp.Project, self.GoogleImageProject)
		}
	}
	if template := manifest.Template; template.Bucket != self.AwsTemplateBucket || template.Region != self.AwsTemplateRegion {
		return fmt.Errorf("the template is in %s in %s, but the apps link to %s in %s", template.Bucket, template.Region, self.AwsTemplateBucket, self.AwsTemplateRegion)
	}
	return nil
}
