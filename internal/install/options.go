package install

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/confighub/cub-server/internal/config"
)

// Target is where the instance is installed.
type Target string

const (
	// TargetKind creates a local cluster. The only prerequisite is Docker, and
	// nothing about the machine has to be true beforehand -- no cluster, no
	// kubeconfig, no DNS.
	TargetKind Target = "kind"

	// TargetContext installs into a cluster that already exists, named by a
	// context in the caller's kubeconfig.
	TargetContext Target = "context"
)

// Defaults that are chosen rather than inherited, gathered so they are visible
// in one place instead of spread across flag declarations.
const (
	DefaultClusterName = "confighub"
	DefaultNamespace   = "confighub"

	// DefaultAPINodePort and DefaultOCINodePort sit inside Kubernetes' NodePort
	// range. They are fixed rather than allocated because kind has to publish
	// them on the host at cluster-creation time, before anything exists to ask.
	DefaultAPINodePort = 32180
	DefaultOCINodePort = 32181

	// DefaultKeycloakNodePort is published by a kind install whether or not an
	// identity provider is ever added, because kind cannot publish it later.
	DefaultKeycloakNodePort = 32182

	// DefaultUINodePort is where a browser reaches the web UI. The UI is its own
	// container, and without a proxy in front it has its own origin.
	DefaultUINodePort = 32183

	// DefaultAdminKeyName is the alias the administrator's private key is stored
	// under in cub's key directory, where `cub auth login --private-key` finds
	// it by that name.
	DefaultAdminKeyName = "confighub-admin"
)

// Options is everything `cub server install` needs. Every field is settable by
// a flag; interactive mode fills the same struct by asking, so the two paths
// cannot drift apart.
type Options struct {
	Target      Target
	ClusterName string // kind cluster to create (TargetKind)
	KubeContext string // existing context to install into (TargetContext)

	Namespace string
	Image     string

	// Registry is where ConfigHub's own images come from when Image and
	// UIImage do not name them: "ghcr" (empty), "gcr", or a mirror prefix.
	// See ParseRegistry.
	Registry string

	// UIImage is the web UI's image. Empty means the release matching Image;
	// see resolveUIImage.
	UIImage string

	Database    string // "internal" or "external"
	DatabaseURL string

	APINodePort int
	OCINodePort int

	// KeycloakNodePort is where the browser reaches the bundled identity
	// provider, reserved at cluster creation. See kind.go.
	KeycloakNodePort int

	// UINodePort is where the browser reaches the web UI.
	UINodePort int

	// ExternalAPIURL and ExternalUIURL are where clients reach the API and
	// browsers the web UI when that is not the NodePort on this machine: an
	// ingress or a load balancer in front of the Services. Empty keeps the ones
	// a previous run recorded. Read them through APIURL and UIURL.
	ExternalAPIURL string
	ExternalUIURL  string

	// OCIURL is where clients reach the OCI registry, written to the server's
	// OCI_EXTERNAL_URL. Empty keeps the one a previous run recorded, or leaves
	// the server to work it out. See config.Options.OCIURL.
	OCIURL string

	// StorageClass is the StorageClass the bundled database's volume claim
	// names, and StorageSize the size it asks for. Empty keeps what a previous
	// run rendered; with none, the cluster's default class and
	// config.DefaultStorageSize. See config.Options.StorageClass.
	StorageClass string
	StorageSize  string

	// Metrics annotates the server's pod for Prometheus to scrape. Kept from
	// the previous render unless MetricsSet says --enable-metrics was given,
	// so that --enable-metrics=false turns it off. See
	// config.Options.Metrics.
	Metrics    bool
	MetricsSet bool

	// ExistingSecret names a Secret the operator provides, which the server
	// reads instead of one install applies. Empty keeps the one a previous run
	// recorded; ExistingSecretSet says the flag was given, so that
	// --existing-secret="" goes back to the rendered Secret. See
	// existing_secret.go.
	ExistingSecret    string
	ExistingSecretSet bool

	// CreateNamespace is false to deploy into a namespace the operator created,
	// which install then leaves as it is. Nil keeps what a previous run
	// recorded, and is otherwise true. False implies Installer. See
	// namespace.go.
	CreateNamespace *bool

	// NamespaceLabels and NamespaceAnnotations are set on the Namespace install
	// creates, for clusters whose admission policies require them. Each is kept
	// from a previous run unless its Set field says the flag was given.
	// A label or annotation implies Installer.
	NamespaceLabels         map[string]string
	NamespaceLabelsSet      bool
	NamespaceAnnotations    map[string]string
	NamespaceAnnotationsSet bool

	// Keycloak is set by `cub server keycloak install` and nil otherwise. It is
	// the second chapter of an install, not a variation on the first: the
	// server runs perfectly well without it, and keeps its local administrator
	// afterwards. See internal/config/keycloak.go.
	Keycloak *config.Keycloak

	AdminKeyName string

	// NewAdminKey forces a fresh administrator keypair even when one of that
	// name is already in cub's key store.
	//
	// The default is to reuse, because uninstall leaves the key behind on
	// purpose -- a credential is not deployment state -- so reinstalling should
	// keep working with the key you already hold.
	NewAdminKey bool

	// OutDir is where the generated manifests are written. They are kept rather
	// than discarded because they are the record of what was installed, and
	// because re-running reads them back to avoid rotating generated secrets.
	OutDir string

	// DryRun generates and writes everything without touching a cluster.
	DryRun bool

	// SkipAuth leaves the instance running without logging in. For CI, which
	// often wants the key rather than a session.
	SkipAuth bool

	// Installer renders the manifests with the installer, from ConfigHub's
	// installer package, rather than from this plugin's own manifests. See
	// installer.go.
	Installer bool

	// InstallerSet says --installer was given, either way. Unset, an instance
	// keeps the renderer it was installed with.
	InstallerSet bool

	// InstallerPackage is the installer package to render, as the installer's
	// --pull takes it: an oci:// reference, a directory or a .tgz. Empty is
	// the package for the server's version, from the server image's registry
	// (see Registry).
	// Setting it implies Installer.
	InstallerPackage string
}

