package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/confighub/cub-server/internal/config"
	"github.com/confighub/sdk/core/jwk"
	"gopkg.in/yaml.v3"
)

const (
	rolloutTimeout = 5 * time.Minute
	readyTimeout   = 3 * time.Minute
)

// Run performs an install. It is idempotent: every step either creates what is
// missing or reports what is already there, so re-running after a failure
// resumes rather than starting over or duplicating.
func Run(ctx context.Context, u UI, o *Options) error {
	if err := o.Defaults(); err != nil {
		return err
	}
	if err := o.resolvePorts(); err != nil {
		return err
	}
	if err := o.Validate(); err != nil {
		return err
	}

	if err := refuseIfKeycloakInstalled(o); err != nil {
		return err
	}

	if err := preflight(ctx, u, o); err != nil {
		return err
	}

	before := configDigests(o.OutDir)
	files, keyPath, err := generate(ctx, u, o)
	if err != nil {
		return err
	}
	after := configDigests(o.OutDir)

	if o.DryRun {
		u.section("Dry run: nothing was created in a cluster.",
			"manifests   "+o.OutDir,
			"key         "+keyPath,
			"",
			"Re-run without --dry-run to install this exact configuration.",
		)
		reportExistingSecret(u, o)
		return nil
	}

	kube, err := provisionCluster(ctx, u, o)
	if err != nil {
		return err
	}
	// A re-run reuses a cluster that already exists, and a context names one
	// that always does, so what is in it may not be this instance.
	if err := refuseIfAnotherInstance(ctx, kube, o, false); err != nil {
		return err
	}
	if err := refuseDatabaseClaimChange(ctx, kube, o); err != nil {
		return err
	}
	// A kubeconfig context's cluster was checked in preflight.
	if o.Target == TargetKind {
		if err := checkNamespaceExists(ctx, u, o, kube); err != nil {
			return err
		}
	}
	if err := checkExistingSecret(ctx, u, o, kube); err != nil {
		return err
	}

	if err := applyManifests(ctx, u, o, kube, files, "Installing ConfigHub"); err != nil {
		return err
	}
	if o.Installer {
		if err := restartChanged(ctx, u, o, kube, before, after); err != nil {
			return err
		}
	}

	if err := awaitReady(ctx, u, o, kube); err != nil {
		if o.ExternalAPIURL == "" || !errors.Is(err, errAPIUnreachable) {
			return err
		}
		// The rollouts finished. What is missing is in front of the instance,
		// and the operator may only be able to add it now that there are
		// Services to route to.
		u.warn("%v", err)
		u.warn("the server is up, but nothing answers for it at %s from here yet: route that name to Service confighub-api, then sign in", o.APIURL())
		return reportSuccess(u, o, keyPath, false)
	}

	return authenticate(ctx, u, o, keyPath)
}

// preflight checks what has to be true before anything is created, so that a
// missing prerequisite costs a message rather than a half-built cluster.
func preflight(ctx context.Context, u UI, o *Options) error {
	u.step("Checking prerequisites")

	if o.Target == TargetKind {
		if err := toolDocker.require(); err != nil {
			return fmt.Errorf("%w", err)
		}
		if _, err := run(ctx, toolDocker.name, "info"); err != nil {
			return fmt.Errorf("Docker is installed but not responding. Start Docker and try again")
		}
		u.detail("docker: running")
	}

	if err := toolKubectl.require(); err != nil {
		return err
	}
	u.detail("kubectl: found")

	if err := checkStorageClass(ctx, u, o, kubeEnv{context: o.KubeContext}); err != nil {
		return err
	}

	if o.Installer {
		if err := validateForInstaller(o.deploymentOptions()); err != nil {
			return err
		}
		_, version, err := installerBinary(ctx)
		if err != nil {
			return err
		}
		u.detail("installer: %s", version)
		if o.customizesNamespace() && !o.InstallerSet && o.InstallerPackage == "" {
			u.detail("rendering with the installer, which the namespace's settings need%s", rendererSwitch(o.OutDir))
		}
	}
	if len(o.NamespaceLabels) > 0 || len(o.NamespaceAnnotations) > 0 {
		if _, err := cubBinary(); err != nil {
			return fmt.Errorf("setting the namespace's labels and annotations runs cub function local, and cub is not on your PATH")
		}
	}
	if err := refuseNamespaceInNewCluster(o); err != nil {
		return err
	}
	// A cluster this creates is checked once it exists: see Run.
	if o.Target == TargetContext {
		if err := checkNamespaceExists(ctx, u, o, kubeEnv{context: o.KubeContext}); err != nil {
			return err
		}
	}
	return nil
}

