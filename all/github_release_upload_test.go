// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type uploadHTTPResponse struct {
	status  int
	headers map[string]string
	body    string
}

type uploadScriptResult struct {
	exitCode int
	stdout   string
	stderr   string
	requests int
	sleeps   string
}

func runUploadScript(t *testing.T, responses []uploadHTTPResponse, attempts int) uploadScriptResult {
	t.Helper()
	var mu sync.Mutex
	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mu.Lock()
		responseIndex := requestCount
		requestCount++
		mu.Unlock()

		if request.Method != http.MethodPost {
			t.Errorf("upload method = %s, want POST", request.Method)
		}
		if request.URL.Query().Get("name") != "artifact.pkg" {
			t.Errorf("upload name = %q, want artifact.pkg", request.URL.Query().Get("name"))
		}
		if request.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("upload authorization header was not passed")
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read upload body: %v", err)
		}
		if string(body) != "asset payload" {
			t.Errorf("upload body = %q, want asset payload", body)
		}

		index := responseIndex
		if index >= len(responses) {
			index = len(responses) - 1
		}
		response := responses[index]
		for name, value := range response.headers {
			writer.Header().Set(name, value)
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(response.status)
		_, _ = io.WriteString(writer, response.body)
	}))
	defer server.Close()

	tempDir := t.TempDir()
	assetPath := filepath.Join(tempDir, "artifact.pkg")
	if err := os.WriteFile(assetPath, []byte("asset payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	sleepLog := filepath.Join(tempDir, "sleep.log")
	fakeBin := filepath.Join(tempDir, "bin")
	if err := os.Mkdir(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeSleep := filepath.Join(fakeBin, "sleep")
	if err := os.WriteFile(fakeSleep, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$SLEEP_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	command := exec.Command(
		filepath.Join(rolloutRoot(t), "github-release-upload.zsh"),
		server.URL+"/assets",
		"artifact.pkg",
		assetPath,
	)
	environment := make([]string, 0, len(os.Environ())+6)
	for _, value := range os.Environ() {
		name := strings.SplitN(value, "=", 2)[0]
		switch name {
		case "GITHUB_API_KEY", "GITHUB_UPLOAD_MAX_ATTEMPTS", "GITHUB_UPLOAD_MAX_WAIT_SECONDS", "GITHUB_UPLOAD_RETRY_DELAY_SECONDS",
			"GITHUB_UPLOAD_CONNECT_TIMEOUT_SECONDS", "GITHUB_UPLOAD_STALL_SECONDS", "GITHUB_UPLOAD_STALL_BYTES_PER_SECOND", "PATH", "SLEEP_LOG":
			continue
		}
		environment = append(environment, value)
	}
	command.Env = append(
		environment,
		"GITHUB_API_KEY=test-token",
		"GITHUB_UPLOAD_MAX_ATTEMPTS="+strconv.Itoa(attempts),
		"GITHUB_UPLOAD_MAX_WAIT_SECONDS=10",
		"GITHUB_UPLOAD_RETRY_DELAY_SECONDS=0",
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SLEEP_LOG="+sleepLog,
	)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	exitCode := 0
	if err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) {
			t.Fatal(err)
		}
		exitCode = exitError.ExitCode()
	}
	sleepData, readErr := os.ReadFile(sleepLog)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatal(readErr)
	}
	mu.Lock()
	requests := requestCount
	mu.Unlock()
	return uploadScriptResult{
		exitCode: exitCode,
		stdout:   stdout.String(),
		stderr:   stderr.String(),
		requests: requests,
		sleeps:   string(sleepData),
	}
}

