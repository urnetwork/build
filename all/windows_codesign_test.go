package allbuild

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"
)

// The Authenticode step on the Windows installers (windows_codesign in
// run.sh). Until a certificate is configured it skips and says so. Once one
// is, it signs each MSI, verifies the signature as the pinned certificate's,
// and only then puts it in place of the MSI. A half configuration or a
// signature that fails stops the build with the MSIs as they were. The fake
// osslsigncode below records its arguments; the last test signs for real,
// with a self-made certificate and a local timestamp server.

const windowsCodesignSetup = `
printf 'fixture:%s\n' "$BUILD_HOME" >> "$event_log"
mkdir -p "$BUILD_HOME/out/windows"
for arch in x64 arm64; do
    printf 'msi %s\n' "$arch" > "$BUILD_HOME/out/windows/URnetwork-0.0.0-123-$arch.msi"
done
if [ -n "$REAL_MSI" ]; then
    rm -f "$BUILD_HOME/out/windows/"*.msi
    cp "$REAL_MSI" "$BUILD_HOME/out/windows/URnetwork-0.0.0-123-x64.msi"
fi
cat > "$BUILD_HOME/osslsigncode" <<'FAKE'
#!/bin/sh
printf 'osslsigncode:%s\n' "$*" >> "$BUILD_HOME/events"
command="$1"
shift
input=
output=
while [ $# -gt 0 ]; do
    case "$1" in
        -in) input="$2"; shift 2 ;;
        -out) output="$2"; shift 2 ;;
        *) shift ;;
    esac
done
if [ "$command" = sign ]; then
    if [ "$FAKE_SIGN_FAIL" = 1 ]; then echo "the token refused" >&2; exit 1; fi
    { cat "$input"; printf 'signed\n'; } > "$output"
    exit 0
fi
if [ "$FAKE_VERIFY_FAIL" = 1 ]; then echo "leaf hash mismatch" >&2; exit 1; fi
tail -n 1 "$input" | grep -qx signed
FAKE
chmod +x "$BUILD_HOME/osslsigncode"
printf 'test-password\n' > "$BUILD_HOME/password"
printf 'p12\n' > "$BUILD_HOME/key.p12"
printf 'module\n' > "$BUILD_HOME/module.so"
printf 'chain\n' > "$BUILD_HOME/chain.pem"
case "$CONFIG" in
    pkcs12) export WINDOWS_CODESIGN_PKCS12="$BUILD_HOME/key.p12" WINDOWS_CODESIGN_PASSWORD_FILE="$BUILD_HOME/password" ;;
    pkcs12-no-password) export WINDOWS_CODESIGN_PKCS12="$BUILD_HOME/key.p12" ;;
    pkcs11) export WINDOWS_CODESIGN_PKCS11_MODULE="$BUILD_HOME/module.so" WINDOWS_CODESIGN_PKCS11_KEY='pkcs11:object=key' WINDOWS_CODESIGN_CERT="$BUILD_HOME/chain.pem" ;;
    pkcs11-no-key) export WINDOWS_CODESIGN_PKCS11_MODULE="$BUILD_HOME/module.so" WINDOWS_CODESIGN_CERT="$BUILD_HOME/chain.pem" ;;
    both) export WINDOWS_CODESIGN_PKCS12="$BUILD_HOME/key.p12" WINDOWS_CODESIGN_PASSWORD_FILE="$BUILD_HOME/password" WINDOWS_CODESIGN_PKCS11_MODULE="$BUILD_HOME/module.so" ;;
esac
if [ -z "$OSSLSIGNCODE" ]; then export OSSLSIGNCODE="$BUILD_HOME/osslsigncode"; fi
builder_message() { printf 'message:%s\n' "$1" >> "$event_log"; }
`

// the production call site: sign, stop on failure, then the stage completes
const windowsCodesignRun = `
windows_codesign "$BUILD_HOME/out/windows"
error_trap 'windows code signing'
printf 'release-completed\n' >> "$event_log"
`