// generate resolves the config surface, renders the manifests to disk, and
// stores the administrator's private key. It returns the rendered files and the
// path to that key.
//
// The two halves of the keypair are persisted together, in this one step,
// because that is the only moment both exist. Writing the public half into the
// ConfigMap and leaving the private half to a later step means any early return
// between them -- a dry run, a failed cluster create, a interrupted rollout --
// leaves an instance configured to trust a key nobody holds. Nothing can
// recover from that: only the holder ever had the private half.
func generate(ctx context.Context, u UI, o *Options) ([]config.File, string, error) {
	u.step("Generating configuration")

	prior, priorAdminJWK, priorImage, err := readPrior(o.OutDir)
	if err != nil {
		return nil, "", err
	}

	if err := resolveImage(u, o, priorImage); err != nil {
		return nil, "", err
	}
	if err := resolveUIImage(u, o); err != nil {
		return nil, "", err
	}
	warnIfCubTooOld(ctx, u, o)

	opts := o.deploymentOptions()
	switch {
	case priorAdminJWK != "":
		// Replacing this would register a new key at the next start and strand
		// the private key the operator already holds.
		opts.AdminPublicJWK = priorAdminJWK
		u.detail("keeping the administrator key from the previous run")

	case !o.NewAdminKey:
		// No previous run to read, but the operator may still hold a key from
		// one -- uninstall deliberately leaves it, since a credential is not
		// deployment state. Reuse it rather than minting a second key that
		// collides with it by name, which is what an uninstall followed by an
		// install used to do.
		public, path, err := reusableAdminKey(o.AdminKeyName)
		if err != nil {
			return nil, "", err
		}
		if public != "" {
			opts.AdminPublicJWK = public
			u.detail("reusing the administrator key already in cub's key store (%s)", path)
			u.detail("pass --new-admin-key to generate a new one instead")
		}
	}

	surface, err := config.Build(opts, prior)
	if err != nil {
		return nil, "", err
	}

	// Before anything reaches disk. The manifests name the administrator's
	// public key, so writing them first and failing here would leave an output
	// directory configuring an administrator nobody can be -- the same
	// unrecoverable state, arrived at through a later door.
	keyPath, err := persistAdminKey(u, o, surface)
	if err != nil {
		return nil, "", err
	}

	files, err := render(ctx, u, o, opts, surface)
	if err != nil {
		return nil, "", err
	}
	if err := writeRendered(o.OutDir, files); err != nil {
		return nil, "", err
	}
	if err := writeNamespaceSettings(o); err != nil {
		return nil, "", err
	}
	u.detail("wrote %d files to %s", len(files), o.OutDir)
	u.detail("image: %s", opts.Image)
	u.detail("ui image: %s", opts.UIImage)
	if ociURL := surface.Get(config.OCIURLEnv); ociURL != "" {
		u.detail("OCI registry advertised at %s (OCI_EXTERNAL_URL)", ociURL)
	}
	if o.ExistingSecret != "" {
		u.detail("secrets: read from the Secret %s, which you provide; install does not apply it", o.ExistingSecret)
	}
	if opts.Database == config.DatabaseInternal {
		class := "StorageClass " + opts.StorageClass
		if opts.StorageClass == "" {
			class = "the cluster's default StorageClass"
		}
		u.detail("database volume: %s from %s", opts.StorageSize, class)
	}

	return files, keyPath, nil
}