func TestGitHubReleaseUploadWaitsForPrimaryRateLimitReset(t *testing.T) {
	reset := time.Now().Unix()
	result := runUploadScript(t, []uploadHTTPResponse{
		{
			status: http.StatusForbidden,
			headers: map[string]string{
				"X-GitHub-Request-Id":   "safe-request-id",
				"X-RateLimit-Remaining": "0",
				"X-RateLimit-Reset":     fmt.Sprint(reset),
				"X-RateLimit-Resource":  "core",
			},
			body: `{"message":"API rate limit exceeded"}`,
		},
		{status: http.StatusCreated, body: `{"id":123}`},
	}, 2)
	if result.exitCode != 0 || result.requests != 2 || result.stdout != `{"id":123}` {
		t.Fatalf("rate-limit recovery = %+v", result)
	}
	if result.sleeps != "1\n" {
		t.Fatalf("rate-limit sleeps = %q, want 1 second", result.sleeps)
	}
	for _, want := range []string{"HTTP 403", "API rate limit exceeded", "safe-request-id", "rate-remaining=0", "retrying in 1s"} {
		if !strings.Contains(result.stderr, want) {
			t.Errorf("rate-limit diagnostic lacks %q: %s", want, result.stderr)
		}
	}
	if strings.Contains(result.stderr, "test-token") {
		t.Fatal("rate-limit diagnostic exposed the bearer token")
	}
}

func TestGitHubReleaseUploadRetriesSecondaryLimitUsingRetryAfter(t *testing.T) {
	result := runUploadScript(t, []uploadHTTPResponse{
		{
			status:  http.StatusForbidden,
			headers: map[string]string{"Retry-After": "3"},
			body:    `{"message":"You have exceeded a secondary rate limit"}`,
		},
		{status: http.StatusCreated, body: `{"id":456}`},
	}, 2)
	if result.exitCode != 0 || result.requests != 2 || result.sleeps != "3\n" {
		t.Fatalf("secondary-limit recovery = %+v", result)
	}
}

func TestGitHubReleaseUploadDoesNotRetryPermanentForbidden(t *testing.T) {
	result := runUploadScript(t, []uploadHTTPResponse{{
		status: http.StatusForbidden,
		body:   `{"message":"Resource not accessible by personal access token"}`,
	}}, 4)
	if result.exitCode != 22 || result.requests != 1 || result.sleeps != "" {
		t.Fatalf("permanent 403 handling = %+v", result)
	}
	if !strings.Contains(result.stderr, "not retrying a non-rate-limit response") {
		t.Fatalf("permanent 403 diagnostic missing: %s", result.stderr)
	}
}

func TestGitHubReleaseUploadRetryIsBounded(t *testing.T) {
	result := runUploadScript(t, []uploadHTTPResponse{{
		status:  http.StatusTooManyRequests,
		headers: map[string]string{"Retry-After": "0"},
		body:    `{"message":"rate limit"}`,
	}}, 3)
	if result.exitCode != 22 || result.requests != 3 || result.sleeps != "0\n0\n" {
		t.Fatalf("bounded retry = %+v", result)
	}
	if !strings.Contains(result.stderr, "retry limit reached (3/3)") {
		t.Fatalf("bounded retry diagnostic missing: %s", result.stderr)
	}
}

func TestGitHubReleaseUploadLeavesDuplicateFailClosed(t *testing.T) {
	result := runUploadScript(t, []uploadHTTPResponse{{
		status: http.StatusUnprocessableEntity,
		body:   `{"message":"Validation Failed","errors":[{"code":"already_exists"}]}`,
	}}, 4)
	if result.exitCode != 22 || result.requests != 1 {
		t.Fatalf("duplicate handling = %+v", result)
	}
	if !strings.Contains(result.stderr, "Validation Failed") || !strings.Contains(result.stderr, "not retrying") {
		t.Fatalf("duplicate diagnostic missing: %s", result.stderr)
	}
}

func TestRunUsesCheckedGitHubReleaseUploadTransport(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	required := `GITHUB_UPLOAD=$("$BUILD_HOME/all/github-release-upload.zsh" \
        "$GITHUB_UPLOAD_URL" "$1" "$2")
    error_trap "github release upload $1"`
	if !strings.Contains(string(runData), required) {
		t.Fatal("run.sh does not use and immediately check the tested GitHub upload transport")
	}
}

// The stall tests' stand-in for release 77 of urnetwork/build: one local
// server at the paths GitHub uses for uploads, asset listings and deletes.
const (
	stallReleaseAssets = "/repos/urnetwork/build/releases/77/assets"
	stallReleaseAsset  = "/repos/urnetwork/build/releases/assets/"
)

