package install

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	neturl "net/url"
	"os"
	"strconv"
	"strings"

	"github.com/confighub/cub-server/internal/config"
)

// server.env: a local instance's configuration.
//
// The first `up` writes it with defaults, and from then on it belongs to
// whoever runs the instance: every later `up` starts the server with what the
// file says and rewrites nothing in it. It is also the only record of the
// instance's ports, so everything else that needs one reads it from here, and
// an edit moves whatever depends on it.
//
// The format is the server's environment, one NAME=value per line. The value
// is everything after the first "=", taken as it is: no quoting and no
// expansion, because the values include JSON and a shell's rules would mangle
// it. Lines starting with "#" are comments.

// envLine is one variable of a server.env.
type envLine struct {
	Name, Value string
}

// localEnv is the variables of a server.env, in file order.
type localEnv []envLine

func (e localEnv) get(name string) string {
	for _, l := range e {
		if l.Name == name {
			return l.Value
		}
	}
	return ""
}

// parseLocalEnv reads a server.env. A line that is neither a comment nor
// NAME=value is an error naming the line, since ignoring it would start the
// server without something its owner meant to set.
func parseLocalEnv(data []byte) (localEnv, error) {
	var env localEnv
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" || strings.ContainsAny(name, " \t") {
			return nil, fmt.Errorf("line %d is not NAME=value: %q", n, line)
		}
		env = append(env, envLine{Name: name, Value: strings.TrimSpace(value)})
	}
	return env, sc.Err()
}

func readLocalEnv(path string) (localEnv, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	env, err := parseLocalEnv(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return env, nil
}

// localEnvHeader opens a new server.env.
const localEnvHeader = `# Configuration of the ConfigHub instance 'cub server local' runs.
#
# Written once, with defaults, by the first 'cub server local up'. It is yours
# to edit: later runs start the server with what is here and rewrite nothing.
# A change takes effect at the next 'cub server local down' and 'up'.
# To start again from defaults, delete this file.
#
# One NAME=value per line. The value is everything after the first '=', as it
# is: no quotes, no variable expansion.
`

// renderLocalEnv is the text of a new server.env.
func renderLocalEnv(vars []config.Var) []byte {
	var b strings.Builder
	b.WriteString(localEnvHeader)
	for _, v := range vars {
		fmt.Fprintf(&b, "\n# %s\n%s=%s\n", v.Doc, v.Name, v.Value)
	}
	return []byte(b.String())
}

// localPorts are the four ports of a local instance.
type localPorts struct {
	API, OCI, UI, Postgres int
}

// freeLocalPorts asks the system for four ports nothing is listening on. All
// four listeners are held open until the last is chosen, so they differ.
func freeLocalPorts() (localPorts, error) {
	var got [4]int
	for i := range got {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return localPorts{}, fmt.Errorf("finding a free port: %w", err)
		}
		defer l.Close()
		got[i] = l.Addr().(*net.TCPAddr).Port
	}
	return localPorts{API: got[0], OCI: got[1], UI: got[2], Postgres: got[3]}, nil
}

func localURL(port int) string { return fmt.Sprintf("http://localhost:%d", port) }