// persistAdminKey stores the private half of a freshly generated keypair, or
// locates the existing one when this run reused a public key.
//
// An empty path with no error means the public key was reused but its private
// half is not in cub's key store -- the operator moved or deleted it. The
// install can still proceed; only the sign-in cannot.
func persistAdminKey(u UI, o *Options, surface *config.Surface) (string, error) {
	if surface.AdminKey == nil {
		path, exists := keyExists(o.AdminKeyName)
		if exists {
			u.detail("using the existing administrator key %s", path)
			return path, nil
		}

		// This run reused a public key from a previous run, and the matching
		// private half is not here. The instance that would be installed is one
		// nobody can log into, and nothing can recover it: only the holder ever
		// had the private half.
		//
		// Refused rather than warned, and refused here -- before a cluster is
		// created -- because the alternative is several minutes of work ending
		// in a dead end. --skip-auth means the caller is managing credentials
		// themselves, so it is theirs to decide.
		if o.SkipAuth {
			u.warn("no private key named %q; --skip-auth, so continuing", o.AdminKeyName)
			return "", nil
		}
		return "", fmt.Errorf(
			"%s configures an administrator whose private key is not in cub's key store (expected %q).\n"+
				"    Nothing can recover it: only the holder ever had the private half.\n\n"+
				"    To start over with a fresh administrator key:\n"+
				"      cub server uninstall%s\n"+
				"      cub server install%s\n\n"+
				"    Or pass --skip-auth to install anyway and sort out credentials yourself.",
			o.OutDir, o.AdminKeyName, outDirFlag(o), outDirFlag(o))
	}

	if path, exists := keyExists(o.AdminKeyName); exists {
		// Only reachable with --new-admin-key: without it the existing key would
		// have been reused rather than a new one minted. Overwriting would
		// strand whatever the existing key belongs to.
		return "", fmt.Errorf(
			"--new-admin-key generated a key, but %q already exists at %s.\n"+
				"    Pass --admin-key-name to store the new one under a different name,\n"+
				"    or remove that file if it is no longer needed.",
			o.AdminKeyName, path)
	}

	path, err := writeAdminKey(o.AdminKeyName, surface.AdminKey.PrivateJWK)
	if err != nil {
		return "", err
	}
	u.detail("wrote the administrator key to %s", path)
	return path, nil
}

// reusableAdminKey returns the public half of a key already in cub's key store,
// so an install can adopt an administrator the operator can already sign in as.
//
// Empty with no error means there is no such key, which is the ordinary first
// install. An unreadable or unusable one is an error rather than a silent
// regeneration: minting a second key under a name that is already taken is the
// failure this exists to avoid.
func reusableAdminKey(name string) (public, path string, err error) {
	path, exists := keyExists(name)
	if !exists {
		return "", "", nil
	}
	privateJWK, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("reading the existing administrator key %s: %w", path, err)
	}
	public, err = config.PublicJWKFromPrivate(privateJWK)
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", path, err)
	}
	return public, path, nil
}

// heldAdminKeyName names the key in cub's key store whose public half is publicJWK, the
// administrator key an instance trusts, or returns "" when no key there is.
//
// A command run after the install, such as 'keycloak install', is not told which name the
// install stored the key under, and --admin-key-name may have chosen any. The instance's own
// record of the public half is what identifies it.
func heldAdminKeyName(publicJWK string) string {
	if publicJWK == "" {
		return ""
	}
	want, err := jwk.Thumbprint(json.RawMessage(publicJWK))
	if err != nil {
		return ""
	}
	store, err := CubStore()
	if err != nil {
		return ""
	}
	paths, err := filepath.Glob(filepath.Join(store.KeyDir(), "*.jwk"))
	if err != nil {
		return ""
	}
	sort.Strings(paths)
	for _, path := range paths {
		privateJWK, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		public, err := config.PublicJWKFromPrivate(privateJWK)
		if err != nil {
			continue
		}
		if got, err := jwk.Thumbprint(json.RawMessage(public)); err == nil && got == want {
			return strings.TrimSuffix(filepath.Base(path), ".jwk")
		}
	}
	return ""
}

// outDirFlag echoes back a non-default --out-dir, so the recovery commands this
// package prints can be pasted rather than adjusted.
func outDirFlag(o *Options) string {
	def, err := defaultOutDir(o.instanceName())
	if o.OutDir == "" || (err == nil && o.OutDir == def) {
		return ""
	}
	return " --out-dir " + o.OutDir
}