type uploadBehavior func(release *fakeRelease, writer http.ResponseWriter, request *http.Request)

// fakeRelease keeps the release's assets as GitHub does: an upload starts an
// asset in state "starter" and finishes it "uploaded", and an upload under a
// name the release holds is refused with 422 already_exists. The nth POST is
// served by uploads[n], the last one repeating, and every request is logged
// as "METHOD path". Handlers that stall wait on hold, which is closed once
// the script has finished.
type fakeRelease struct {
	t       *testing.T
	asset   []byte
	uploads []uploadBehavior
	hold    chan struct{}

	// the answer to GET /rate_limit; a release without one isn't asked
	limits string

	mu     sync.Mutex
	log    []string
	posts  int
	nextID int
	assets []map[string]any
}

func (release *fakeRelease) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	release.mu.Lock()
	release.log = append(release.log, request.Method+" "+request.URL.Path)
	release.mu.Unlock()
	if request.Header.Get("Authorization") != "Bearer test-token" {
		release.t.Errorf("%s %s did not carry the bearer token", request.Method, request.URL.Path)
	}
	switch {
	case request.Method == http.MethodPost && request.URL.Path == stallReleaseAssets:
		if request.URL.Query().Get("name") != "artifact.pkg" {
			release.t.Errorf("upload name = %q, want artifact.pkg", request.URL.Query().Get("name"))
		}
		release.mu.Lock()
		index := min(release.posts, len(release.uploads)-1)
		release.posts++
		release.mu.Unlock()
		release.uploads[index](release, writer, request)
	case request.Method == http.MethodGet && request.URL.Path == stallReleaseAssets:
		if request.URL.Query().Get("per_page") != "100" || request.URL.Query().Get("page") != "1" {
			release.t.Errorf("asset listing query = %q, want per_page=100 and page=1", request.URL.RawQuery)
		}
		release.mu.Lock()
		listing, err := json.Marshal(append([]map[string]any{}, release.assets...))
		release.mu.Unlock()
		if err != nil {
			release.t.Error(err)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write(listing)
	case request.Method == http.MethodGet && request.URL.Path == "/rate_limit" && release.limits != "":
		_, _ = io.WriteString(writer, release.limits)
	case request.Method == http.MethodDelete && strings.HasPrefix(request.URL.Path, stallReleaseAsset):
		id, err := strconv.Atoi(strings.TrimPrefix(request.URL.Path, stallReleaseAsset))
		if err != nil {
			release.t.Errorf("delete path %q has no asset id", request.URL.Path)
		}
		release.mu.Lock()
		defer release.mu.Unlock()
		for index, asset := range release.assets {
			if asset["id"] == id {
				release.assets = append(release.assets[:index], release.assets[index+1:]...)
				writer.WriteHeader(http.StatusNoContent)
				return
			}
		}
		writer.WriteHeader(http.StatusNotFound)
	default:
		release.t.Errorf("unexpected request %s %s", request.Method, request.URL)
		writer.WriteHeader(http.StatusNotFound)
	}
}

// add puts an asset of the upload's name on the release, or returns nil when
// the release has one already.
func (release *fakeRelease) add(state string, body []byte) map[string]any {
	release.mu.Lock()
	defer release.mu.Unlock()
	for _, asset := range release.assets {
		if asset["name"] == "artifact.pkg" {
			return nil
		}
	}
	release.nextID++
	asset := map[string]any{"id": release.nextID, "name": "artifact.pkg", "state": state, "size": len(release.asset), "digest": nil}
	if body != nil {
		sum := sha256.Sum256(body)
		asset["size"] = len(body)
		asset["digest"] = "sha256:" + hex.EncodeToString(sum[:])
	}
	release.assets = append(release.assets, asset)
	return asset
}

func (release *fakeRelease) stall(request *http.Request) {
	select {
	case <-release.hold:
	case <-request.Context().Done():
	}
}

func refuseDuplicate(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusUnprocessableEntity)
	_, _ = io.WriteString(writer, `{"message":"Validation Failed","errors":[{"resource":"ReleaseAsset","code":"already_exists","field":"name"}]}`)
}

