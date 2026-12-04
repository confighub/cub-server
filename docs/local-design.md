| ConfigHub server | loopback, an API port and an OCI port |# `cub server local`: ConfigHub as plain processes on a Mac

Status: built, and released in v0.5.0. See [local-roadmap.md](local-roadmap.md).

## What it is

`cub server local up` runs a ConfigHub instance on a Mac with Apple silicon as three ordinary
processes: PostgreSQL, the ConfigHub server, and a file server for the web UI. It needs no Docker,
no Kubernetes and no identity provider, and it ends with `cub` signed in, as `cub server install`
does.

It is for a first evaluation on a laptop. `cub server install` stays the way to run ConfigHub the
way it runs in earnest, and the only way on Linux, on Intel Macs and in a cluster.

## Commands

```
cub server local up        download what is missing, start the instance, sign in
cub server local down      stop the three processes; the data stays
cub server local status    what is running, on which ports, at which version
cub server local open      open the web UI in a browser, signed in
```

| Flag | On | Meaning |
|---|---|---|
| `--version vX.Y.Z` | `up` | The ConfigHub version to run. Default: the version the instance is on, or the newest release for a new instance. |
| `--upgrade` | `up` | Move an existing instance to the newest release. |
| `--server-archive <file>` | `up` | Use this server archive and download none. With `--ui-archive` and `--version`, for networks that cannot reach the registry. |
| `--ui-archive <file>` | `up` | Use this UI archive and download none. |
| `--postgres-dir <dir>` | `up` | Use the PostgreSQL installed here (`bin/postgres`, `bin/initdb`, `bin/pg_ctl`) and download none. |
| `--purge` | `down` | Also delete the database, `server.env`, the downloads, the administrator key and the instance's cub context. |
| `--no-browser` | `open` | Print the link and open nothing. |

On any other platform every `local` command stops with one line that names `cub server install`.

There is one local instance per user. A second one is `cub server install`.

## What runs

| Process | Listens on | Started as |
|---|---|---|
| PostgreSQL | loopback TCP | `pg_ctl start` on the instance's data directory |
| ConfigHub server | every interface, an API port and an OCI port | the downloaded `confighub serve` |
| Web UI | loopback | this plugin, run again as a file server |

Each runs detached, with a pid file and a log file, and none is restarted if it dies or the machine
reboots: `up` starts whatever is not running. `down` stops them in reverse order.

The four ports are free ports chosen on the first `up` and kept from then on, as the kind install
keeps its ports, so the URLs and the cub context stay valid across restarts.

PostgreSQL listens on TCP because macOS limits a Unix socket path to 103 bytes, which a path under
a home directory can exceed. It accepts loopback connections only, without a password.

The server listens on loopback too: `server.env` sets `CONFIGHUB_LISTEN_ADDRESS=127.0.0.1`, and
removing that line makes it listen on every interface, as it does in a container. Servers up to
v0.11.28 do not read the setting and listen on every interface whatever the file says. Nothing gets
in there without a token signed for the administrator's key.

### The web UI

The UI is static files that call the API from the browser. The plugin serves them itself on a port
of its own, so the server is unchanged and the layout is the one the kind install has: the API on
one origin and the UI on another. The file server does what the UI image's nginx does:

- `/config.json` answers `{"apiBaseUrl": "<the API URL>"}`, never cached
- a path with no file answers `index.html`, so a deep link loads the app
- `/assets/` is cacheable; everything else is revalidated

The server is told where the UI is (`CONFIGHUB_UI_URL`), which is how `cub auth browser-session`
and `cub server local open` find it.

## Where things come from

| What | From | Size |
|---|---|---|
| Server | `ghcr.io/confighubai/confighub-server-darwin-arm64:vX.Y.Z`, an OCI artifact with two files: an archive (the `confighub` binary, `migrations/` and the license files) and `EVALUATION-LICENSE.txt` on its own | about 58MB |
| Web UI | `ghcr.io/confighubai/confighub-ui-dist:vX.Y.Z`, an OCI artifact with one archive: `dist/` and the license files | about 4MB |
| PostgreSQL | the `embedded-postgres-binaries-darwin-arm64v8` archive on Maven Central, at a version (17.12, the major version the kind install runs) and SHA-256 fixed in the plugin | about 62MB |

The three are downloaded side by side, about 125MB in all. The two artifacts are published for
each ConfigHub release. The plugin pulls them anonymously,
with the registry code it already uses to list image tags, and checks each blob against the digest
in its manifest. The version is the newest release that has both artifacts, so a release whose
artifact was not published is passed over and nothing fails.