// readPrior recovers what an earlier run generated, from its own output.
//
// The generated files are the state. A separate state file would be a second
// thing to lose, and these values are already sitting in the Secret in a form
// meant to be read. A missing or unparseable previous run is not an error:
// generating fresh is correct for a first run.
func readPrior(outDir string) (config.Preserved, string, string, error) {
	prior := config.Preserved{}

	// Both Secrets: generated values are preserved wherever they were rendered,
	// and Keycloak's admin password is one of them. Missing the second file
	// would rotate a password Keycloak only reads on a first start, leaving the
	// console reachable with a value nothing records.
	for _, name := range []string{config.SecretFile, config.KeycloakSecretFile} {
		secretPath := filepath.Join(outDir, config.SecretsDir, name)
		data, err := os.ReadFile(secretPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, "", "", err
		}
		var doc struct {
			StringData map[string]string `yaml:"stringData"`
		}
		if yaml.Unmarshal(data, &doc) == nil {
			for k, v := range doc.StringData {
				prior[k] = v
			}
		}
	}

	data, err := renderedConfigMapData(outDir, serverConfigMap)
	if err != nil {
		return nil, "", "", err
	}
	adminJWK := data[config.AdminJWKEnv]
	// Not generated, but chosen once, at install: a re-run, and 'keycloak
	// install', render the ConfigMap again without being told.
	for _, name := range []string{config.OCIURLEnv, config.ExternalURLEnv} {
		if v := data[name]; v != "" {
			prior[name] = v
		}
	}

	// The image this instance is already on. Recovered so that re-running an
	// install does not quietly move it to whatever is newest -- a re-run
	// resumes, it does not deploy.
	image, err := renderedContainerImage(outDir, serverDeploymentName, serverDeploymentName)
	if err != nil {
		return nil, "", "", err
	}

	return prior, adminJWK, image, nil
}

// provisionCluster returns the kube environment to install into, creating a kind
// cluster first when that is the target.
func provisionCluster(ctx context.Context, u UI, o *Options) (kubeEnv, error) {
	if o.Target == TargetContext {
		u.step("Using existing cluster")
		u.detail("context: %s", o.KubeContext)
		return kubeEnv{context: o.KubeContext}, nil
	}

	u.step("Preparing the cluster")
	kubeconfig, err := createKindCluster(u, o)
	if err != nil {
		return kubeEnv{}, err
	}
	u.detail("kubeconfig: %s", kubeconfig)
	return kubeEnv{kubeconfig: kubeconfig}, nil
}

// applyManifests applies the rendered files by sync wave, and within a wave by
// kind, then in their numbered order.
//
// step is the heading to print, because an install applies everything under one
// and adding an identity provider applies it in two passes with a wait between
// them. See internal/install/keycloak.go.
func applyManifests(ctx context.Context, u UI, o *Options, kube kubeEnv, files []config.File, step string) error {
	u.step("%s", step)

	files = appliedFiles(o, files)
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, filepath.Join(o.OutDir, f.Path))
	}
	// The filenames carry their own apply order (00-namespace before the things
	// inside it, the Secret before the Deployment that reads it). Sorting by
	// path preserves it where sync waves and kinds leave two resources
	// unordered: see applyFiles.
	sort.Strings(paths)

	if err := kube.applyFiles(ctx, paths); err != nil {
		return err
	}
	u.detail("applied %d manifests to namespace %q", len(paths), o.Namespace)
	return nil
}

// awaitReady blocks until the instance is actually serving.
func awaitReady(ctx context.Context, u UI, o *Options, kube kubeEnv) error {
	u.step("Waiting for it to come up")

	if o.Database == string(config.DatabaseInternal) {
		u.detail("database...")
		if err := awaitDatabase(ctx, o, kube, claimCheckInterval); err != nil {
			return err
		}
	}

	u.detail("server...")
	if err := kube.waitForRollout(ctx, o.Namespace, "deployment", "confighub", rolloutTimeout); err != nil {
		return err
	}

	u.detail("web UI...")
	if err := kube.waitForRollout(ctx, o.Namespace, "deployment", uiDeploymentName, rolloutTimeout); err != nil {
		return err
	}

	u.detail("api at %s...", o.APIURL())
	if err := waitForAPI(ctx, o.APIURL(), readyTimeout); err != nil {
		return fmt.Errorf("%w: %w", errAPIUnreachable, err)
	}
	return nil
}