// accepts keeps the whole upload and answers 201 with the asset.
func accepts(release *fakeRelease, writer http.ResponseWriter, request *http.Request) {
	body, err := io.ReadAll(request.Body)
	if err != nil || !bytes.Equal(body, release.asset) {
		release.t.Errorf("upload body: %d bytes, error %v; want the asset's %d bytes", len(body), err, len(release.asset))
	}
	asset := release.add("uploaded", body)
	if asset == nil {
		refuseDuplicate(writer)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(writer).Encode(asset)
}

// neverAnswers takes the upload and never answers it.
func neverAnswers(release *fakeRelease, _ http.ResponseWriter, request *http.Request) {
	_, _ = io.Copy(io.Discard, request.Body)
	release.stall(request)
}

// stallsMidBody stops reading the upload after its first mebibyte.
func stallsMidBody(release *fakeRelease, _ http.ResponseWriter, request *http.Request) {
	if _, err := io.CopyN(io.Discard, request.Body, 1<<20); err != nil {
		release.t.Errorf("read the first mebibyte of the upload: %v", err)
	}
	release.stall(request)
}

// startsThenStalls starts the asset, in state "starter", and stalls before
// the upload is complete.
func startsThenStalls(release *fakeRelease, writer http.ResponseWriter, request *http.Request) {
	if release.add("starter", nil) == nil {
		refuseDuplicate(writer)
		return
	}
	release.stall(request)
}

// landsThenStalls keeps the whole upload, then stalls partway through the
// answer.
func landsThenStalls(release *fakeRelease, writer http.ResponseWriter, request *http.Request) {
	body, _ := io.ReadAll(request.Body)
	if release.add("uploaded", body) == nil {
		refuseDuplicate(writer)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(writer, `{"id":`)
	writer.(http.Flusher).Flush()
	release.stall(request)
}

// replacedThenStalls stalls after some other file landed under the name.
func replacedThenStalls(release *fakeRelease, _ http.ResponseWriter, request *http.Request) {
	_, _ = io.Copy(io.Discard, request.Body)
	release.add("uploaded", []byte("some other file"))
	release.stall(request)
}

// runUploadAgainst runs the upload script against release with a one-second
// stall abort, no backoff and a fake sleep. The script gets 45 seconds: one
// that hangs on a stalled transfer fails the test instead of hanging it.
func runUploadAgainst(t *testing.T, release *fakeRelease, attempts int) (uploadScriptResult, []string) {
	t.Helper()
	release.t = t
	release.hold = make(chan struct{})
	release.nextID = 8
	server := httptest.NewServer(release)
	defer server.Close()
	// before the server closes, so that the stalled handlers return
	defer close(release.hold)

	tempDir := t.TempDir()
	assetPath := filepath.Join(tempDir, "artifact.pkg")
	if err := os.WriteFile(assetPath, release.asset, 0o600); err != nil {
		t.Fatal(err)
	}
	sleepLog := filepath.Join(tempDir, "sleep.log")
	fakeBin := filepath.Join(tempDir, "bin")
	if err := os.Mkdir(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "sleep"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$SLEEP_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	const limit = 45 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	command := exec.CommandContext(ctx,
		filepath.Join(rolloutRoot(t), "github-release-upload.zsh"),
		server.URL+stallReleaseAssets,
		"artifact.pkg",
		assetPath,
	)
	// curl keeps the script's stderr open after the script is killed
	command.WaitDelay = 5 * time.Second
	command.Env = environmentWith(
		"GITHUB_API_KEY=test-token",
		"GITHUB_UPLOAD_MAX_ATTEMPTS="+strconv.Itoa(attempts),
		"GITHUB_UPLOAD_MAX_WAIT_SECONDS=10",
		"GITHUB_UPLOAD_RETRY_DELAY_SECONDS=0",
		"GITHUB_UPLOAD_CONNECT_TIMEOUT_SECONDS=5",
		"GITHUB_UPLOAD_STALL_SECONDS=1",
		"GITHUB_UPLOAD_STALL_BYTES_PER_SECOND=1024",
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SLEEP_LOG="+sleepLog,
	)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	if ctx.Err() != nil {
		t.Fatalf("the upload script was still running after %s: a stalled transfer hangs it\nstderr: %s", limit, stderr.String())
	}
	exitCode := 0
	if err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) {
			t.Fatal(err)
		}
		exitCode = exitError.ExitCode()
	}
	sleepData, readErr := os.ReadFile(sleepLog)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatal(readErr)
	}
	release.mu.Lock()
	defer release.mu.Unlock()
	return uploadScriptResult{
		exitCode: exitCode,
		stdout:   stdout.String(),
		stderr:   stderr.String(),
		requests: release.posts,
		sleeps:   string(sleepData),
	}, append([]string(nil), release.log...)
}

