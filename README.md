# ConfigHub self-hosted server installation plugin

> [!IMPORTANT] 
> **You probably don't need this.** To try ConfigHub, [sign
> up](https://auth.confighub.com/sign-up) for hub.confighub.com and follow the
> [tutorial](https://docs.confighub.com/get-started/tutorial/setup/). Nothing in this repository
> is required.
>
> This plugin installs a **self-hosted** ConfigHub server, for anyone evaluating
> self-hosting. Use is conditioned on the [evaluation license](EVALUATION-LICENSE.txt).

## License requirements

This plugin lets you install a self-hosted instance of ConfigHub. You must agree to and meet the requirements of the [EVALUATION LICENSE](EVALUATION-LICENSE.txt), before moving forward.

**NOTE:** The code in this repo is covered by the MIT [LICENSE](LICENSE). The evaluation license is only for the Confighub Server.

## Two ways to run it

- **In Kubernetes**, with `cub server install`. This is what the plugin is for: it deploys
  ConfigHub into a cluster you have, or into a local one it creates with kind, from the same
  manifests either way. It is how ConfigHub runs in earnest, and most of this README is about it.
- **On a Mac, as plain processes**, with `cub server local up`. This is for a first look on a
  laptop with Apple silicon, with no Docker and no cluster. It is described in
  [On a Mac, without Kubernetes](#on-a-mac-without-kubernetes), at the end.

## Prerequisites

For the Kubernetes install:

- **Docker**, running.
- **kubectl** on your PATH.

## Install

The simplest usage:

```sh
cub plugin install confighub/cub-server
cub server install -i
```

This creates a local Kubernetes cluster (using the kind Go library), deploys ConfigHub and
a database into it, waits for the instance to answer, and signs you in. Once complete, you can immediately start using ConfigHub CLI, e.g:

```
cub space list
```

You can also log into the Web UI by using the authenticated CLI to start a browser session:

```
cub auth browser-session
```

The server advertises where its UI is (`UIURL` in `/api/info`, from `CONFIGHUB_UI_URL`), and
`cub auth login` records it on the context, so this opens the UI container. That needs cub
v0.8.2 or newer.

The install signs in with the first `cub` on your `PATH`, which may not be the one that ran
`cub server`, so it checks that cub's version first. It needs v0.8.2 or newer, and no older than the
server's own MAJOR.MINOR, which is what `cub version` and `cub auth status` require of a client. If
it is older, the install warns before building the cluster, still completes, and ends by printing
`cub upgrade` and the sign-in commands to run.

### Rendering with the installer

```sh
cub server install --installer
cub server keycloak install
```

With `--installer`, the manifests are rendered by ConfigHub's
[installer](https://github.com/confighub/installer), from ConfigHub's installer package
(`internal/config/package`), instead of from the plugin's own manifests. It needs the installer's
cub plugin, 0.3.4 or later:

```sh
cub plugin install confighub/installer
```

The package is pulled from `ghcr.io/confighub/packages/confighub`, or, with `--registry` naming a
mirror, from `<prefix>/packages/confighub`; it is not copied to gcr.io, so `--registry gcr` takes it
from ghcr.io. Its versions are ConfigHub's releases, and the plugin takes the newest one not newer
than the server's.
`--installer-package` names another: an `oci://` reference, a directory or a `.tgz`.

Everything around the render is the same. The plugin still chooses the images and ports, generates
the keys and passwords, writes the Secrets, which the package leaves out, applies the result and
signs you in. `keycloak install` also turns on the organization-id claim, which the package's realm
can't. An instance keeps the renderer it was installed with, so later runs of `install` and
`keycloak install` use the installer without the flag; `--installer=false` switches back. The
package names the Keycloak realm, organization and clients after the defaults, so with the
installer `keycloak install` refuses `--realm`, `--org` and `--client-id`.

## What it installs

Into a namespace (`confighub` by default):

| | |
|---|---|
| ConfigHub server | API on a NodePort, OCI registry on another |
| ConfigHub web UI | its own container (`ghcr.io/confighub/ui`), on a NodePort of its own |
| PostgreSQL | bundled by default; `--database=external` points at your own |
| Keycloak | not installed by default — see [Adding people](#adding-people) |

The API and the UI are published on real host ports rather than through `kubectl port-forward`,
so the URLs keep working after you close the terminal. The UI is a static app that calls the API
from the browser, so the two have different origins: by default the API is on `localhost:32180`
and the UI on `localhost:32183`.

Ports are chosen for you. kind has to publish them when the node container is created, before
there is a cluster to ask, so an install picks free ones from the operating system rather than
insisting on a default — a second instance, or anything else already holding the port, moves it
along instead of failing. Re-running an install keeps the ports the instance already answers on;
`--node-port`, `--ui-node-port`, `--oci-node-port` and `--keycloak-node-port` override both.

## Adding people

`cub server install` leaves you with an instance and one administrator, who signs in with a
key (located in ~/.confighub/keys). That is enough to evaluate ConfigHub and enough to run it alone. To support multiple users, ConfigHub relies on keycloak as an IdP and SSO broker. Install it with:

```sh
cub server keycloak install
```

Keycloak is deployed alongside the instance, a realm is imported with the clients ConfigHub
needs (the server, the CLI, and the web UI), and the server and UI are reconfigured and restarted
to use it. People then sign in on the UI through Keycloak. After installation you can log into keycloak's admin interface with:

```sh
cub server keycloak open
```

This will copy the kcadmin password to the clipboard and open your browser on the web interface. Login with user `kcadmin` and the password in the clipboard.

**This is additive.** Your administrator user and key keep working afterwards, in the `Local` organization the install created. Spaces you created as the administrator stay in the `Local` organization; people signing in through Keycloak start in `default` (or the organization named by `--org`) and do not see them. That organization is one the administrator key does not reach, so it is no way back into that organization when Keycloak logins are broken.

For that, create a service account with the `admin` org role in that organization, and keep its private key somewhere safe, such as your secret manager. A service account logs in by signing with its key, without going through Keycloak, so it works when Keycloak is misconfigured or down. Create it signed in through Keycloak as someone with the `admin` org role, since a service account's role can be no higher than its creator's:

```sh
cub serviceaccount create breakglass --org-role admin
cub serviceaccount key add breakglass --generate ./breakglass.jwk
```

Move `breakglass.jwk` into your secret manager. To use it:

```sh
cub auth login --private-key ./breakglass.jwk --server http://localhost:32180
cub auth browser-session
```

`cub auth browser-session` signs a browser in as the service account. It needs server v0.10.8 or later.

### Bringing your Spaces along

To give Keycloak users what you built as the administrator, copy it into their organization. Add
yourself in the Keycloak console as a member of the organization with the `admin` role, log in
as that user in a context of its own, and copy. (A plain `cub auth login` in the administrator's
context signs in with the administrator key again, rather than through Keycloak.)

```sh
cub context create keycloak --server http://localhost:32180 --use
cub auth login
cub server keycloak import-local --dry-run   # see what it would copy
cub server keycloak import-local
```

Spaces are copied with their labels and annotations, Units with their current data, and the Links
between them. Revision history, targets and workers, triggers, filters and views are not copied,
and nothing is deleted from `Local`. What only the administrator could read becomes readable by
every member of the Keycloak organization who can view the Space it lands in, so check the dry run
for anything that should stay behind. A Space or Unit already in the Keycloak organization under the
same slug is left as it is, so running it again copies only what is new. `--space` copies just the
Spaces named.

### Connecting your identity provider

While you can use keycloak to manage users directly, in most cases you will want to connect a ConfigHub organization to your company's identity provider using OIDC or SAML:

```sh
cub server keycloak idp -i
```

This asks for your organization's name and email domain, then for your provider's OpenID
discovery URL and the client id and secret of an application registered for ConfigHub at their
end. Okta, Entra ID, Google Workspace and Auth0 all publish a discovery document, so one URL
replaces naming each endpoint. It finishes by printing a redirect URI to register with your
provider — sign-in fails on the way back without it.

For a SAML provider, pass its metadata and the attribute carrying each person's email, then
register Keycloak at the provider from the service-provider metadata URL the command prints:

```sh
cub server keycloak idp --saml-metadata-file pingfederate.xml --alias pingfederate \
  --org "Acme" --org-domain acme.com \
  --email-attribute mail --first-name-attribute givenName --last-name-attribute sn
```

The email domain is not cosmetic. ConfigHub resolves a user's organization from their token and
shows anyone who belongs to none a pending-approval page, and the domain is what makes someone
arriving through your provider a member. That is why the organization and the provider are set
up by one command rather than two: they only produce a working login together.

### Org roles

The server reads a user's org role from their Keycloak realm roles: `admin`, `manager`,
`editor`, `user`, `viewer`, `creator` or `none`. Give each person one: with several, the server
takes the first it recognizes, in no order you control. Someone holding none gets `creator`.
Grant one to a person in the Keycloak console
(Users → Role mapping), or to a Keycloak group, or derive them from your provider:

```sh
cub server keycloak idp --alias pingfederate \
  --role-attribute memberOf \
  --role-map "CN=confighub-admins,OU=Groups,DC=acme,DC=com=admin" \
  --role-map "CN=confighub-viewers,OU=Groups,DC=acme,DC=com=viewer"
```

Mapped roles follow the provider at every sign-in, so removing someone from the group removes
the role. Re-running with a different set of `--role-map` replaces the earlier set.

### The Keycloak console

```sh
cub server keycloak open              # opens it, admin password on your clipboard
cub server keycloak open --print-url  # just the URL
```

For anything the commands above do not cover — adding a user by hand, changing realm settings.
The password is Keycloak's own administrator, set on its first start. It is not a ConfigHub
account: it opens that console and nothing else.

### What the server holds

No password and no shared secret. The server authenticates to Keycloak by signing an assertion
with an Ed25519 key generated during the install; Keycloak holds only the public half, and the
client's service account is what reaches the admin API. Keycloak's own admin password is in a
separate Secret that only Keycloak reads, so it is not in the server's environment.

The bundled Keycloak runs in development mode with an embedded database, which is what lets it
come up on a laptop with no certificate and no DNS. An instance serving real users wants a
Keycloak of its own.

### A Keycloak you run, for an instance you deployed

`keycloak install` works on an instance this plugin installed and applies everything itself. If
you deployed ConfigHub from manifests you manage (say, the output of `install --dry-run`, edited
for your cluster), and run Keycloak yourself, it takes two commands.

They need Keycloak 26.7, the release ConfigHub runs and the one `keycloak install` deploys. Each
command reads Keycloak's version and refuses an older one, since the admin API they use changed in
26.7; a newer one gets a warning.

The first is the only one that needs an administrator of the whole Keycloak:

```sh
export KEYCLOAK_ADMIN_PASSWORD=...   # a master-realm administrator
cub server keycloak bootstrap --keycloak-url https://keycloak.acme.com
```

It creates the realm with one client, the server's, which signs in with a key generated here
(Keycloak holds only the public half). That client's service account administers this realm and
nothing else on the Keycloak. The key is written to `keycloak-client-key.jwk`; whoever runs
bootstrap can hand it to whoever runs ConfigHub. A master-realm client can stand in for the admin
user (`--admin-client-id`, secret in `$KEYCLOAK_ADMIN_CLIENT_SECRET`).

Everything else signs in as the server's client, with that key:

```sh
cub server keycloak configure \
  --keycloak-url https://keycloak.acme.com \
  --ui-url https://confighub.acme.com \
  --org acme --org-domain acme.com
```

It sets up the rest of the realm: organizations on, the CLI's and the UI's clients, the
organization, and the org roles. Then it writes merge patches for the server's ConfigMap
(`confighub-env`) and Secret (`confighub-secret-env`) and the UI's ConfigMap (`confighub-ui-env`).
Merge them into your manifests, or apply them with the `kubectl patch` commands it prints. It
never touches the cluster.

If External Secrets produces the server's Secret, a patch on that Secret lasts only until the
next sync. Pass `--secrets external-secrets --remote-key <path> [--remote-property <name>]`
instead: the key is written to `keycloak-client-key.jwk` for you to put in your secret store,
and an entry for the ExternalSecret (default `confighub-secret-env`) replaces the Secret patch.
With the Secrets Store CSI driver and AWS Secrets Manager, pass `--secrets secrets-store-csi
--secret-provider-class <name> --remote-key <secret> [--remote-property <name>]`: you get the key
file, the entries to add to that SecretProviderClass, and the volume the `confighub` Deployment
needs, since the driver writes a Secret only while a pod mounts the class.

Both read the key from `~/.confighub/keycloak/<keycloak host>/<realm>` (or `--out-dir`), or from
`--client-key-file` if you keep it elsewhere. `keycloak idp` works against this Keycloak with
`--keycloak-url`, signing in the same way.

## Which server version

`cub server install` asks the registry for the newest released ConfigHub version and installs
that, so this plugin does not have to be re-released every time the server is.

The version it resolved is written into the generated manifests, not a floating tag — so what is
running is answerable, and two people installing at the same moment get the same thing.

```sh
cub server install --image ghcr.io/confighubai/confighub:v0.11.2   # pick one
```

The UI is released with the server under the same version and follows it: server `v0.11.2` gets
`ghcr.io/confighub/ui:v0.11.2`. `--ui-image` names a different one, and is required when `--image`
is not a released version.

The oldest server this plugin installs is v0.11.2, the first release whose UI image writes only to
`/tmp`. The plugin runs the UI, like the server and Postgres, with a read-only root filesystem, and
an older UI does not start that way. Re-running `install` on an instance older than that is refused
too: move it with `cub server upgrade` first, which changes only the images and so works from any
version.

Re-running an install keeps the version the instance is already on; it resumes rather than
upgrading. Pass `--image` to move it, which is also how you install without reaching the
registry at all.

### Pulling from gcr.io

Every release is published to ghcr.io and copied to gcr.io, for networks that can reach Google's
registry and not GitHub's. `--registry gcr` takes the server and UI from there instead, version
lookup included:

```sh
cub server install --registry gcr   # gcr.io/confighubapp/confighub and .../ui
```

`--registry` also takes the prefix of your own mirror, holding the two images as
`<prefix>/confighub` and `<prefix>/ui`. Re-running an install with `--registry` keeps its version
and pulls it from the registry named. Postgres (`postgres:17-alpine`) and Keycloak
(`quay.io/keycloak/keycloak`) are not copied; `--keycloak-image` names a mirror of Keycloak.

## Upgrading

```sh
cub server upgrade                          # plan the newest release; changes nothing
cub server upgrade --version v0.11.2 --apply # upgrade the running instance
```

`upgrade` reads the instance from the cluster (`--kube-context`, `--kubeconfig`, `--namespace`),
so it works however the instance was deployed, including from manifests you keep yourself, with
nothing under `~/.confighub/servers`. It moves the server, the init container that migrates its
database, and the UI to the new version's tag, and keeps each image's registry, so a mirror stays
a mirror (copy the new version into it first).

It also reads the variables the server is given, from its Deployment and the ConfigMaps and Secrets
it reads with `envFrom`, and lists any the new version does not read, such as `WORKER_MASTER_SECRET`
after v0.10.0, with where each is set. It reads the names only and changes none of them: they live
in your manifests or secret manager, and an unread variable does no harm. Variables the server
still reads under an older name are listed the same way: the token signing key as
`JWT_PRIVATE_KEY_JWK`, and the registry's address as `OCI_EXTERNAL_HOST`, `OCI_EXTERNAL_PORT` and
`OCI_TOKEN_REALM`, which one `OCI_EXTERNAL_URL` replaces.

The newest release is looked up on ghcr.io and, where that cannot be reached, on gcr.io; `--version`
names one without asking either.

Before it changes anything it asks the instance's registry for the images it is moving to, and
lists each as found, not found, or unchecked. The server's Deployment is replaced, not rolled, so
the old pod is gone before the new image is pulled: `--apply` refuses when the registry says an
image is not there. A mirror that wants credentials cannot be asked from here and its images are
listed as unchecked; make sure they are in it first.

The plan also prints how to back the database up, as a `pg_dump` command for the bundled Postgres.
The new version migrates the database when it starts and the old one cannot run on a migrated
database, so a backup taken first is the only way back. And when the upgrade crosses a minor
version, which before 1.0 is not backward compatible, it lists what has to move with the server:
cub, the bot on each attached cluster, and your own API clients.

When the server sees `http` at the address its clients reach over `https`, and is given no
`CONFIGHUB_EXTERNAL_URL`, the plan prints the ConfigMap entry to add first. From v0.10.0 a server
in that state refuses every key login (see [The API's address](#the-apis-address)). The plan finds
out by asking the server at the address in the UI's ConfigMap. When that address is an https one
this machine cannot reach, the plan prints the entry with the condition under which it is needed.

It writes one strategic-merge patch per Deployment to `--out-dir`. Merge them into the manifests
you apply (they also work as kustomize patches), or run the `kubectl patch` commands it prints.
`--apply` patches the running Deployments itself, server first, and waits for each rollout. It then
waits for the API to answer at its own address, which behind a load balancer can take a few minutes
more, and runs the checks of [`cub server check`](#checking-an-instance). The
manifests still need the same change, or their next apply undoes the upgrade.

## Checking an instance

```sh
cub server check                                           # the server of cub's current context
cub server check --url https://confighub-api.example.com
```

`check` asks the API where the UI, the OCI registry and the identity provider are (`/api/info`)
and tries each from this machine. It also compares the token endpoint the server advertises with
the address it was asked at, and fails when the server sees `http` where clients use `https`,
which makes it refuse key logins (see [The API's address](#the-apis-address)). It changes nothing and reads nothing from the cluster. Run it
after changing how the instance is exposed: `cub cluster attach` gives Argo CD and Flux the
registry address the server advertises, and an install's NodePort address keeps being advertised
after the instance moves behind a load balancer. Set `OCI_EXTERNAL_URL` in the `confighub-env`
ConfigMap to where the registry really answers, or re-run the install with `--oci-url` (see
[The registry's address](#the-registrys-address)).

## Where it runs

With nothing named, an install creates a kind cluster. Name a kubeconfig context and it installs
into the cluster you already have:

```sh
cub server install                              # creates a kind cluster
cub server install --cluster-name evaluation    # ...under a different name
cub server install --kube-context my-cluster    # a cluster you already have
```

Both render the same manifests. An evaluation on a laptop and a real deployment differ in where
they run, not in what runs.

`--cluster-name` and `--kube-context` are the two halves of that choice — one creates, the other
uses — so naming both is refused rather than resolved.

### The registry's address

Clients pull Releases from the OCI registry at the address the server advertises at `/api/info`,
and `cub cluster attach` writes that address into Argo CD's or Flux's credentials.
`OCI_EXTERNAL_URL` gives the scheme, host and port to advertise; unset, the server derives them
from the client's request. Set it when the request can't tell — behind a load balancer that
terminates TLS and sends no forwarded headers, or with the registry on a name of its own:

```sh
cub server install --kube-context my-cluster --oci-url https://confighub-oci.example.com
cub server install --kube-context my-cluster --oci-url https://confighub-oci.example.com --dry-run
```

`--oci-url` is written to `OCI_EXTERNAL_URL` in the `confighub-env` ConfigMap; the port is the
scheme's default when the URL names none. `install -i` asks for it when installing into a cluster
you already have. A re-run without `--oci-url` keeps the one the instance was installed with. The server reads it from v0.10.4.

### The API's address

Behind an ingress or a load balancer, say where the API and the web UI are reached:

```sh
cub server install --kube-context my-cluster \
  --api-url https://confighub-api.example.com \
  --ui-url https://confighub.example.com
```

The web UI calls the API at `--api-url` from the browser (`CONFIGHUB_URL` in the `confighub-ui-env`
ConfigMap), and the server advertises `--ui-url` to its clients (`CONFIGHUB_UI_URL` in
`confighub-env`). An https `--api-url` is also written to `CONFIGHUB_EXTERNAL_URL`, described below.
Without the flags both are `http://localhost` on their node ports. A re-run without them keeps the
ones the instance was installed with. Install does not create the ingress: route the two names to
the Services `confighub-api` and `confighub-ui`. When the API does not answer at `--api-url` yet,
install finishes and prints how to sign in once it does.

A key login (`cub auth login --private-key`, and every bot) is signed for the token endpoint at
the address the client used, and the server accepts it for the address it saw the request arrive
at. The two differ behind a load balancer that terminates TLS and passes plain HTTP on without an
`X-Forwarded-Proto` header, as an AWS Network Load Balancer with a TLS listener does: the client
used `https`, the server saw `http`, and every key login is refused with `Invalid credentials`.

Put a load balancer or ingress that sends `X-Forwarded-Proto` in front of the API where you can:
an AWS Application Load Balancer, or an ingress controller such as Traefik or NGINX behind the
Network Load Balancer. The server trusts the header from a private address and then needs no
setting. Where you can't, tell the server its address in the `confighub-env` ConfigMap and restart
it:

```yaml
CONFIGHUB_EXTERNAL_URL: https://confighub-api.example.com
```

The server then accepts key logins signed for that address as well, and advertises its token
endpoint there. It reads the variable from v0.11.20. `cub server check` reports an instance that
needs it, and so does the plan `cub server upgrade` prints. `cub server install --api-url` and the
installer package's `api_url` set it from an https address, and a re-run of `cub server install`
keeps one you added.

### The database's volume

The bundled Postgres keeps its data on a PersistentVolumeClaim that, unless told otherwise, names
no StorageClass, so the cluster's default class provisions it. kind has one. Many clusters don't
— EKS Auto Mode ships with none — and there the claim stays `Pending` and the database never
starts. Name the class the volume comes from, and its size if 10Gi isn't right:

```sh
cub server install --kube-context my-cluster --storage-class auto-gp3
cub server install --kube-context my-cluster --storage-class auto-gp3 --storage-size 50Gi --dry-run
```

Before creating anything, an install into a cluster you already have checks that it has a default
StorageClass (one annotated `storageclass.kubernetes.io/is-default-class: "true"`). With none,
and no `--storage-class`, it stops and lists the classes the cluster does have; `--dry-run` checks
too, since a render applied by hand fails the same way. A cluster whose StorageClasses can't be
read from here, such as through a kubeconfig whose RBAC stops at the namespace, is warned about
rather than refused, and the rendered claim carries a comment saying what it needs. This never
creates a StorageClass: which one to use is the cluster owner's call.

If the database's claim does stay `Pending`, the install says so rather than timing out: it
watches the claim while it waits, stops as soon as the claim's events say it won't bind (no class
and no volume, or a class that doesn't exist), and otherwise reports the claim and its latest
events if it is still `Pending` when the wait runs out.

`install -i` lists the cluster's StorageClasses and asks for one when it has no default. A re-run
without the flags keeps the class and size the instance was installed with, and `cub server
upgrade` changes only the Deployments' images, so it keeps them too. A StatefulSet's claim
template can't change in place, so an install that would change them on a running database is
refused before anything is applied, with the commands to delete a database that never started.
A database you run yourself, such as RDS, needs none of this: `--database=external
--database-url <url>`.

### Prometheus metrics

The server serves Prometheus metrics at `/internal/metrics` on the API's port, 9090, whether or not
anything scrapes it. For a Prometheus that discovers pods by the `prometheus.io` annotations, as
its Kubernetes pod discovery and most charts that install it do, add them to the server's pod:

```sh
cub server install --kube-context my-cluster --enable-metrics
```

That sets `prometheus.io/scrape: "true"`, `prometheus.io/port: "9090"` and
`prometheus.io/path: /internal/metrics`. Scrape from inside the cluster: the Traefik ingress never
routes `/internal`, which also carries pprof. The OCI registry serves its own metrics on 9092,
which one set of annotations can't also name. A re-run keeps `--enable-metrics` without being told;
`--enable-metrics=false` removes the annotations. With `--installer` it needs a package that has
the `metrics` component, and one published before it was added is refused with what to do instead.

### Clusters with admission policies

Many clusters run admission webhooks (OPA Gatekeeper, Kyverno) that refuse a namespace without
the labels the organization requires, such as an owning team or a cost center. Name them, and the
install puts them on the namespace it creates:

```sh
cub server install --kube-context my-cluster \
  --namespace-label app.example.com/owner=platform \
  --namespace-label cost-center=1234 \
  --namespace-annotation example.com/contact=platform@example.com
```

Or, where a platform team creates namespaces through a process of its own, with whatever labels,
quotas and policies it requires, create it first and deploy into it:

```sh
kubectl create namespace confighub   # or however your cluster's namespaces are made
cub server install --kube-context my-cluster --create-namespace=false
```

The install then never applies the namespace, and checks that it exists before deploying anything,
`--dry-run` included. `cub server uninstall` deletes what the install applied there and leaves the
namespace in place. A kind cluster the install would create has no namespace of yours, so
`--create-namespace=false` is refused unless the cluster already exists.

These flags render with the [installer](#rendering-with-the-installer), so they imply
`--installer`; an instance rendered with this plugin's own manifests switches to the installer's,
and the install says so. The package's Namespace carries its own labels, enforcing the
`restricted` Pod Security Standard, and the labels and annotations you name are added to it with
`cub function local`, which needs `cub` on your PATH. One that would replace a value the package
sets, such as `pod-security.kubernetes.io/enforce`, is refused: create a namespace that needs other
values yourself, and pass `--create-namespace=false`. Every workload in the package meets `restricted`, and the
package's validation refuses a render where one doesn't, so a namespace your cluster labels for
`restricted` doesn't stop the install either. `install -i` asks for these when installing into a
cluster you already have.

What you chose is recorded in `namespace.yaml` in the out-dir, and a re-run, `cub server keycloak
install` and `cub server uninstall` keep it without being told. `--namespace-label` replaces the
recorded labels, and `--namespace-label ""` clears them; `--namespace-annotation` works the same way.
`cub server upgrade` patches only the Deployments, so it leaves the namespace as it is.

## Secrets from your secret store

By default the install applies the server's Secret, `confighub-secret-env`, itself. Where
credentials have to stay in a secret store (AWS Secrets Manager, Vault, GCP Secret Manager) and
reach the cluster through External Secrets or the Secrets Store CSI driver's `secretObjects`,
name the Secret those keep in sync instead:

```sh
cub server install --kube-context my-cluster --existing-secret confighub-from-vault
```

The server and the bundled database then read that Secret, and the install never applies one.
It still generates the values once, as it always does, and writes them to
`secrets/confighub-secret-values.json` as a flat JSON object, ready for your store
(`aws secretsmanager create-secret --secret-string file://...`, then External Secrets' `dataFrom`
`extract`). A re-run reuses them. With `--database=external`, `--database-url` is optional:
`DATABASE_URL` can be in your Secret instead.

Before it deploys anything, the install checks that the Secret is in the namespace and has every
key the server needs, and names any that are missing. Create the namespace first, so your
operator has somewhere to write the Secret. A re-run keeps `--existing-secret` without being
told; `--existing-secret=""` goes back to the Secret the install applies. With `--installer` the
name has to be `confighub-secret-env`, which the package's workloads read.

`cub server keycloak install` adds the Keycloak client key, `KEYCLOAK_CLIENT_PRIVATE_KEY_JWK`, to
the values file, and checks for it in your Secret before it applies anything. It has to be the
value the install generated, because Keycloak holds its public half.

## Re-running is safe

Every generated value — the token signing key, the database password, the administrator's public
key — is read back from the previous run's output and reused. Rotating the signing key would log
every session out; rotating the database password would lock the server out of its database. So re-running resumes rather than replacing, and a re-run after a
failed one picks up where it stopped.

```sh
cub server install --dry-run    # render everything, create nothing
```

Once an identity provider is installed, `cub server keycloak install` is the command that
re-renders the instance, and `cub server install` refuses rather than running. It would drop the
key the server authenticates to Keycloak with, and Keycloak does not re-import a realm it
already has — so that key could never be matched again.

## Install files

Files produced by an install live in one directory (`~/.confighub/servers/<name>` by
default, or `--out-dir`):

```
config/       manifests. No secrets — committable and diffable.
secrets/      the Secrets. Not committable.
installer/    with --installer: the installer's work directory, with the package it rendered
namespace.yaml  with --namespace-label, --namespace-annotation or --create-namespace=false
kubeconfig    for the cluster this install created
kind-cluster.yaml
```

With an identity provider installed, `config/` also holds Keycloak's manifests and the realm it
imports, and `secrets/` holds a second Secret that only Keycloak reads.

One exception is the admin private key which is stored in `~/.confighub/keys` per cub CLI convention.

## Uninstalling

```sh
cub server uninstall                 # delete the cluster and the generated config
cub server uninstall --keep-config   # keep the config, so a reinstall is the same instance
```

For a kind install this deletes the cluster and everything in it, database included. For an
install into an existing cluster it deletes the namespace and leaves the cluster alone, or, with
`--create-namespace=false`, deletes what it applied to the namespace and leaves the namespace. The
private key is left behind, even if it was generated as part of the install.

## Custom generating key material

`cub server install` generates several pieces of config automatically. These can also be generated piecemeal:

```sh
cub server key admin             # the local administrator's keypair
cub server key signing           # CONFIGHUB_TOKEN_SIGNING_KEY_JWK
cub server key keycloak-client   # the key a server authenticates to Keycloak with
```

`key admin` splits the halves: the public one to stdout for the instance's configuration, the
private one into cub's key directory where `cub auth login --private-key` finds it.

`key keycloak-client` is for pointing a server at a Keycloak you already run, rather than the
one `keycloak install` bundles. It generates one key and prints both halves: the private one to
stdout for `KEYCLOAK_CLIENT_PRIVATE_KEY_JWK`, and the public one to stderr as the inline JWKS to
put on the Keycloak client alongside `clientAuthenticatorType: client-jwt`. Run it once — halves
from two runs do not go together, and Keycloak reports that as a signature failure rather than
as a mismatched key.

## On a Mac, without Kubernetes

For a first look at ConfigHub on a Mac with Apple silicon, the plugin can run an instance as
three ordinary processes: PostgreSQL, the ConfigHub server, and a file server for the web UI. It
needs no Docker, no Kubernetes and no identity provider. Everything else in this README is about
the Kubernetes install, which is the way to run ConfigHub in earnest and the only way on other
platforms.

```sh
cub plugin install confighub/cub-server
cub server local up        # download what is missing, start the instance, sign in
cub server local open      # open the web UI, signed in
cub server local status    # what is running, on which ports, at which version
cub server local down      # stop it; the data stays
```

The first `up` downloads the server and the web UI for the newest ConfigHub release, and
PostgreSQL, about 125 MB in all, and takes around ten seconds on a fast connection. Later runs
download nothing and start in a couple of seconds. It ends with `cub` signed in as the instance's
administrator, in a new cub context that becomes the current one.

Use of the server is conditioned on the [evaluation license](EVALUATION-LICENSE.txt), as for the
Kubernetes install. `up` saves a copy beside the instance.

**Settings.** `~/.confighub/local/server.env` holds the server's configuration, ports included.
The first `up` writes it with defaults. After that it is yours to edit: later runs start the
server with what it says and rewrite nothing, and a change takes effect at the next `down` and
`up`. To start again from defaults, delete the file.

**Upgrading.** An instance stays on the ConfigHub version it started with.
`cub server local up --upgrade` moves it to the newest release and migrates the database;
`--version` names a release. An instance cannot move to an older version.

**Removing it.** `cub server local down --purge` stops the instance and deletes everything it
left: `~/.confighub/local` with the database, the settings and the downloads, the administrator
key in cub's key store, and the instance's cub context.

**Limits.** There is one local instance per user. Nothing restarts it after a reboot or a crash:
run `up` again. The server, PostgreSQL and the web UI all listen on this machine only. Servers up to v0.11.28
listen on every network interface, where nothing gets in without a token signed for the
administrator's key; so does an instance first started with cub-server v0.5.0, until
`CONFIGHUB_LISTEN_ADDRESS=127.0.0.1` is added to its `server.env`.

`cub server local up --help` has the flags for a network that cannot reach the registry, and
[docs/local-design.md](docs/local-design.md) says how it works.