// localDatabaseURL is the connection string for the instance's own PostgreSQL:
// loopback TCP, trust authentication, the database initdb creates.
func localDatabaseURL(port int) string {
	return fmt.Sprintf("postgres://postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
}

// defaultLocalVars is what a new server.env holds.
//
// The variables every ConfigHub instance needs come from config.Build, the
// table the Kubernetes install renders its ConfigMap and Secret from, so the
// two kinds of instance cannot come to disagree about what a server is told.
// Added here are the ones that describe this layout: the ports the server
// listens on, and its database.
func defaultLocalVars(ports localPorts, adminPublicJWK string) ([]config.Var, error) {
	opts := config.Options{
		Database:       config.DatabaseExternal,
		DatabaseURL:    localDatabaseURL(ports.Postgres),
		AdminPublicJWK: adminPublicJWK,
		APIURL:         localURL(ports.API),
		UIURL:          localURL(ports.UI),
	}
	opts.Defaults()
	surface, err := config.Build(opts, nil)
	if err != nil {
		return nil, err
	}

	vars := []config.Var{
		{Name: "PORT", Value: strconv.Itoa(ports.API), Doc: "Port the API listens on. cub and the web UI reach the server at http://localhost:<PORT>."},
		{Name: "OCI_PORT", Value: strconv.Itoa(ports.OCI), Doc: "Port the OCI registry listens on."},
		{Name: "OCI_EXTERNAL_PORT", Value: strconv.Itoa(ports.OCI), Doc: "Port the server tells clients the OCI registry is on. The same as OCI_PORT."},
		{Name: "CONFIGHUB_LISTEN_ADDRESS", Value: "127.0.0.1", Doc: "Address the API and the OCI registry listen on: this machine only. Remove the line to listen on every network interface. Servers up to v0.11.28 do not read it and listen on every interface."},
	}
	for _, v := range surface.Vars {
		// The UI's own settings are for a UI container. Here the plugin serves
		// the UI and tells it where the API is.
		if v.Value == "" || (v.Placement != config.InConfigMap && v.Placement != config.InSecret) {
			continue
		}
		// Quotas are off unless the server is told otherwise, and a local
		// instance leaves them off: it is for trying things, and a refusal
		// there teaches nothing. Left out rather than written as false, so the
		// file does not present a setting nobody running one needs.
		if v.Name == "CONFIGHUB_QUOTA_ENABLED" {
			continue
		}
		switch v.Name {
		case "DATABASE_URL":
			v.Doc = "The instance's own PostgreSQL, which 'up' starts on the port named here. It listens on loopback only, without a password."
		case "CONFIGHUB_UI_URL":
			v.Doc = "Where the browser reaches the web UI. 'up' serves the UI on the port named here."
		case config.AdminJWKEnv:
			v.Doc = "Public key of the administrator. Not secret: the private half is in cub's key store, as " + LocalAdminKeyName + "."
		}
		vars = append(vars, v)
	}
	return vars, nil
}

// localSettings is what the plugin itself needs out of a server.env.
type localSettings struct {
	Ports  localPorts
	APIURL string
	UIURL  string
}

// settingsOf reads the ports back out of a server.env. Each failure names the
// variable and what was expected of it, because the file is edited by hand.
func settingsOf(env localEnv, path string) (localSettings, error) {
	var s localSettings
	bad := func(format string, args ...any) (localSettings, error) {
		return s, fmt.Errorf("%s: %s\n    Correct it, or delete the file and run 'cub server local up' to start again from defaults",
			path, fmt.Sprintf(format, args...))
	}
	port := func(name string) (int, error) {
		raw := env.get(name)
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 65535 {
			return 0, fmt.Errorf("%s must be a port number; it is %q", name, raw)
		}
		return n, nil
	}
	var err error
	if s.Ports.API, err = port("PORT"); err != nil {
		return bad("%v", err)
	}
	if s.Ports.OCI, err = port("OCI_PORT"); err != nil {
		return bad("%v", err)
	}

	ui, err := neturl.Parse(env.get("CONFIGHUB_UI_URL"))
	if err != nil || ui.Scheme != "http" || !isLoopback(ui.Hostname()) || ui.Port() == "" {
		return bad("CONFIGHUB_UI_URL must be an http URL on localhost with a port, where 'up' serves the web UI; it is %q", env.get("CONFIGHUB_UI_URL"))
	}
	s.Ports.UI, _ = strconv.Atoi(ui.Port())
	s.UIURL = strings.TrimSuffix(env.get("CONFIGHUB_UI_URL"), "/")

	db, err := neturl.Parse(env.get("DATABASE_URL"))
	if err != nil || !isLoopback(db.Hostname()) || db.Port() == "" {
		return bad("DATABASE_URL must name the instance's own PostgreSQL, on 127.0.0.1 with a port; a local instance runs its own database")
	}
	s.Ports.Postgres, _ = strconv.Atoi(db.Port())

	seen := map[int]string{}
	for _, p := range []struct {
		name string
		port int
	}{{"PORT", s.Ports.API}, {"OCI_PORT", s.Ports.OCI}, {"CONFIGHUB_UI_URL", s.Ports.UI}, {"DATABASE_URL", s.Ports.Postgres}} {
		if other, ok := seen[p.port]; ok {
			return bad("%s and %s name the same port, %d", other, p.name, p.port)
		}
		seen[p.port] = p.name
	}

	// The address the server is told it has, when it is told; otherwise the
	// port it listens on, which is where cub and the browser reach it.
	s.APIURL = strings.TrimSuffix(env.get(config.ExternalURLEnv), "/")
	if s.APIURL == "" {
		s.APIURL = localURL(s.Ports.API)
	}
	return s, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
