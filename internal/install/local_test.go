package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/confighub/cub-server/internal/config"
)

// --- server.env ---------------------------------------------------------------

// A value is everything after the first "=", as it is: the signing key is JSON,
// and a database URL has "=" in its query.
func TestParseLocalEnvTakesValuesVerbatim(t *testing.T) {
	env, err := parseLocalEnv([]byte(`# a comment

PORT=9090
KEY={"kty":"OKP","x":"a=b"}
DATABASE_URL=postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable
EMPTY=
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PORT":         "9090",
		"KEY":          `{"kty":"OKP","x":"a=b"}`,
		"DATABASE_URL": "postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable",
		"EMPTY":        "",
	}
	if len(env) != len(want) {
		t.Fatalf("read %d variables, want %d: %v", len(env), len(want), env)
	}
	for name, value := range want {
		if got := env.get(name); got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}
}

// A line that is not a variable is refused with its number, not skipped: the
// file is edited by hand, and a skipped line is a setting that silently did
// not apply.
func TestParseLocalEnvRefusesALineThatIsNotAVariable(t *testing.T) {
	_, err := parseLocalEnv([]byte("PORT=1\nexport FOO bar\n"))
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("got %v, want an error naming line 2", err)
	}
}

// What the first `up` writes must read back as the settings it was written
// from, since the file is the only record of the ports.
func TestDefaultLocalEnvReadsBackItsPorts(t *testing.T) {
	pair, err := config.GenerateAdminKeypair()
	if err != nil {
		t.Fatal(err)
	}
	ports := localPorts{API: 41001, OCI: 41002, UI: 41003, Postgres: 41004}
	vars, err := defaultLocalVars(ports, pair.PublicJWK)
	if err != nil {
		t.Fatal(err)
	}
	env, err := parseLocalEnv(renderLocalEnv(vars))
	if err != nil {
		t.Fatal(err)
	}
	s, err := settingsOf(env, "server.env")
	if err != nil {
		t.Fatal(err)
	}
	if s.Ports != ports {
		t.Errorf("ports read back as %+v, want %+v", s.Ports, ports)
	}
	if s.APIURL != "http://localhost:41001" || s.UIURL != "http://localhost:41003" {
		t.Errorf("URLs read back as %s and %s", s.APIURL, s.UIURL)
	}
	// Quotas are for an instance run in earnest; a laptop's is for trying things.
	// Unset is off, which is the server's own default.
	if got, _ := lookupLocalEnv(env, "CONFIGHUB_LISTEN_ADDRESS"); got != "127.0.0.1" {
		t.Errorf("CONFIGHUB_LISTEN_ADDRESS = %q in a new server.env, want 127.0.0.1", got)
	}
	if _, set := lookupLocalEnv(env, "CONFIGHUB_QUOTA_ENABLED"); set {
		t.Error("CONFIGHUB_QUOTA_ENABLED is in a new server.env; a local instance leaves quotas off by leaving it out")
	}
	for _, name := range []string{config.AdminJWKEnv, config.SigningKeyEnv, "OCI_EXTERNAL_PORT"} {
		if env.get(name) == "" {
			t.Errorf("%s is missing from a new server.env", name)
		}
	}
	// The UI container's own variable has no reader here.
	if env.get("CONFIGHUB_URL") != "" {
		t.Error("CONFIGHUB_URL, which only a UI container reads, is in server.env")
	}
	// It names a directory of one version, and the file outlives an upgrade.
	if env.get("CONFIGHUB_MIGRATIONS") != "" {
		t.Error("CONFIGHUB_MIGRATIONS is in server.env")
	}
}

func TestSettingsOfExplainsABadFile(t *testing.T) {
	base := "PORT=1001\nOCI_PORT=1002\nCONFIGHUB_UI_URL=http://localhost:1003\nDATABASE_URL=postgres://postgres@127.0.0.1:1004/postgres\n"
	for name, tc := range map[string]struct{ from, to, want string }{
		"port not a number":  {"PORT=1001", "PORT=abc", "PORT must be a port number"},
		"ui elsewhere":       {"http://localhost:1003", "https://ui.example.com", "CONFIGHUB_UI_URL"},
		"database elsewhere": {"127.0.0.1:1004", "db.example.com:5432", "DATABASE_URL"},
		"same port twice":    {"OCI_PORT=1002", "OCI_PORT=1001", "same port"},
	} {
		env, err := parseLocalEnv([]byte(strings.Replace(base, tc.from, tc.to, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := settingsOf(env, "server.env"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, tc.want)
		}
	}
}

// The server is started with the file's variables and where its migrations
// are, and with nothing else from the shell `up` ran in.
func TestLocalServerEnvIsBuiltNotInherited(t *testing.T) {
	t.Setenv("KEYCLOAK_REALM", "from-the-shell")
	t.Setenv("HOME", "/Users/someone")
	got := localServerEnv(localEnv{{"PORT", "1001"}}, "/cache/server/v1.2.3")
	joined := "\n" + strings.Join(got, "\n") + "\n"
	for _, want := range []string{"\nPORT=1001\n", "\nCONFIGHUB_MIGRATIONS=/cache/server/v1.2.3/migrations\n", "\nHOME=/Users/someone\n"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %v", strings.TrimSpace(want), got)
		}
	}
	if strings.Contains(joined, "KEYCLOAK_REALM") {
		t.Error("a variable of the shell reached the server")
	}
}

func lookupLocalEnv(env localEnv, name string) (string, bool) {
	for _, l := range env {
		if l.Name == name {
			return l.Value, true
		}
	}
	return "", false
}

// --- versions -----------------------------------------------------------------

// A release whose artifact was not published is passed over.
func TestNewestCommonNeedsBothArtifacts(t *testing.T) {
	got, err := newestCommon(
		[]string{"v0.11.9", "v0.11.10", "v0.11.11"},
		[]string{"v0.11.9", "v0.11.10", "latest"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got != "v0.11.10" {
		t.Errorf("chose %s, want v0.11.10, the newest with both a server and a UI", got)
	}
}

func TestResolveLocalVersion(t *testing.T) {
	old := newestLocalRelease
	newestLocalRelease = func(context.Context) (string, error) { return "v0.11.27", nil }
	defer func() { newestLocalRelease = old }()

	for name, tc := range map[string]struct {
		opts    LocalOptions
		current string
		want    string
		wantErr string
	}{
		"new instance gets the newest":     {LocalOptions{}, "", "v0.11.27", ""},
		"an instance keeps its version":    {LocalOptions{}, "v0.11.25", "v0.11.25", ""},
		"--upgrade moves it":               {LocalOptions{Upgrade: true}, "v0.11.25", "v0.11.27", ""},
		"--version names one":              {LocalOptions{Version: "v0.11.26"}, "v0.11.25", "v0.11.26", ""},
		"never back":                       {LocalOptions{Version: "v0.11.24"}, "v0.11.25", "", "cannot move back"},
		"not a version":                    {LocalOptions{Version: "latest"}, "", "", "not a ConfigHub version"},
		"archives come in pairs":           {LocalOptions{ServerArchive: "s.tgz", Version: "v0.11.26"}, "", "", "go together"},
		"archives need a version":          {LocalOptions{ServerArchive: "s.tgz", UIArchive: "u.tgz"}, "", "", "needs --version"},
		"archives with a version are fine": {LocalOptions{ServerArchive: "s.tgz", UIArchive: "u.tgz", Version: "v0.11.26"}, "", "v0.11.26", ""},
	} {
		got, err := resolveLocalVersion(context.Background(), discardUI(), &tc.opts, tc.current)
		switch {
		case tc.wantErr != "":
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%s: got %v, want an error containing %q", name, err, tc.wantErr)
			}
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case got != tc.want:
			t.Errorf("%s: chose %s, want %s", name, got, tc.want)
		}
	}
}

// --- the web UI's file server ---------------------------------------------------

func TestLocalUIHandler(t *testing.T) {
	dir := fstest.MapFS{
		"index.html":       {Data: []byte("<html>app</html>")},
		"favicon.svg":      {Data: []byte("<svg/>")},
		"assets/app-1a.js": {Data: []byte("console.log(1)")},
	}
	h := localUIHandler(dir, "http://localhost:41001")

	for name, tc := range map[string]struct {
		method, path string
		status       int
		body, cache  string
	}{
		"config says where the API is":   {"GET", "/config.json", 200, `{"apiBaseUrl":"http://localhost:41001"}`, "no-store"},
		"the app":                        {"GET", "/", 200, "<html>app</html>", "no-cache"},
		"a deep link loads the app":      {"GET", "/spaces/prod/units", 200, "<html>app</html>", "no-cache"},
		"an asset is cached for good":    {"GET", "/assets/app-1a.js", 200, "console.log(1)", "public, max-age=31536000, immutable"},
		"another file is revalidated":    {"GET", "/favicon.svg", 200, "<svg/>", "no-cache"},
		"a missing asset is not the app": {"GET", "/assets/gone.js", 404, "", ""},
		"nothing above the directory":    {"GET", "/../../etc/passwd", 200, "<html>app</html>", "no-cache"},
		"read only":                      {"POST", "/", 405, "", ""},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d", name, rec.Code, tc.status)
			continue
		}
		if tc.body != "" && strings.TrimSpace(rec.Body.String()) != tc.body {
			t.Errorf("%s: body %q, want %q", name, rec.Body.String(), tc.body)
		}
		if tc.cache != "" && rec.Header().Get("Cache-Control") != tc.cache {
			t.Errorf("%s: Cache-Control %q, want %q", name, rec.Header().Get("Cache-Control"), tc.cache)
		}
	}
}

// --- downloads ------------------------------------------------------------------

// fakeRegistry answers as ghcr.io does for a public repository: a 401 naming a
// token endpoint, then manifests and blobs for a bearer token.
type fakeRegistry struct {
	manifest string
	blobs    map[string][]byte
}

func (f *fakeRegistry) RoundTrip(r *http.Request) (*http.Response, error) {
	respond := func(status int, body string, header http.Header) (*http.Response, error) {
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: header,
			Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	if r.URL.Path == "/token" {
		return respond(200, `{"token":"anonymous"}`, nil)
	}
	if r.Header.Get("Authorization") != "Bearer anonymous" {
		return respond(401, "", http.Header{"Www-Authenticate": {`Bearer realm="https://registry.test/token",service="registry.test"`}})
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/manifests/v1.2.3"):
		return respond(200, f.manifest, nil)
	case strings.Contains(r.URL.Path, "/blobs/"):
		digest := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if b, ok := f.blobs[digest]; ok {
			return respond(200, string(b), nil)
		}
	}
	return respond(404, "", nil)
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestFetchArtifactAndDownload(t *testing.T) {
	archive := tarGz(t, map[string]string{"confighub": "binary", "migrations/1.sql": "select 1"})
	reg := &fakeRegistry{
		blobs: map[string][]byte{digestOf(archive): archive, digestOf([]byte("tampered")): []byte("something else")},
	}
	reg.manifest = fmt.Sprintf(`{"layers":[
		{"digest":%q,"size":%d,"annotations":{"org.opencontainers.image.title":"server.tar.gz"}},
		{"digest":%q,"size":8,"annotations":{"org.opencontainers.image.title":"tampered.txt"}}]}`,
		digestOf(archive), len(archive), digestOf([]byte("tampered")))

	oldRegistry, oldDownload, oldDefault := registryClient, downloadClient, http.DefaultTransport
	registryClient, downloadClient = &http.Client{Transport: reg}, &http.Client{Transport: reg}
	http.DefaultTransport = reg // pullToken makes its own client
	defer func() { registryClient, downloadClient, http.DefaultTransport = oldRegistry, oldDownload, oldDefault }()

	a, err := fetchArtifact(context.Background(), "registry.test/org/server", "v1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	file, ok := a.file("server.tar.gz")
	if !ok {
		t.Fatalf("the manifest's files were read as %+v", a.Files)
	}

	dir := t.TempDir()
	dest := filepath.Join(dir, "server.tar.gz")
	if err := a.download(context.Background(), file, dest); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := unpackInto(out, func(d string) error { return untarGz(dest, d) }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(out, "migrations", "1.sql")); string(got) != "select 1" {
		t.Errorf("unpacked migrations/1.sql as %q", got)
	}

	// A blob that is not what the manifest names is refused, and not left behind.
	bad, _ := a.file("tampered.txt")
	badDest := filepath.Join(dir, "tampered.txt")
	if err := a.download(context.Background(), bad, badDest); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Errorf("got %v, want a checksum error", err)
	}
	if exists(badDest) {
		t.Error("a file that failed its checksum was left on disk")
	}

	if _, err := fetchArtifact(context.Background(), "registry.test/org/server", "v9.9.9"); err == nil || !strings.Contains(err.Error(), "not published") {
		t.Errorf("got %v, want an error saying the version is not published", err)
	}
}

// An archive entry that would land outside the directory is refused.
func TestUntarGzRefusesAnEntryOutsideTheArchive(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "evil.tar.gz")
	if err := os.WriteFile(archive, tarGz(t, map[string]string{"../escaped": "x"}), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	os.MkdirAll(out, 0o700)
	if err := untarGz(archive, out); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("got %v, want a refusal", err)
	}
	if exists(filepath.Join(dir, "escaped")) {
		t.Error("the entry was written outside the directory")
	}
}

// A pid file whose pid belongs to some other program, as after a reboot, is
// not taken for a running instance.
func TestRunningPidChecksTheCommandLine(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if runningPid(pidFile, "no-such-program-name") != 0 {
		t.Error("a pid of another program was taken for the instance's process")
	}
	if runningPid(pidFile, filepath.Base(os.Args[0])) != os.Getpid() {
		t.Error("this process was not recognised by its own command line")
	}
}
