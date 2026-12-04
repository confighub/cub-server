package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/confighub/cub-server/internal/config"
)

// `cub server local`: a ConfigHub instance as plain processes on a Mac.
//
// PostgreSQL, the ConfigHub server and a file server for the web UI, each an
// ordinary process, with no Docker, no Kubernetes and no identity provider. It
// is for a first look at ConfigHub on a laptop; `cub server install` is how an
// instance runs in earnest. See docs/local-design.md.

// LocalAdminKeyName is the administrator's key in cub's key store. Its own
// name, beside DefaultAdminKeyName, so a local instance and a kind install can
// exist on one machine.
const LocalAdminKeyName = "confighub-local"

// LocalOptions are the flags of the `local` commands.
type LocalOptions struct {
	// Dir holds the instance. Empty is ~/.confighub/local.
	Dir string

	// Version is the ConfigHub version to run, as vX.Y.Z. Empty keeps the
	// version an instance is on, and is the newest release for a new one.
	Version string

	// Upgrade moves an existing instance to the newest release.
	Upgrade bool

	// ServerArchive and UIArchive are archives to use in place of downloads,
	// for a network that cannot reach the registry.
	ServerArchive, UIArchive string

	// PostgresDir is a PostgreSQL to use in place of the download: a directory
	// with bin/postgres, bin/initdb and bin/pg_ctl.
	PostgresDir string

	// Purge, on down, also deletes the instance.
	Purge bool
}

// localPaths is where a local instance keeps things.
type localPaths struct{ root string }

func (o *LocalOptions) paths() (localPaths, error) {
	if o.Dir != "" {
		abs, err := filepath.Abs(o.Dir)
		return localPaths{abs}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return localPaths{}, err
	}
	return localPaths{filepath.Join(home, ".confighub", "local")}, nil
}

func (p localPaths) env() string            { return filepath.Join(p.root, "server.env") }
func (p localPaths) version() string        { return filepath.Join(p.root, "version") }
func (p localPaths) license() string        { return filepath.Join(p.root, localLicenseFile) }
func (p localPaths) pgdata() string         { return filepath.Join(p.root, "pgdata") }
func (p localPaths) run() string            { return filepath.Join(p.root, "run") }
func (p localPaths) pid(n string) string    { return filepath.Join(p.run(), n+".pid") }
func (p localPaths) log(n string) string    { return filepath.Join(p.run(), n+".log") }
func (p localPaths) cache() string          { return filepath.Join(p.root, "cache") }
func (p localPaths) servers() string        { return filepath.Join(p.cache(), "server") }
func (p localPaths) server(v string) string { return filepath.Join(p.servers(), v) }
func (p localPaths) ui(v string) string     { return filepath.Join(p.cache(), "ui", v) }
func (p localPaths) postgres() string {
	return filepath.Join(p.cache(), "postgres", localPostgresVersion)
}
func (p localPaths) postmasterPid() string { return filepath.Join(p.pgdata(), "postmaster.pid") }

// The command lines the instance's processes are recognised by.
const (
	localServerArg = "serve"
	localUICommand = "serve-ui"
)

// requireLocalPlatform refuses everything but a Mac with Apple silicon, which
// is the one platform the server is published for as a binary.
func requireLocalPlatform() error {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		return nil
	}
	return fmt.Errorf("cub server local runs on a Mac with Apple silicon only (this is %s/%s).\n"+
		"    Install ConfigHub into Kubernetes instead, with: cub server install", runtime.GOOS, runtime.GOARCH)
}