// Defaults fills in what the caller did not set.
func (o *Options) Defaults() error {
	// First, while an unset --cluster-name still reads as unset. An out-dir
	// that records its cluster decides which one it is. See instance.go.
	if err := o.adoptRecordedCluster(); err != nil {
		return err
	}
	if o.Target == "" {
		// Which cluster to use follows from whether one was named. A kubeconfig
		// context names a cluster that exists; nothing named means create one.
		// Asking for both an answer and the evidence for it leaves two flags
		// that can disagree, and a rule whose only job is to catch them.
		if o.KubeContext != "" {
			o.Target = TargetContext
		} else {
			o.Target = TargetKind
		}
	}
	// Only meaningful for a cluster this creates. Left empty otherwise so that
	// naming one alongside a kubeconfig context reads as the contradiction it is.
	if o.ClusterName == "" && o.Target == TargetKind {
		o.ClusterName = DefaultClusterName
	}
	if o.Namespace == "" {
		o.Namespace = DefaultNamespace
	}
	if o.Database == "" {
		o.Database = string(config.DatabaseInternal)
	}
	// Ports are deliberately left at zero here, which is how resolvePorts tells
	// "the caller did not choose" from "the caller chose this". It runs after
	// OutDir is known, because an instance that already exists has ports of its
	// own and they outrank any default.
	//
	// Keycloak's addresses are likewise not defaulted here; keycloakAddresses
	// derives them once the ports are settled.
	if o.AdminKeyName == "" {
		o.AdminKeyName = DefaultAdminKeyName
	}
	if o.OutDir == "" {
		dir, err := defaultOutDir(o.instanceName())
		if err != nil {
			return err
		}
		o.OutDir = dir
	}
	if err := o.adoptRecordedNamespace(); err != nil {
		return err
	}
	switch {
	case o.InstallerPackage != "":
		if o.InstallerSet && !o.Installer {
			return fmt.Errorf("--installer-package renders with the installer, and --installer=false asks not to; pass one or the other")
		}
		o.Installer = true
	case o.customizesNamespace():
		// The namespace's settings are applied to the installer's render.
		if o.InstallerSet && !o.Installer {
			return fmt.Errorf("--namespace-label, --namespace-annotation and --create-namespace=false render with the installer, " +
				"and --installer=false asks not to; pass one or the other")
		}
		o.Installer = true
	case !o.InstallerSet:
		o.Installer = renderedWithInstaller(o.OutDir)
	}
	if err := o.adoptRecordedSecret(); err != nil {
		return err
	}
	if err := o.adoptRecordedMetrics(); err != nil {
		return err
	}
	if err := o.adoptRecordedURLs(); err != nil {
		return err
	}
	return o.adoptRecordedStorage()
}