// errAPIUnreachable is awaitReady's when the workloads are up and the API does
// not answer at its address.
var errAPIUnreachable = errors.New("the API is not reachable")

// authenticate points cub at the new instance and signs in, so the command ends
// with the caller able to use what it built rather than with instructions.
func authenticate(ctx context.Context, u UI, o *Options, keyPath string) error {
	u.step("Signing in")

	if keyPath == "" {
		// generate already explained why, in detail. Do not repeat it.
		return reportSuccess(u, o, "", false)
	}

	if o.SkipAuth {
		u.detail("--skip-auth: leaving the instance running without signing in")
		return reportSuccess(u, o, keyPath, false)
	}

	cub, err := cubBinary()
	if err != nil {
		u.warn("cub is not on PATH, so this last step is yours to run")
		return reportSuccess(u, o, keyPath, false)
	}
	if !reportCubVersion(u, cub, checkCubVersion(ctx, cub, o.Image)) {
		u.warn("so this last step is yours to run, once cub is upgraded")
		return reportSuccess(u, o, keyPath, false, cubUpgrade)
	}

	if err := login(ctx, cub, o.APIURL(), o.AdminKeyName); err != nil {
		return err
	}
	if err := verify(ctx, cub); err != nil {
		return err
	}
	if name := activeContextName(); name != "" {
		u.detail("signed in; cub context %q now points at %s", name, o.APIURL())
		u.detail("the web UI is at %s", o.UIURL())
	} else {
		u.detail("signed in as the local administrator")
	}
	return reportSuccess(u, o, keyPath, true)
}

// reportSuccess closes the install. When it is not authenticated, the sign-in
// commands are printed for the operator to run, after first, which are whatever
// has to happen before they can work.
func reportSuccess(u UI, o *Options, keyPath string, authenticated bool, first ...string) error {
	lines := []string{
		"UI           " + o.UIURL(),
		"API          " + o.APIURL(),
		"namespace    " + o.Namespace,
		"config       " + o.OutDir,
	}
	if keyPath != "" {
		lines = append(lines, "key          "+keyPath)
	}
	u.section("ConfigHub is running.", lines...)

	if authenticated {
		u.section("You are signed in. Next:",
			"cub space list",
			"cub auth browser-session      # open the same session in a browser",
		)
	} else {
		lines := append(append([]string{}, first...), manualLoginInstructions(o.APIURL(), o.AdminKeyName)...)
		u.section("To sign in:", lines...)
	}

	u.section("The Secret is not committable:",
		filepath.Join(o.OutDir, config.SecretsDir),
	)
	reportExistingSecret(u, o)
	return nil
}

// reportExistingSecret says where the values for the operator's Secret are, and
// that keeping them there is the operator's to do.
func reportExistingSecret(u UI, o *Options) {
	if o.ExistingSecret == "" {
		return
	}
	lines := []string{
		"Install generated its values once, and reuses them on every re-run:",
		"",
		"  " + filepath.Join(o.OutDir, config.SecretsDir, config.SecretValuesFile),
		"",
		"Load them into your secret store and sync them to Secret " + o.ExistingSecret,
		"in namespace " + o.Namespace + ". Keep " + config.SigningKeyEnv + " as it is:",
		"a new one logs every session out.",
	}
	if recorded, _ := readStringData(filepath.Join(o.OutDir, config.SecretsDir, config.SecretFile)); recorded != nil && recorded["DATABASE_URL"] == "" {
		lines = append(lines, "", "Add DATABASE_URL, the external database's connection string, yourself.")
	}
	u.section("The server reads the Secret "+o.ExistingSecret+", which you provide.", lines...)
}