const windowsCodesignPin = "1111111111111111111111111111111111111111111111111111111111111111"

func runWindowsCodesign(t *testing.T, overrides ...string) componentResult {
	t.Helper()
	setup := componentFunctions(t, "windows_codesign") + windowsCodesignSetup
	// nothing from the environment of whoever runs the tests
	defaults := []string{"CONFIG=", "REAL_MSI=", "OSSLSIGNCODE=", "FAKE_SIGN_FAIL=", "FAKE_VERIFY_FAIL=",
		"WINDOWS_CODESIGN_PKCS11_MODULE=", "WINDOWS_CODESIGN_PKCS11_KEY=", "WINDOWS_CODESIGN_CERT=",
		"WINDOWS_CODESIGN_PKCS12=", "WINDOWS_CODESIGN_PASSWORD_FILE=", "WINDOWS_CODESIGN_CA_FILE=",
		"WINDOWS_CODESIGN_TSA_CA_FILE=", "WINDOWS_CODESIGN_LEAF_SHA256=" + windowsCodesignPin,
		"WINDOWS_CODESIGN_TIMESTAMP_URL=http://timestamp.example.test"}
	return runComponent(t, windowsCodesignRun, setup, append(defaults, overrides...)...)
}

func windowsCodesignDir(t *testing.T, result componentResult) string {
	t.Helper()
	for _, line := range strings.Split(result.events, "\n") {
		if dir, ok := strings.CutPrefix(line, "fixture:"); ok {
			return filepath.Join(dir, "out", "windows")
		}
	}
	t.Fatalf("no fixture path in events:\n%s", result.events)
	return ""
}

// The MSIs, by name, and that nothing else (no half-signed copy) is left.
func windowsCodesignOutputs(t *testing.T, result componentResult) map[string]string {
	t.Helper()
	dir := windowsCodesignDir(t, result)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".msi") {
			t.Errorf("left behind: %s", entry.Name())
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = string(data)
	}
	return files
}

func TestWindowsCodesignSkipsUntilConfigured(t *testing.T) {
	result := runWindowsCodesign(t, "WINDOWS_CODESIGN_LEAF_SHA256=", "WINDOWS_CODESIGN_TIMESTAMP_URL=")
	if result.exitCode != 0 || !strings.Contains(result.events, "release-completed") {
		t.Fatalf("exit %d\n%s\n%s", result.exitCode, result.events, result.output)
	}
	if !strings.Contains(result.events, "message:windows code signing skipped: no certificate is configured") {
		t.Fatalf("the skip is not said:\n%s", result.events)
	}
	if strings.Contains(result.events, "osslsigncode:") {
		t.Fatalf("osslsigncode ran without a certificate:\n%s", result.events)
	}
	files := windowsCodesignOutputs(t, result)
	if files["URnetwork-0.0.0-123-x64.msi"] != "msi x64\n" || files["URnetwork-0.0.0-123-arm64.msi"] != "msi arm64\n" {
		t.Fatalf("the MSIs changed: %q", files)
	}
}