// adoptRecordedURLs keeps the API's and the UI's external addresses from the
// previous render when no flag names them, so that a re-run, or 'keycloak
// install', does not put the NodePort's back.
//
// A recorded localhost address is not adopted: it is the NodePort's own, which
// follows the ports this run settles on.
func (o *Options) adoptRecordedURLs() error {
	for _, u := range []struct {
		url            *string
		configMap, key string
	}{
		{&o.ExternalAPIURL, uiConfigMapName, "CONFIGHUB_URL"},
		{&o.ExternalUIURL, serverConfigMap, "CONFIGHUB_UI_URL"},
	} {
		if *u.url != "" {
			continue
		}
		data, err := renderedConfigMapData(o.OutDir, u.configMap)
		if err != nil {
			return err
		}
		if recorded, err := url.Parse(data[u.key]); err == nil && recorded.Hostname() != "" && recorded.Hostname() != "localhost" {
			*u.url = data[u.key]
		}
	}
	return nil
}

// uiConfigMapName is the ConfigMap the UI's container reads.
const uiConfigMapName = "confighub-ui-env"

// adoptRecordedStorage keeps the bundled database's StorageClass and size from
// the previous render when no flag names them.
//
// Chosen once, at install: a re-run, and 'keycloak install', render the
// StatefulSet again without being told, and a claim template that lost its
// class would be one the API server refuses to apply, since a StatefulSet's
// claim templates cannot change.
func (o *Options) adoptRecordedStorage() error {
	if o.Database != string(config.DatabaseInternal) || (o.StorageClass != "" && o.StorageSize != "") {
		return nil
	}
	class, size, err := renderedDatabaseClaim(o.OutDir)
	if err != nil {
		return err
	}
	if o.StorageClass == "" {
		o.StorageClass = class
	}
	if o.StorageSize == "" {
		o.StorageSize = size
	}
	return nil
}

// adoptRecordedMetrics keeps --enable-metrics from the previous render when the
// flag is not given, so that a re-run, or 'keycloak install', which render the
// Deployment again without being told, do not drop the annotations a
// Prometheus is scraping by.
func (o *Options) adoptRecordedMetrics() error {
	if o.MetricsSet {
		return nil
	}
	on, err := renderedMetrics(o.OutDir)
	if err != nil {
		return err
	}
	o.Metrics = on
	return nil
}

// instanceName is what this install is called on disk. The cluster name for a
// kind install; the context name otherwise, so two installs into two clusters do
// not overwrite each other's generated secrets.
func (o *Options) instanceName() string {
	if o.Target == TargetContext && o.KubeContext != "" {
		return sanitize(o.KubeContext)
	}
	return sanitize(o.ClusterName)
}