// localVersion reads the version an instance is on, or "".
func localVersion(p localPaths) string {
	data, err := os.ReadFile(p.version())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// parseRelease reads vX.Y.Z.
func parseRelease(v string) ([3]int, bool) {
	parsed, _, ok := serverVersion("x:" + v)
	return parsed, ok
}

// newestLocalRelease is the newest release that has both a server and a UI
// artifact. A release whose artifact was not published is passed over, so one
// failed publish does not break every new instance.
var newestLocalRelease = func(ctx context.Context) (string, error) {
	serverTags, err := listTags(ctx, LocalServerRepo)
	if err != nil {
		return "", err
	}
	uiTags, err := listTags(ctx, LocalUIRepo)
	if err != nil {
		return "", err
	}
	return newestCommon(serverTags, uiTags)
}

func newestCommon(a, b []string) (string, error) {
	in := map[string]bool{}
	for _, t := range a {
		in[t] = true
	}
	var both []string
	for _, t := range b {
		if in[t] {
			both = append(both, t)
		}
	}
	return highestSemver(both)
}

// resolveLocalVersion decides which ConfigHub version `up` runs.
func resolveLocalVersion(ctx context.Context, u UI, o *LocalOptions, current string) (string, error) {
	if (o.ServerArchive == "") != (o.UIArchive == "") {
		return "", fmt.Errorf("--server-archive and --ui-archive go together: the server and the web UI are released as a pair")
	}
	target := o.Version
	switch {
	case target != "":
		if _, ok := parseRelease(target); !ok {
			return "", fmt.Errorf("--version %q is not a ConfigHub version like v0.11.25", target)
		}
	case o.ServerArchive != "":
		return "", fmt.Errorf("--server-archive needs --version, to say which ConfigHub version the archives hold")
	case current != "" && !o.Upgrade:
		u.detail("keeping the version this instance is on (%s)", current)
		u.detail("pass --upgrade to move it to the newest release")
		return current, nil
	default:
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		newest, err := newestLocalRelease(ctx)
		if err != nil {
			return "", fmt.Errorf("could not ask the registry which ConfigHub version is newest: %w\n"+
				"    Name one instead: cub server local up --version <version>", err)
		}
		target = newest
	}

	if current == "" || current == target {
		u.detail("ConfigHub %s", target)
		return target, nil
	}
	was, okWas := parseRelease(current)
	now, _ := parseRelease(target)
	if okWas && olderThan(now, was) {
		return "", fmt.Errorf("this instance is on %s, and %s is older. Database migrations run one way, so an instance cannot move back.\n"+
			"    To run %s, start again with: cub server local down --purge", current, target, target)
	}
	u.detail("moving this instance from %s to %s", current, target)
	return target, nil
}

// LocalUp downloads what is missing, starts the instance and signs in.
func LocalUp(ctx context.Context, u UI, o *LocalOptions) error {
	started := time.Now()
	if err := requireLocalPlatform(); err != nil {
		return err
	}
	p, err := o.paths()
	if err != nil {
		return err
	}
	for _, d := range []string{p.root, p.run()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}

	u.step("Choosing the version")
	current := localVersion(p)
	version, err := resolveLocalVersion(ctx, u, o, current)
	if err != nil {
		return err
	}
	if cub, err := cubBinary(); err == nil {
		if c := checkCubVersion(ctx, cub, "confighub:"+version); c.tooOld != nil {
			u.warn("%v", c.tooOld)
			u.warn("the instance will start, and signing in is left to you unless cub is upgraded first")
		}
	}

	pgDir, err := ensureLocalPrograms(ctx, u, o, p, version)
	if err != nil {
		return err
	}

	u.step("Configuration")
	env, err := ensureLocalEnv(u, p)
	if err != nil {
		return err
	}
	settings, err := settingsOf(env, p.env())
	if err != nil {
		return err
	}

	// A server of another version is stopped before its database is migrated
	// under it; so is its UI, which belongs to that version.
	serverBin := filepath.Join(p.server(version), "confighub")
	if pid := runningPid(p.pid("server"), p.servers()); pid != 0 && runningPid(p.pid("server"), serverBin) == 0 {
		u.detail("stopping the %s server", current)
		stopPid(pid, syscall.SIGTERM, 15*time.Second)
	}

	u.step("PostgreSQL")
	if err := startLocalPostgres(ctx, u, p, pgDir, settings.Ports.Postgres); err != nil {
		return err
	}

	u.step("ConfigHub server")
	if err := startLocalServer(ctx, u, p, env, settings, version); err != nil {
		return err
	}
	if err := os.WriteFile(p.version(), []byte(version+"\n"), 0o644); err != nil {
		return err
	}
	pruneLocalCache(p, version)

	u.step("Web UI")
	if err := startLocalUI(ctx, u, p, settings, version); err != nil {
		return err
	}

	u.step("Signing in")
	signedIn, contextName, err := localSignIn(ctx, u, p, settings.APIURL, version)
	if err != nil {
		return err
	}

	lines := []string{
		fmt.Sprintf("API       %s", settings.APIURL),
		fmt.Sprintf("Web UI    %s", settings.UIURL),
		fmt.Sprintf("Version   %s", version),
		fmt.Sprintf("Settings  %s", p.env()),
		fmt.Sprintf("Logs      %s", p.run()),
	}
	u.section(fmt.Sprintf("ConfigHub is running (%s).", time.Since(started).Round(100*time.Millisecond)), lines...)
	if signedIn {
		next := []string{
			"cub server local open      open the web UI, signed in",
			"cub space list",
			"cub server local down      stop it; the data stays",
		}
		if contextName != "" && contextName != activeContextName() {
			next = append([]string{fmt.Sprintf("cub context use %s", contextName)}, next...)
		}
		u.section("Next:", next...)
	} else {
		u.section("To sign in:", manualLoginInstructions(settings.APIURL, LocalAdminKeyName)...)
	}
	return nil
}

// ensureLocalPrograms makes sure the server, the UI and PostgreSQL are
// unpacked in the cache, downloading what is not, and returns the PostgreSQL
// directory to run.
func ensureLocalPrograms(ctx context.Context, u UI, o *LocalOptions, p localPaths, version string) (string, error) {
	type job struct {
		what string
		run  func() error
	}
	var jobs []job
	serverDir, uiDir := p.server(version), p.ui(version)

	// The server.
	switch {
	// An archive given again for a version already unpacked is not unpacked
	// again, under a server that may be running from it.
	case o.ServerArchive != "" && !exists(filepath.Join(serverDir, "confighub")):
		u.step("Unpacking")
		u.detail("server from %s", o.ServerArchive)
		jobs = append(jobs, job{"the server", func() error {
			if err := unpackInto(serverDir, func(dir string) error { return untarGz(o.ServerArchive, dir) }); err != nil {
				return err
			}
			return copyFile(filepath.Join(serverDir, localLicenseFile), p.license())
		}})
	case !exists(filepath.Join(serverDir, "confighub")):
		u.step("Downloading")
		a, err := fetchArtifact(ctx, LocalServerRepo, version)
		if err != nil {
			return "", err
		}
		archive, ok := a.file(localServerArchive)
		if !ok {
			return "", fmt.Errorf("%s:%s holds no %s", LocalServerRepo, version, localServerArchive)
		}
		// The license first, on its own, so it can be named before the server
		// it covers is downloaded.
		if lic, ok := a.file(localLicenseFile); ok {
			if err := a.download(ctx, lic, p.license()); err != nil {
				return "", err
			}
			u.detail("use of the ConfigHub server is conditioned on the ConfigHub Evaluation License Agreement:")
			u.detail("  %s", p.license())
		}
		u.detail("server %s (%s)", version, megabytes(archive.Size))
		jobs = append(jobs, job{"the server", func() error {
			return unpackInto(serverDir, func(dir string) error {
				tmp := filepath.Join(dir, localServerArchive)
				if err := a.download(ctx, archive, tmp); err != nil {
					return err
				}
				defer os.Remove(tmp)
				return untarGz(tmp, dir)
			})
		}})
	}

	// The web UI.
	switch {
	case o.UIArchive != "" && !exists(filepath.Join(uiDir, "dist", "index.html")):
		u.detail("web UI from %s", o.UIArchive)
		jobs = append(jobs, job{"the web UI", func() error {
			return unpackInto(uiDir, func(dir string) error { return untarGz(o.UIArchive, dir) })
		}})
	case !exists(filepath.Join(uiDir, "dist", "index.html")):
		if len(jobs) == 0 {
			u.step("Downloading")
		}
		a, err := fetchArtifact(ctx, LocalUIRepo, version)
		if err != nil {
			return "", err
		}
		archive, ok := a.file(localUIArchive)
		if !ok {
			return "", fmt.Errorf("%s:%s holds no %s", LocalUIRepo, version, localUIArchive)
		}
		u.detail("web UI %s (%s)", version, megabytes(archive.Size))
		jobs = append(jobs, job{"the web UI", func() error {
			return unpackInto(uiDir, func(dir string) error {
				tmp := filepath.Join(dir, localUIArchive)
				if err := a.download(ctx, archive, tmp); err != nil {
					return err
				}
				defer os.Remove(tmp)
				return untarGz(tmp, dir)
			})
		}})
	}

	// PostgreSQL.
	pgDir := p.postgres()
	switch {
	case o.PostgresDir != "":
		abs, err := filepath.Abs(o.PostgresDir)
		if err != nil {
			return "", err
		}
		pgDir = abs
		for _, bin := range []string{"postgres", "initdb", "pg_ctl"} {
			if !exists(filepath.Join(pgDir, "bin", bin)) {
				return "", fmt.Errorf("--postgres-dir %s has no bin/%s", pgDir, bin)
			}
		}
	case !exists(filepath.Join(pgDir, "bin", "postgres")):
		if len(jobs) == 0 {
			u.step("Downloading")
		}
		u.detail("PostgreSQL %s, from Maven Central (62 MB)", localPostgresVersion)
		jobs = append(jobs, job{"PostgreSQL", func() error {
			return unpackInto(pgDir, func(dir string) error {
				jar := filepath.Join(dir, "postgres.jar")
				if err := downloadURL(ctx, localPostgresURL, jar, localPostgresSHA256); err != nil {
					return err
				}
				defer os.Remove(jar)
				return unpackPostgres(ctx, jar, dir)
			})
		}})
	}

	// Side by side: they come from different places, and the wait is the
	// longest of them.
	var wg sync.WaitGroup
	errs := make([]error, len(jobs))
	for i, j := range jobs {
		wg.Go(func() {
			if err := j.run(); err != nil {
				errs[i] = fmt.Errorf("%s: %w", j.what, err)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return "", err
	}
	if !exists(filepath.Join(serverDir, "confighub")) || !exists(filepath.Join(serverDir, "migrations")) {
		return "", fmt.Errorf("the server archive did not unpack to a confighub binary and its migrations in %s", serverDir)
	}
	if !exists(filepath.Join(uiDir, "dist", "index.html")) {
		return "", fmt.Errorf("the UI archive did not unpack to dist/index.html in %s", uiDir)
	}
	return pgDir, nil
}

// pruneLocalCache deletes the servers and UIs of other versions. Once an
// instance runs a version, its database cannot go back to an older one, so
// nothing will run them again.
func pruneLocalCache(p localPaths, keep string) {
	for _, dir := range []string{p.servers(), filepath.Dir(p.ui(keep))} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.Name() != keep {
				os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
	}
}

// ensureLocalEnv reads server.env, writing it with defaults first when there
// is none. It never changes one that exists.
func ensureLocalEnv(u UI, p localPaths) (localEnv, error) {
	if exists(p.env()) {
		u.detail("using %s", p.env())
		return readLocalEnv(p.env())
	}

	// The administrator. A key already in cub's key store is kept, so deleting
	// server.env, or the whole instance, does not strand the key its owner has.
	public, keyPath, err := reusableAdminKey(LocalAdminKeyName)
	if err != nil {
		return nil, err
	}
	if public != "" {
		u.detail("using the existing administrator key %s", keyPath)
	} else {
		pair, err := config.GenerateAdminKeypair()
		if err != nil {
			return nil, err
		}
		if keyPath, err = writeAdminKey(LocalAdminKeyName, pair.PrivateJWK); err != nil {
			return nil, err
		}
		public = pair.PublicJWK
		u.detail("wrote the administrator key to %s", keyPath)
	}

	ports, err := freeLocalPorts()
	if err != nil {
		return nil, err
	}
	// A database that is running keeps its port: it was started on it, and the
	// file being gone does not move it.
	if pid := runningPid(p.postmasterPid(), "postgres"); pid != 0 {
		if port := postmasterPort(p); port != 0 {
			ports.Postgres = port
		}
	}
	vars, err := defaultLocalVars(ports, public)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(p.env(), renderLocalEnv(vars), 0o600); err != nil {
		return nil, err
	}
	u.detail("wrote %s, with defaults; it is yours to edit", p.env())
	return readLocalEnv(p.env())
}

// postmasterPort reads the port a running PostgreSQL was started on, from the
// fourth line of its postmaster.pid.
func postmasterPort(p localPaths) int {
	data, err := os.ReadFile(p.postmasterPid())
	if err != nil {
		return 0
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) < 4 {
		return 0
	}
	port, _ := strconv.Atoi(strings.TrimSpace(lines[3]))
	return port
}

// startLocalPostgres creates the database on first use and starts PostgreSQL
// unless it is running.
//
// It listens on loopback TCP and nothing else. No Unix socket: macOS limits a
// socket path to 103 bytes, which a path under a home directory can exceed.
// Trust authentication, since only this machine can reach it.
func startLocalPostgres(ctx context.Context, u UI, p localPaths, pgDir string, port int) error {
	bin := func(n string) string { return filepath.Join(pgDir, "bin", n) }

	if !exists(filepath.Join(p.pgdata(), "PG_VERSION")) {
		u.detail("creating the database in %s", p.pgdata())
		if _, err := run(ctx, bin("initdb"), "-D", p.pgdata(), "-U", "postgres", "--auth=trust", "-E", "UTF8", "--locale=C"); err != nil {
			return fmt.Errorf("creating the database: %w", err)
		}
	}
	if pid := runningPid(p.postmasterPid(), "postgres"); pid != 0 {
		if on := postmasterPort(p); on != 0 && on != port {
			return fmt.Errorf("PostgreSQL is running on port %d, and %s names port %d.\n"+
				"    Stop the instance for the change to take effect: cub server local down", on, p.env(), port)
		}
		u.detail("already running, on port %d", port)
		return nil
	}
	opts := fmt.Sprintf("-p %d -c listen_addresses=127.0.0.1 -c unix_socket_directories=''", port)
	if _, err := run(ctx, bin("pg_ctl"), "-D", p.pgdata(), "-l", p.log("postgres"), "-o", opts, "-w", "start"); err != nil {
		return fmt.Errorf("starting PostgreSQL: %w\n    Its log is %s:\n%s", err, p.log("postgres"), logTail(p.log("postgres"), 10))
	}
	u.detail("started, on port %d", port)
	return nil
}

// localServerEnv is the server's whole environment: server.env, where its
// migrations are, and the few variables any process expects. It is built
// rather than inherited, so that nothing in the shell `up` ran in, an identity
// provider's settings above all, changes what kind of instance this is.
func localServerEnv(env localEnv, serverDir string) []string {
	var out []string
	for _, l := range env {
		out = append(out, l.Name+"="+l.Value)
	}
	// Not in server.env, because it names a directory of one version and the
	// file outlives an upgrade.
	if env.get("CONFIGHUB_MIGRATIONS") == "" {
		out = append(out, "CONFIGHUB_MIGRATIONS="+filepath.Join(serverDir, "migrations"))
	}
	for _, name := range []string{"HOME", "PATH", "TMPDIR", "USER"} {
		if v, ok := os.LookupEnv(name); ok && env.get(name) == "" {
			out = append(out, name+"="+v)
		}
	}
	return out
}

// startLocalServer migrates the database and starts the server, unless a
// server of this version is running.
func startLocalServer(ctx context.Context, u UI, p localPaths, env localEnv, s localSettings, version string) error {
	serverDir := p.server(version)
	bin := filepath.Join(serverDir, "confighub")
	health := fmt.Sprintf("http://127.0.0.1:%d/internal/ok", s.Ports.API)

	if runningPid(p.pid("server"), bin) != 0 {
		check, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := waitHTTP(check, health, 2*time.Second, nil)
		cancel()
		if err != nil {
			return fmt.Errorf("the server is running and does not answer on port %d, which %s names.\n"+
				"    Stop the instance for a changed port to take effect: cub server local down", s.Ports.API, p.env())
		}
		u.detail("already running, at %s", s.APIURL)
		return nil
	}

	// The server reads a .env from its working directory. A directory of its
	// own keeps one that happens to be where `up` was run out of the instance.
	workDir := filepath.Join(p.run(), "server")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return err
	}
	serverEnv := localServerEnv(env, serverDir)

	migrate := exec.CommandContext(ctx, bin, "db", "init-and-migrate")
	migrate.Env, migrate.Dir = serverEnv, workDir
	if out, err := migrate.CombinedOutput(); err != nil {
		return fmt.Errorf("migrating the database: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	u.detail("database migrated")

	srv := exec.Command(bin, localServerArg)
	srv.Env, srv.Dir = serverEnv, workDir
	if err := startDetached(srv, p.pid("server"), p.log("server")); err != nil {
		return fmt.Errorf("starting the server: %w", err)
	}
	alive := func() bool { return runningPid(p.pid("server"), bin) != 0 }
	if err := waitHTTP(ctx, health, 60*time.Second, alive); err != nil {
		return fmt.Errorf("the server did not come up: %w\n    Its log is %s:\n%s", err, p.log("server"), logTail(p.log("server"), 15))
	}
	u.detail("started, at %s", s.APIURL)
	return nil
}

// startLocalUI starts the UI's file server, unless one is running for this
// version, port and API address.
func startLocalUI(ctx context.Context, u UI, p localPaths, s localSettings, version string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"local", localUICommand,
		"--dir", filepath.Join(p.ui(version), "dist"),
		"--port", strconv.Itoa(s.Ports.UI),
		"--api-url", s.APIURL,
	}
	if runningPid(p.pid("ui"), strings.Join(args, " ")) != 0 {
		u.detail("already running, at %s", s.UIURL)
		return nil
	}
	if pid := runningPid(p.pid("ui"), localUICommand); pid != 0 {
		stopPid(pid, syscall.SIGTERM, 5*time.Second)
	}
	if err := startDetached(exec.Command(self, args...), p.pid("ui"), p.log("ui")); err != nil {
		return fmt.Errorf("starting the web UI: %w", err)
	}
	alive := func() bool { return runningPid(p.pid("ui"), localUICommand) != 0 }
	if err := waitHTTP(ctx, fmt.Sprintf("http://127.0.0.1:%d/config.json", s.Ports.UI), 10*time.Second, alive); err != nil {
		return fmt.Errorf("the web UI did not come up: %w\n    Its log is %s:\n%s", err, p.log("ui"), logTail(p.log("ui"), 10))
	}
	u.detail("started, at %s", s.UIURL)
	return nil
}

// localContext names the cub context for the instance at apiURL, or "".
func localContext(apiURL string) string {
	store, err := CubStore()
	if err != nil {
		return ""
	}
	for _, c := range store.Contexts() {
		if strings.TrimSuffix(c.Coordinate.ServerURL, "/") == apiURL {
			return c.Name
		}
	}
	return ""
}

// runCubInContext runs a cub command against a named context, whichever
// context is current.
func runCubInContext(ctx context.Context, cub, contextName string, args ...string) (string, error) {
	cmd := cubCommand(ctx, cub, args...)
	cmd.Env = append(cmd.Env, "CUB_CONTEXT="+contextName)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w\n%s", cub, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// localSignIn leaves cub signed in to the instance, and reports whether it did
// and under which context.
//
// The first time, it signs in to a new context, which becomes the current one,
// as an install does. After that the context exists, and `up` only checks that
// it still works: it signs in again when it does not (the session ended, or
// the signing key is new), and never changes which context is current.
func localSignIn(ctx context.Context, u UI, p localPaths, apiURL, version string) (bool, string, error) {
	cub, err := cubBinary()
	if err != nil {
		u.warn("cub is not on PATH, so this last step is yours to run")
		return false, "", nil
	}
	if !reportCubVersion(u, cub, checkCubVersion(ctx, cub, "confighub:"+version)) {
		u.warn("so this last step is yours to run, once cub is upgraded with: %s", cubUpgrade)
		return false, "", nil
	}
	if _, held := keyExists(LocalAdminKeyName); !held {
		return false, "", fmt.Errorf("the administrator key %q is not in cub's key store, so nobody can sign in to this instance.\n"+
			"    To give it a new administrator, delete the settings and start it again:\n"+
			"      cub server local down\n"+
			"      rm %s\n"+
			"      cub server local up", LocalAdminKeyName, p.env())
	}

	if name := localContext(apiURL); name != "" {
		if _, err := runCubInContext(ctx, cub, name, "space", "list"); err == nil {
			u.detail("cub context %q is signed in", name)
			return true, name, nil
		}
		if _, err := runCubInContext(ctx, cub, name, "auth", "login", "--private-key="+LocalAdminKeyName); err != nil {
			return false, name, err
		}
		if _, err := runCubInContext(ctx, cub, name, "space", "list"); err != nil {
			return false, name, err
		}
		u.detail("signed in again; cub context %q", name)
		return true, name, nil
	}

	if err := login(ctx, cub, apiURL, LocalAdminKeyName); err != nil {
		return false, "", err
	}
	if err := verify(ctx, cub); err != nil {
		return false, "", err
	}
	name := activeContextName()
	u.detail("signed in; cub context %q now points at %s", name, apiURL)
	return true, name, nil
}

// LocalDown stops the instance's processes, in the reverse of the order they
// started in. The data stays unless --purge.
func LocalDown(ctx context.Context, u UI, o *LocalOptions) error {
	if err := requireLocalPlatform(); err != nil {
		return err
	}
	p, err := o.paths()
	if err != nil {
		return err
	}
	u.step("Stopping")
	stopped := false
	if pid := runningPid(p.pid("ui"), localUICommand); pid != 0 {
		stopPid(pid, syscall.SIGTERM, 5*time.Second)
		u.detail("web UI stopped")
		stopped = true
	}
	if pid := runningPid(p.pid("server"), p.servers()); pid != 0 {
		stopPid(pid, syscall.SIGTERM, 15*time.Second)
		u.detail("server stopped")
		stopped = true
	}
	// SIGINT is PostgreSQL's fast shutdown: it ends sessions and writes a
	// checkpoint, so the next start does no recovery.
	if pid := runningPid(p.postmasterPid(), "postgres"); pid != 0 {
		stopPid(pid, syscall.SIGINT, 30*time.Second)
		u.detail("PostgreSQL stopped")
		stopped = true
	}
	os.Remove(p.pid("ui"))
	os.Remove(p.pid("server"))
	if !stopped {
		u.detail("nothing was running")
	}
	if !o.Purge {
		if exists(p.root) {
			u.detail("the data and the downloads stay in %s", p.root)
			u.detail("to delete all of it: cub server local down --purge")
		}
		return nil
	}
	return purgeLocal(ctx, u, p)
}

// purgeLocal deletes everything a local instance left on the machine: its
// directory, the administrator key, and the cub contexts that point at it.
func purgeLocal(ctx context.Context, u UI, p localPaths) error {
	u.step("Deleting")
	apiURL := ""
	if env, err := readLocalEnv(p.env()); err == nil {
		if s, err := settingsOf(env, p.env()); err == nil {
			apiURL = s.APIURL
		}
	}
	if err := os.RemoveAll(p.root); err != nil {
		return err
	}
	u.detail("%s", p.root)

	if keyPath, held := keyExists(LocalAdminKeyName); held {
		if err := os.Remove(keyPath); err != nil {
			return err
		}
		u.detail("the administrator key %s", keyPath)
	}
	if cub, err := cubBinary(); err == nil && apiURL != "" {
		for name := localContext(apiURL); name != ""; name = localContext(apiURL) {
			if _, err := runCub(ctx, cub, "context", "delete", name); err != nil {
				u.warn("could not delete the cub context %q: %v", name, err)
				break
			}
			u.detail("the cub context %q", name)
		}
	}
	return nil
}

// LocalStatus says what is running, where, and at which version.
func LocalStatus(ctx context.Context, out io.Writer, o *LocalOptions) error {
	if err := requireLocalPlatform(); err != nil {
		return err
	}
	p, err := o.paths()
	if err != nil {
		return err
	}
	if !exists(p.env()) {
		fmt.Fprintln(out, "There is no local instance. Start one with: cub server local up")
		return nil
	}
	env, err := readLocalEnv(p.env())
	if err != nil {
		return err
	}
	s, err := settingsOf(env, p.env())
	if err != nil {
		return err
	}
	state := func(running bool) string {
		if running {
			return "running"
		}
		return "stopped"
	}
	version := localVersion(p)
	contextName := localContext(s.APIURL)
	switch {
	case contextName == "":
		contextName = "none"
	case contextName == activeContextName():
		contextName += " (current)"
	}
	fmt.Fprintf(out, "PostgreSQL   %-8s 127.0.0.1:%d\n", state(runningPid(p.postmasterPid(), "postgres") != 0), s.Ports.Postgres)
	fmt.Fprintf(out, "Server       %-8s %s\n", state(runningPid(p.pid("server"), p.servers()) != 0), s.APIURL)
	fmt.Fprintf(out, "OCI          %-8s localhost:%d\n", "", s.Ports.OCI)
	fmt.Fprintf(out, "Web UI       %-8s %s\n", state(runningPid(p.pid("ui"), localUICommand) != 0), s.UIURL)
	fmt.Fprintf(out, "Version      %s\n", version)
	fmt.Fprintf(out, "cub context  %s\n", contextName)
	fmt.Fprintf(out, "Settings     %s\n", p.env())
	fmt.Fprintf(out, "Logs         %s\n", p.run())
	return nil
}

// LocalOpen opens the web UI in a browser, signed in as cub is.
func LocalOpen(ctx context.Context, o *LocalOptions, printLink bool) error {
	if err := requireLocalPlatform(); err != nil {
		return err
	}
	p, err := o.paths()
	if err != nil {
		return err
	}
	notRunning := fmt.Errorf("the local instance is not running. Start it with: cub server local up")
	env, err := readLocalEnv(p.env())
	if err != nil {
		return notRunning
	}
	s, err := settingsOf(env, p.env())
	if err != nil {
		return err
	}
	if runningPid(p.pid("server"), p.servers()) == 0 || runningPid(p.pid("ui"), localUICommand) == 0 {
		return notRunning
	}
	cub, err := cubBinary()
	if err != nil {
		return fmt.Errorf("cub is not on PATH; the web UI is at %s", s.UIURL)
	}
	name := localContext(s.APIURL)
	if name == "" {
		return fmt.Errorf("cub is not signed in to the local instance. Sign in with: cub server local up")
	}
	args := []string{"auth", "browser-session"}
	if printLink {
		args = append(args, "--no-browser")
	}
	cmd := cubCommand(ctx, cub, args...)
	cmd.Env = append(cmd.Env, "CUB_CONTEXT="+name)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func copyFile(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o644)
}