func requireRequests(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A server that takes the upload and never answers used to hang the script
// for good (the 2026-12-11 nightly). The transfer is now aborted, the release
// is checked for what the attempt left, and the upload is sent again.
func TestGitHubReleaseUploadRetriesWhenTheServerNeverAnswers(t *testing.T) {
	t.Parallel()
	release := &fakeRelease{asset: []byte("asset payload"), uploads: []uploadBehavior{neverAnswers, accepts}}
	result, requests := runUploadAgainst(t, release, 2)
	requireRequests(t, requests, "POST "+stallReleaseAssets, "GET "+stallReleaseAssets, "POST "+stallReleaseAssets)
	if result.exitCode != 0 || !strings.Contains(result.stdout, `"state":"uploaded"`) || result.sleeps != "0\n" {
		t.Fatalf("never-answered upload = %+v", result)
	}
	for _, want := range []string{"curl transport error 28", "retrying in 0s (1/2)"} {
		if !strings.Contains(result.stderr, want) {
			t.Errorf("stall diagnostic lacks %q: %s", want, result.stderr)
		}
	}
	if strings.Contains(result.stderr, "test-token") {
		t.Fatal("stall diagnostic exposed the bearer token")
	}
}

// A server that stops reading partway through the body used to hang it too.
func TestGitHubReleaseUploadRetriesWhenTheBodyStalls(t *testing.T) {
	t.Parallel()
	// larger than any socket buffers, so the client cannot finish sending
	asset := bytes.Repeat([]byte("urnetwork stalled upload "), (32<<20)/25)
	release := &fakeRelease{asset: asset, uploads: []uploadBehavior{stallsMidBody, accepts}}
	result, requests := runUploadAgainst(t, release, 2)
	requireRequests(t, requests, "POST "+stallReleaseAssets, "GET "+stallReleaseAssets, "POST "+stallReleaseAssets)
	if result.exitCode != 0 || !strings.Contains(result.stdout, fmt.Sprintf(`"size":%d`, len(asset))) {
		t.Fatalf("mid-body stall = %+v", result)
	}
	if !strings.Contains(result.stderr, "curl transport error 28") {
		t.Fatalf("mid-body stall diagnostic missing: %s", result.stderr)
	}
}

// GitHub keeps an aborted upload as an asset in state "starter", and a second
// upload of that name fails with 422 already_exists. The leftover is deleted
// before the upload is sent again.
func TestGitHubReleaseUploadDeletesTheStarterAssetBeforeRetrying(t *testing.T) {
	t.Parallel()
	release := &fakeRelease{asset: []byte("asset payload"), uploads: []uploadBehavior{startsThenStalls, accepts}}
	result, requests := runUploadAgainst(t, release, 2)
	requireRequests(t, requests,
		"POST "+stallReleaseAssets,
		"GET "+stallReleaseAssets,
		"DELETE "+stallReleaseAsset+"9",
		"POST "+stallReleaseAssets,
	)
	if result.exitCode != 0 || !strings.Contains(result.stdout, `"id":10`) {
		t.Fatalf("starter cleanup = %+v", result)
	}
	if !strings.Contains(result.stderr, `deleted asset 9, the incomplete ("starter") upload`) {
		t.Fatalf("starter cleanup diagnostic missing: %s", result.stderr)
	}
	if len(release.assets) != 1 || release.assets[0]["state"] != "uploaded" {
		t.Fatalf("release assets after the retry = %v, want the one uploaded asset", release.assets)
	}
}

// When the upload landed and only the answer stalled, the asset on the release
// has this file's size and sha256: that is success, with no second upload.
func TestGitHubReleaseUploadKeepsAnUploadThatLandedBeforeTheAnswerStalled(t *testing.T) {
	t.Parallel()
	release := &fakeRelease{asset: []byte("asset payload"), uploads: []uploadBehavior{landsThenStalls}}
	result, requests := runUploadAgainst(t, release, 2)
	requireRequests(t, requests, "POST "+stallReleaseAssets, "GET "+stallReleaseAssets)
	if result.exitCode != 0 || !strings.Contains(result.stdout, `"id":9`) || !strings.Contains(result.stdout, `"state":"uploaded"`) {
		t.Fatalf("landed upload = %+v", result)
	}
	if !strings.Contains(result.stderr, "upload landed") {
		t.Fatalf("landed upload diagnostic missing: %s", result.stderr)
	}
}

// An uploaded asset of the name with other content is never deleted or
// replaced: the upload fails.
func TestGitHubReleaseUploadLeavesADifferentUploadedAssetAlone(t *testing.T) {
	t.Parallel()
	release := &fakeRelease{asset: []byte("asset payload"), uploads: []uploadBehavior{replacedThenStalls, accepts}}
	result, requests := runUploadAgainst(t, release, 4)
	requireRequests(t, requests, "POST "+stallReleaseAssets, "GET "+stallReleaseAssets)
	if result.exitCode != 22 || !strings.Contains(result.stderr, "leaving it alone") {
		t.Fatalf("conflicting asset = %+v", result)
	}
}

// Stalls are retried within the attempt budget, then the upload fails with
// curl's timeout status.
func TestGitHubReleaseUploadStallRetriesAreBounded(t *testing.T) {
	t.Parallel()
	release := &fakeRelease{asset: []byte("asset payload"), uploads: []uploadBehavior{neverAnswers}}
	result, requests := runUploadAgainst(t, release, 2)
	requireRequests(t, requests, "POST "+stallReleaseAssets, "GET "+stallReleaseAssets, "POST "+stallReleaseAssets)
	if result.exitCode != 28 || !strings.Contains(result.stderr, "retry limit reached (2/2)") {
		t.Fatalf("bounded stall retries = %+v", result)
	}
}

// GitHub's upload server refuses a key that has used up its hour without the
// headers that say when the hour ends. The script used to wait its short
// backoffs, far less than an hour, and give the release up.
func TestGitHubReleaseUploadWaitsForTheEndOfTheHourTheAPINames(t *testing.T) {
	t.Parallel()
	hourUsedUp := func(_ *fakeRelease, writer http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		writer.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(writer, `{"message":"API rate limit exceeded for user ID 1."}`)
	}
	// Within the test's budget of 10 seconds, and not one of the backoffs, which are 0 here.
	reset := time.Now().Add(8 * time.Second).Unix()
	limits := func(remaining int, reset string) string {
		return fmt.Sprintf(`{"resources":{"core":{"limit":60,"remaining":%d,"reset":%s}}}`, remaining, reset)
	}
	for _, testCase := range []struct {
		name, limits string
		waits        bool
	}{
		{"the hour is used up", limits(0, fmt.Sprint(reset)), true},
		{"the hour isn't used up", limits(3, fmt.Sprint(reset)), false},
		{"no usable time", limits(0, `"soon"`), false},
		{"not JSON", "<html>", false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			release := &fakeRelease{asset: []byte("asset payload"), uploads: []uploadBehavior{hourUsedUp, accepts}, limits: testCase.limits}
			result, requests := runUploadAgainst(t, release, 2)
			requireRequests(t, requests, "POST "+stallReleaseAssets, "GET /rate_limit", "POST "+stallReleaseAssets)
			if result.exitCode != 0 || !strings.Contains(result.stdout, `"state":"uploaded"`) {
				t.Fatalf("upload after the hour ended = %+v", result)
			}
			slept, err := strconv.Atoi(strings.TrimSpace(result.sleeps))
			if err != nil || (0 < slept) != testCase.waits || 9 < slept {
				t.Fatalf("waited %q; the hour ends within 9 seconds, and only its end may set a wait", result.sleeps)
			}
			named := strings.Contains(result.stderr, "hourly limit, wait set by the API's rate_limit answer; GitHub allows this key only 60 requests an hour (usual: 5000)")
			if named != testCase.waits || strings.Contains(result.stderr, "test-token") {
				t.Fatalf("diagnostic: %s", result.stderr)
			}
		})
	}
}