// defaultOutDir puts the generated config beside cub's own configuration, since
// that is already the directory holding the private key this install produces.
func defaultOutDir(instance string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine a home directory for the generated config: %w", err)
	}
	return filepath.Join(home, ".confighub", "servers", instance), nil
}

// sanitize keeps a name usable as a single path segment. Kubernetes context
// names routinely contain slashes and colons (an EKS ARN, for one).
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '-', r == '_', r == '.':
			return r
		default:
			return '-'
		}
	}, s)
}

// Validate rejects combinations that cannot produce a working install, before
// anything is created.
func (o *Options) Validate() error {
	switch o.Target {
	case TargetKind:
	case TargetContext:
		if o.KubeContext == "" {
			// Only reachable by naming --target=context explicitly, since
			// otherwise this mode is chosen by --kube-context being present.
			return fmt.Errorf("--target=context needs the context to install into: pass --kube-context")
		}
		if o.ClusterName != "" {
			return fmt.Errorf(
				"--cluster-name creates a cluster and --kube-context uses one you have; pass one or the other")
		}
	default:
		return fmt.Errorf("unknown target %q: expected kind or context", o.Target)
	}

	if _, err := ParseRegistry(o.Registry); err != nil {
		return err
	}

	if err := o.validateNamespaceSettings(); err != nil {
		return err
	}

	// The installer package names the server's Secret itself, and has no input
	// to change it.
	if o.Installer && o.ExistingSecret != "" && o.ExistingSecret != config.DefaultSecretName {
		return fmt.Errorf("--installer renders workloads that read the Secret %s; with it, --existing-secret has to be %s, not %q",
			config.DefaultSecretName, config.DefaultSecretName, o.ExistingSecret)
	}

	if err := config.ValidateAPIURL(o.ExternalAPIURL); err != nil {
		return err
	}
	if err := config.ValidateUIURL(o.ExternalUIURL); err != nil {
		return err
	}

	// The rest is the generator's own contract, checked by the same code that
	// will check it again at Build time. Calling it here means a bad combination
	// is reported before a cluster is created rather than after.
	scOpts := o.deploymentOptions()
	return scOpts.Validate()
}

// deploymentOptions projects onto the generator's option struct.
//
// The two are deliberately separate: this one describes an install (which
// cluster, whether to create it, whether to log in), and the generator's
// describes a deployment. Only the overlap crosses over.
func (o *Options) deploymentOptions() config.Options {
	opts := config.Options{
		Namespace:      o.Namespace,
		Image:          o.Image,
		UIImage:        o.UIImage,
		APIURL:         o.APIURL(),
		UIURL:          o.UIURL(),
		OCIURL:         o.OCIURL,
		Database:       config.DatabaseMode(o.Database),
		DatabaseURL:    o.DatabaseURL,
		StorageClass:   o.StorageClass,
		StorageSize:    o.StorageSize,
		ExistingSecret: o.ExistingSecret,
		Ingress:        config.IngressNone,
		APINodePort:    o.APINodePort,
		OCINodePort:    o.OCINodePort,
		UINodePort:     o.UINodePort,
		Metrics:        o.Metrics,
		Keycloak:       o.Keycloak,
	}
	opts.Defaults()
	return opts
}

// APIURL is where the instance answers once it is up.
//
// A NodePort published on the host by kind, so this is a real URL that survives
// the terminal closing -- not a port-forward that has to stay running. Or the
// address the operator gave, when something else is in front of it.
func (o *Options) APIURL() string {
	if u := origin(o.ExternalAPIURL); u != "" {
		return u
	}
	return fmt.Sprintf("http://localhost:%d", o.APINodePort)
}

// UIURL is where a browser opens the web UI.
func (o *Options) UIURL() string {
	if u := origin(o.ExternalUIURL); u != "" {
		return u
	}
	return fmt.Sprintf("http://localhost:%d", o.UINodePort)
}

// origin drops what a URL may carry around its scheme, host and port, since
// paths are appended to it and a browser's Origin header has no trailing slash.
func origin(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}