func TestWindowsCodesignSignsVerifiesThenReplaces(t *testing.T) {
	for _, c := range []struct {
		config string
		key    string
	}{
		{"pkcs12", "-pkcs12 %[1]s/key.p12 -readpass %[1]s/password"},
		{"pkcs11", "-pkcs11module %[1]s/module.so -key pkcs11:object=key -certs %[1]s/chain.pem"},
	} {
		t.Run(c.config, func(t *testing.T) {
			result := runWindowsCodesign(t, "CONFIG="+c.config,
				"WINDOWS_CODESIGN_TIMESTAMP_URL=http://timestamp.example.test https://timestamp2.example.test")
			if result.exitCode != 0 || !strings.Contains(result.events, "release-completed") {
				t.Fatalf("exit %d\n%s\n%s", result.exitCode, result.events, result.output)
			}
			files := windowsCodesignOutputs(t, result)
			if len(files) != 2 {
				t.Fatalf("%q", files)
			}
			home := filepath.Dir(filepath.Dir(windowsCodesignDir(t, result)))
			key := fmt.Sprintf(c.key, home)
			for name, content := range files {
				if content != "msi "+strings.TrimSuffix(strings.TrimPrefix(name, "URnetwork-0.0.0-123-"), ".msi")+"\nsigned\n" {
					t.Fatalf("%s is not the signed file: %q", name, content)
				}
				msi := filepath.Join(home, "out", "windows", name)
				sign := "osslsigncode:sign " + key + " -h sha256 -add-msi-dse -n URnetwork -i https://ur.io" +
					" -ts http://timestamp.example.test -ts https://timestamp2.example.test -in " + msi + " -out " + msi + ".signing\n"
				verify := "osslsigncode:verify -require-leaf-hash sha256:" + windowsCodesignPin + " -ignore-cdp -in " + msi + ".signing\n"
				done := "message:windows code signing: signed and verified " + name + "\n"
				at := strings.Index(result.events, sign)
				if at < 0 || !strings.Contains(result.events[at:], sign+verify+done) {
					t.Fatalf("want sign, verify, done for %s:\n%s", name, result.events)
				}
			}
			if strings.Contains(result.events+result.output, "test-password") {
				t.Fatal("the password left its file")
			}
		})
	}
}

func TestWindowsCodesignStopsWithTheMsisUntouched(t *testing.T) {
	for _, c := range []struct {
		name      string
		overrides []string
		want      string
	}{
		{"PKCS#12 without its password", []string{"CONFIG=pkcs12-no-password"}, "WINDOWS_CODESIGN_PKCS12 and WINDOWS_CODESIGN_PASSWORD_FILE must be readable files"},
		{"PKCS#11 without a key", []string{"CONFIG=pkcs11-no-key"}, "PKCS#11 needs"},
		{"both kinds", []string{"CONFIG=both"}, "configure PKCS#11 or PKCS#12, not both"},
		{"no pinned certificate", []string{"CONFIG=pkcs12", "WINDOWS_CODESIGN_LEAF_SHA256="}, "WINDOWS_CODESIGN_LEAF_SHA256 must be"},
		{"a pin that is not SHA-256", []string{"CONFIG=pkcs12", "WINDOWS_CODESIGN_LEAF_SHA256=ABCD"}, "WINDOWS_CODESIGN_LEAF_SHA256 must be"},
		{"no timestamp server", []string{"CONFIG=pkcs12", "WINDOWS_CODESIGN_TIMESTAMP_URL="}, "WINDOWS_CODESIGN_TIMESTAMP_URL must name"},
		{"a timestamp server that is not http", []string{"CONFIG=pkcs12", "WINDOWS_CODESIGN_TIMESTAMP_URL=ftp://timestamp.example.test"}, "is not an http(s) timestamp server"},
		{"no osslsigncode", []string{"CONFIG=pkcs12", "OSSLSIGNCODE=/nonexistent/osslsigncode"}, "is not installed (brew install osslsigncode)"},
		{"signing fails", []string{"CONFIG=pkcs12", "FAKE_SIGN_FAIL=1"}, "signing URnetwork-0.0.0-123-arm64.msi failed: the token refused"},
		{"the signature does not verify", []string{"CONFIG=pkcs12", "FAKE_VERIFY_FAIL=1"}, "does not verify as WINDOWS_CODESIGN_LEAF_SHA256's certificate: leaf hash mismatch"},
	} {
		t.Run(c.name, func(t *testing.T) {
			result := runWindowsCodesign(t, c.overrides...)
			if result.exitCode == 0 || strings.Contains(result.events, "release-completed") {
				t.Fatalf("the build went on:\n%s", result.events)
			}
			if !strings.Contains(result.events, "message:error: windows code signing: ") || !strings.Contains(result.events, c.want) ||
				!strings.Contains(result.events, "message:error(") {
				t.Fatalf("want the reason %q:\n%s", c.want, result.events)
			}
			files := windowsCodesignOutputs(t, result)
			if files["URnetwork-0.0.0-123-x64.msi"] != "msi x64\n" || files["URnetwork-0.0.0-123-arm64.msi"] != "msi arm64\n" {
				t.Fatalf("the MSIs changed: %q", files)
			}
		})
	}
}

