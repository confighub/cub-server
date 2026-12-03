# `cub server local`: roadmap

Design: [local-design.md](local-design.md). Each milestone can be released on its own.

## 0. Artifacts

- [x] ConfigHub releases publish the server archive (`confighub-server-darwin-arm64`) and the UI
  archive (`confighub-ui-dist`), from v0.11.25
- [ ] Both packages can be pulled anonymously

## 1. A server you are signed in to

`cub server local up`, `down` and `status`, without the UI.

- [ ] Pull an OCI artifact anonymously and verify its digest
- [ ] Download, verify and unpack PostgreSQL
- [ ] The instance directory; port selection; writing `server.env` once and reading it back
- [ ] `config.Build` output as `server.env`, with each variable's description as a comment
- [ ] Start and stop PostgreSQL and the server; pid files and logs
- [ ] Sign in with the `confighub-local` key
- [ ] `--server-archive`, `--postgres-dir`
- [ ] Refusal on other platforms

Done when `cub server local up` on a clean Mac ends with `cub space list` working, and data
survives `down` and `up`.

## 2. The web UI

- [ ] The UI file server (`/config.json`, `index.html` fallback, cache headers)
- [ ] `cub server local open`; `--ui-archive`

Done when a browser session opened with `cub server local open` can create and edit a Unit.

## 3. Versions

- [ ] `--version` and `--upgrade`, with the refusal to go backwards
- [ ] Appending a variable an upgrade needs to `server.env`; naming retired ones
- [ ] `down --purge`
- [ ] The cub version check

Done when an instance created on one release is upgraded to the next with its data intact.

## 4. Ready for other people

- [ ] README section and root help text
- [ ] A CI job on a macOS runner that runs `up`, `status`, `down` for real
- [ ] Add the command to cub's known-plugin index entry, if the entry lists commands

## Later, not planned

- Copy the two artifacts to gcr.io with the images
- Signatures and SBOMs for the two artifacts
- A PostgreSQL major-version migration