// Every VirusTotal request carries a connect timeout and a stall abort; one
// that fails on the network is tried at most three times, 10 seconds apart,
// and an HTTP error is not tried again. The last try's output and status go
// to the callers' existing handling.
func TestVirusTotalRequestsTimeOutAndRetry(t *testing.T) {
	helper := componentFunctions(t, "virustotal_curl")
	if helper == "" {
		t.Fatal("missing production virustotal_curl helper")
	}
	const harness = `
fake_curl () {
    local n=$(( $(cat "$STATE/count" 2>/dev/null || print 0) + 1 ))
    print -r -- $n > "$STATE/count"
    print -r -- "call $n: $*" >> "$STATE/log"
    local -a statuses=(${=STATUSES})
    print -r -- "{\"try\":$n}"
    return ${statuses[n]:-${statuses[-1]}}
}
sleep () { print -r -- "sleep $1" >> "$STATE/log"; }
BUILD_CURL=(fake_curl)
eval "$1"
out=$(virustotal_curl --max-time 60 -H 'Accept: application/json' https://www.virustotal.com/api/v3/analyses/x)
print -r -- "status $? output $out" >> "$STATE/log"
`
	call := func(n int) string {
		return fmt.Sprintf("call %d: --connect-timeout 30 --speed-limit 1024 --speed-time 120 --max-time 60 -H Accept: application/json https://www.virustotal.com/api/v3/analyses/x", n)
	}
	for _, testCase := range []struct {
		statuses string
		want     []string
	}{
		{"28 7 0", []string{call(1), "sleep 10", call(2), "sleep 10", call(3), `status 0 output {"try":3}`}},
		{"28 28 28 0", []string{call(1), "sleep 10", call(2), "sleep 10", call(3), `status 28 output {"try":3}`}},
		{"22 0", []string{call(1), `status 22 output {"try":1}`}},
		{"0", []string{call(1), `status 0 output {"try":1}`}},
	} {
		state := t.TempDir()
		command := exec.Command("zsh", "-f", "-c", harness, "virustotal-curl-test", helper)
		command.Env = environmentWith("STATE="+state, "STATUSES="+testCase.statuses)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("statuses %s: %v\n%s", testCase.statuses, err, output)
		}
		log, err := os.ReadFile(filepath.Join(state, "log"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(log)); got != strings.Join(testCase.want, "\n") {
			t.Errorf("statuses %s:\n%s\nwant:\n%s", testCase.statuses, got, strings.Join(testCase.want, "\n"))
		}
	}
}

// Each of run.sh's VirusTotal requests goes through virustotal_curl: the GETs
// also cap their own time, the upload only stalls out, and the verdict polls
// stop at a deadline however slow each one is.
func TestRunVirusTotalRequestsCannotHang(t *testing.T) {
	source := componentFunctions(t, "virustotal", "virustotal_verify")
	if strings.Contains(source, "$BUILD_CURL") {
		t.Fatal("a VirusTotal request bypasses virustotal_curl's timeouts")
	}
	if got := strings.Count(source, "`virustotal_curl \\\n"); got != 3 {
		t.Fatalf("%d VirusTotal requests use virustotal_curl, want 3", got)
	}
	if got := strings.Count(source, "`virustotal_curl \\\n            --max-time 60 \\\n"); got != 2 {
		t.Fatalf("%d VirusTotal GETs cap their time, want 2", got)
	}
	if !strings.Contains(source, "if (( SECONDS >= deadline )); then") {
		t.Fatal("virustotal_verify has no deadline")
	}
}