// Signed after the VM build is checked and before the stage is sealed, so a
// resumed run keeps the signed MSIs, and before any MSI is uploaded.
func TestWindowsCodesignBeforeReleaseComplete(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	callSite := "error_trap 'required windows artifacts'\nwindows_codesign \"$DESKTOP_OUT/windows\"\n" +
		"error_trap 'windows code signing'\nrelease_complete windows "
	upload := `github_release_upload "$(basename "$msi")" "$msi"`
	if strings.Count(source, callSite) != 1 || strings.Count(source, upload) != 1 {
		t.Fatal("want one call of windows_codesign between the artifact check and release_complete windows")
	}
	if strings.Index(source, callSite) > strings.Index(source, upload) {
		t.Fatal("the MSIs are uploaded before they are signed")
	}
}

// A real signature with a self-made certificate: a test CA, a code-signing
// certificate it issued, the key as PKCS#12, and a local RFC 3161 timestamp
// server (openssl ts). The certificates and the timestamp server are checked
// with openssl alone; the signing needs osslsigncode (OSSLSIGNCODE, or on
// PATH) and is skipped without it.
func TestWindowsCodesignSelfMadeCertificate(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
	dir := t.TempDir()
	run := func(name string, args ...string) {
		t.Helper()
		command := exec.Command(name, args...)
		command.Dir = dir
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
		}
	}
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("leaf.ext", "basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=critical,codeSigning\n")
	write("tsa.ext", "basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=critical,timeStamping\n")
	run("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "ca.key", "-out", "ca.pem", "-days", "2",
		"-subj", "/CN=URnetwork Test CA", "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign,cRLSign")
	for i, name := range []string{"leaf", "other", "tsa"} {
		extensions := "leaf.ext"
		if name == "tsa" {
			extensions = "tsa.ext"
		}
		run("openssl", "req", "-newkey", "rsa:2048", "-nodes", "-keyout", name+".key", "-out", name+".csr", "-subj", "/CN=URnetwork Test "+name)
		run("openssl", "x509", "-req", "-in", name+".csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-set_serial", fmt.Sprint(i+2),
			"-days", "2", "-extfile", extensions, "-out", name+".pem")
	}
	password := write("password", "test-password\n")
	run("openssl", "pkcs12", "-export", "-inkey", "leaf.key", "-in", "leaf.pem", "-certfile", "ca.pem", "-out", "leaf.p12",
		"-passout", "file:"+password)
	certificateSha256 := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(data)
		if block == nil {
			t.Fatalf("%s is not PEM", name)
		}
		sum := sha256.Sum256(block.Bytes)
		return hex.EncodeToString(sum[:])
	}
	pin, otherPin := certificateSha256("leaf.pem"), certificateSha256("other.pem")
	ca := filepath.Join(dir, "ca.pem")
	timestamps := timestampServer(t, dir)

	// the timestamp server answers a query that openssl verifies
	original := minimalCompoundFile()
	msi := filepath.Join(dir, "unsigned.msi")
	if err := os.WriteFile(msi, original, 0o600); err != nil {
		t.Fatal(err)
	}
	run("openssl", "ts", "-query", "-data", msi, "-sha256", "-cert", "-out", "check.tsq")
	query, err := os.ReadFile(filepath.Join(dir, "check.tsq"))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post(timestamps.URL, "application/timestamp-query", bytes.NewReader(query))
	if err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("timestamp server: %d %v\n%s", response.StatusCode, err, reply)
	}
	write("check.tsr", string(reply))
	run("openssl", "ts", "-verify", "-in", "check.tsr", "-queryfile", "check.tsq", "-CAfile", "ca.pem")

	tool := os.Getenv("OSSLSIGNCODE")
	if tool == "" {
		tool, err = exec.LookPath("osslsigncode")
		if err != nil {
			t.Skip("osslsigncode is not installed (brew install osslsigncode, or set OSSLSIGNCODE): the certificates and the timestamp server are checked, the signing is not")
		}
	}
	config := []string{"REAL_MSI=" + msi, "OSSLSIGNCODE=" + tool,
		"WINDOWS_CODESIGN_PKCS12=" + filepath.Join(dir, "leaf.p12"), "WINDOWS_CODESIGN_PASSWORD_FILE=" + password,
		"WINDOWS_CODESIGN_TIMESTAMP_URL=" + timestamps.URL, "WINDOWS_CODESIGN_CA_FILE=" + ca, "WINDOWS_CODESIGN_TSA_CA_FILE=" + ca}

	result := runWindowsCodesign(t, append(config, "WINDOWS_CODESIGN_LEAF_SHA256="+pin)...)
	if result.exitCode != 0 || !strings.Contains(result.events, "message:windows code signing: signed and verified URnetwork-0.0.0-123-x64.msi") {
		t.Fatalf("exit %d\n%s\n%s", result.exitCode, result.events, result.output)
	}
	signed := filepath.Join(windowsCodesignDir(t, result), "URnetwork-0.0.0-123-x64.msi")
	data, err := os.ReadFile(signed)
	if err != nil || bytes.Equal(data, original) {
		t.Fatalf("the MSI was not replaced by its signed copy: %v", err)
	}
	// checked again here, apart from the step: chain, timestamp and certificate
	verify := func(leaf string) error {
		output, err := exec.Command(tool, "verify", "-in", signed, "-CAfile", ca, "-TSA-CAfile", ca, "-ignore-cdp",
			"-require-leaf-hash", "sha256:"+leaf).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v\n%s", err, output)
		}
		return nil
	}
	if err := verify(pin); err != nil {
		t.Fatalf("the signed MSI does not verify: %v", err)
	}
	if verify(otherPin) == nil {
		t.Fatal("the signed MSI verifies as another certificate's")
	}

	// a pin of another certificate stops the build, the MSI as it was
	result = runWindowsCodesign(t, append(config, "WINDOWS_CODESIGN_LEAF_SHA256="+otherPin)...)
	if result.exitCode == 0 || !strings.Contains(result.events, "does not verify as WINDOWS_CODESIGN_LEAF_SHA256's certificate") {
		t.Fatalf("exit %d\n%s", result.exitCode, result.events)
	}
	if data, err := os.ReadFile(filepath.Join(windowsCodesignDir(t, result), "URnetwork-0.0.0-123-x64.msi")); err != nil || !bytes.Equal(data, original) {
		t.Fatalf("the MSI changed though its signature was refused: %v", err)
	}
}