PostgreSQL is the stock build, unpacked with the system's `tar`. It is downloaded once and kept
across ConfigHub upgrades. Its major version is fixed for the life of an instance's data
directory; the plugin moves to a new major version only with a migration step of its own.

Use of the server is conditioned on the ConfigHub Evaluation License Agreement. The artifact
carries it as a file of its own, so `up` can name it, and say where the copy is kept, before the
first download of a server.

Files the plugin downloads are not quarantined by macOS, so nothing here needs notarization.
The server binary carries the ad-hoc signature the Go linker gives every arm64 macOS binary.

## Where things are kept

```
~/.confighub/local/
  server.env          the server's configuration (mode 0600); yours to edit
  version             the ConfigHub version the instance is on
  EVALUATION-LICENSE.txt
  pgdata/             the database
  run/                pid files and logs
  cache/
    server/vX.Y.Z/    unpacked server archive; other versions are deleted after an upgrade
    ui/vX.Y.Z/        unpacked UI archive
    postgres/<ver>/   unpacked PostgreSQL
```

The administrator's private key goes in cub's key store as `confighub-local`, beside the
`confighub-admin` key of a kind install, so the two kinds of instance can exist together.

## Configuration

`server.env` is the server's whole environment, one `NAME=value` per line, each with a comment
saying what it is. The first `up` writes it with defaults: the ports it chose, the URLs that
follow from them, the database URL, the administrator's public key and a new token signing key.

After that the file belongs to whoever runs the instance. Every later `up` starts the server with
what the file says and never rewrites a line that is there. A change takes effect at the next
`down` and `up`.

The file is the only record of the ports. `up` reads the API, OCI and UI ports back from it to
start the UI file server, to write the UI's `/config.json` and to point the cub context at the
server, so changing a port in the file moves everything that depends on it. The API's port is
`PORT`, the UI's is the port of `CONFIGHUB_UI_URL`, and PostgreSQL's is the port of
`DATABASE_URL`.

The cub context is found by the server's URL. A context for `http://localhost:<PORT>` is the
instance's context, whatever its name; there is no record of the name. Moving the API's port
therefore signs in to a new context and leaves the old one behind.

One variable is not in the file: `CONFIGHUB_MIGRATIONS`, which names a directory of one version.
`up` sets it at each start, unless the file sets it.

To start again from defaults, delete the file. The next `up` writes a new one for the database
that is there: new ports and a new signing key, which signs everyone out, and the same
administrator, whose public key is derived from the private key in cub's key store. There is no
`reset` command.

A later server version can need a variable the file lacks. Add it by hand: `up` adds nothing to a
file that exists, and a server missing a variable it requires says so when it starts.

## What `up` does

1. Check the platform, and that the `cub` on `PATH` is new enough, as `install` does.
2. Resolve the version; download and unpack what the cache lacks.
3. If there is no `server.env`: choose ports, generate the token signing key and, on the first
   run, the administrator keypair, and write the file. If there is no database, run `initdb`.
4. Start PostgreSQL.
5. Run `confighub db init-and-migrate`.
6. Start the server with `server.env` as its environment and wait for it to answer.
7. Start the UI file server.
8. With no cub context for the server's URL: `cub auth login --new-context` with the
   administrator key, which makes that context the current one, then `cub space list` to prove
   it. With one: `cub space list` in it, and a login into that same context only if that fails.
   A later `up` never changes which context is current.

Run again on a healthy instance it changes nothing and says so.

## What is shared with `cub server install`

The server's configuration comes from the same place for both: `internal/config.Build` produces
the variables (administrator key, signing key, URLs) with their descriptions, and the local
instance writes them to `server.env` where the kind install writes a ConfigMap and a Secret. The
local instance adds the ones that describe its own layout: `PORT`, `OCI_PORT`,
`OCI_EXTERNAL_PORT` and its own `DATABASE_URL`.

One variable is left out: `CONFIGHUB_QUOTA_ENABLED`, which the kind install sets to enforce
quotas. Without it the server enforces none, which suits an instance that is for trying things.

Also shared: writing the administrator key and signing in, the cub version check, and finding the
newest release in a registry.

Not shared: everything about Kubernetes. kind, kubectl, the manifests, the installer package and
Keycloak have no part in a local instance.

This makes a second way to run an instance, which this plugin has avoided so far. What keeps the
two from drifting is that neither owns a copy of the server's configuration.

## Upgrades

`up` on an existing instance keeps its version. `up --upgrade` or `up --version` stops the server,
swaps the server and UI for the new version and migrates the database on the way up. Moving to an
older version is refused, because migrations run one way.

## What it does not do

- Linux, Intel Macs, Windows
- Keycloak, more than one person, TLS, anything reachable from another machine
- start at login or restart a process that died
- back up the database