// A local RFC 3161 timestamp server: openssl ts answers each query with a
// timestamp signed by tsa.pem, a certificate of the test CA.
func timestampServer(t *testing.T, dir string) *httptest.Server {
	t.Helper()
	config := filepath.Join(dir, "ts.cnf")
	content := fmt.Sprintf(`[ tsa ]
default_tsa = tsa_config
[ tsa_config ]
serial = %[1]s/tsaserial
signer_cert = %[1]s/tsa.pem
certs = %[1]s/ca.pem
signer_key = %[1]s/tsa.key
signer_digest = sha256
default_policy = 1.2.3.4.1
digests = sha256, sha384, sha512
accuracy = secs:1
ordering = yes
tsa_name = no
ess_cert_id_chain = no
ess_cert_id_alg = sha256
`, dir)
	if err := os.WriteFile(config, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tsaserial"), []byte("01\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var lock sync.Mutex
	queries := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lock.Lock()
		defer lock.Unlock()
		queries++
		request := filepath.Join(dir, fmt.Sprintf("query-%d.tsq", queries))
		reply := filepath.Join(dir, fmt.Sprintf("reply-%d.tsr", queries))
		if err := os.WriteFile(request, query, 0o600); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		command := exec.Command("openssl", "ts", "-reply", "-config", config, "-queryfile", request, "-out", reply)
		command.Dir = dir
		if output, err := command.CombinedOutput(); err != nil {
			http.Error(w, string(output), http.StatusInternalServerError)
			return
		}
		data, err := os.ReadFile(reply)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/timestamp-reply")
		w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server
}

// A minimal compound file, the container an MSI is, with one 4 KiB stream:
// enough for osslsigncode to sign and verify as an MSI (Windows Installer
// would not install it). Version 3, 512-byte sectors: sector 0 is the FAT,
// sector 1 the directory, sectors 2 to 9 the stream.
func minimalCompoundFile() []byte {
	const (
		sector     = 512
		free       = 0xFFFFFFFF
		endOfChain = 0xFFFFFFFE
		fatSector  = 0xFFFFFFFD
		noStream   = 0xFFFFFFFF
	)
	le := binary.LittleEndian
	file := make([]byte, sector*11)
	header := file[:sector]
	copy(header, []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1})
	le.PutUint16(header[0x18:], 0x003E)
	le.PutUint16(header[0x1A:], 3)
	le.PutUint16(header[0x1C:], 0xFFFE)
	le.PutUint16(header[0x1E:], 9)
	le.PutUint16(header[0x20:], 6)
	le.PutUint32(header[0x2C:], 1)
	le.PutUint32(header[0x30:], 1)
	le.PutUint32(header[0x38:], 0x1000)
	le.PutUint32(header[0x3C:], endOfChain)
	le.PutUint32(header[0x44:], endOfChain)
	le.PutUint32(header[0x4C:], 0)
	for i := 1; i < 109; i++ {
		le.PutUint32(header[0x4C+4*i:], free)
	}
	at := func(n int) []byte { return file[sector*(n+1) : sector*(n+2)] }
	fat := at(0)
	for i := 0; i < sector/4; i++ {
		le.PutUint32(fat[4*i:], free)
	}
	le.PutUint32(fat[0:], fatSector)
	le.PutUint32(fat[4:], endOfChain)
	for n := 2; n < 9; n++ {
		le.PutUint32(fat[4*n:], uint32(n+1))
	}
	le.PutUint32(fat[4*9:], endOfChain)
	directory := at(1)
	entry := func(i int, name string, kind byte, child, start, size uint32) {
		e := directory[128*i : 128*(i+1)]
		if name != "" {
			units := utf16.Encode([]rune(name))
			for j, u := range units {
				le.PutUint16(e[2*j:], u)
			}
			le.PutUint16(e[64:], uint16(2*(len(units)+1)))
			e[67] = 1
		}
		e[66] = kind
		le.PutUint32(e[68:], noStream)
		le.PutUint32(e[72:], noStream)
		le.PutUint32(e[76:], child)
		le.PutUint32(e[116:], start)
		le.PutUint32(e[120:], size)
	}
	entry(0, "Root Entry", 5, 1, endOfChain, 0)
	entry(1, "urnetwork", 2, noStream, 2, 8*sector)
	entry(2, "", 0, noStream, 0, 0)
	entry(3, "", 0, noStream, 0, 0)
	for n := 2; n < 10; n++ {
		for i := range at(n) {
			at(n)[i] = byte(n*31 + i)
		}
	}
	return file
}
