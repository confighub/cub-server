package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/confighub/cub-server/internal/config"
)

// renderFor writes the manifests an install with these options would.
func renderFor(t *testing.T, o *Options) *config.Surface {
	t.Helper()
	prior, _, _, err := readPrior(o.OutDir)
	if err != nil {
		t.Fatal(err)
	}
	opts := o.deploymentOptions()
	surface, err := config.Build(opts, prior)
	if err != nil {
		t.Fatal(err)
	}
	files, err := config.Render(surface, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		path := filepath.Join(o.OutDir, f.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, f.Content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return surface
}

func urlOptions(t *testing.T, dir, api, ui string, apiPort int) *Options {
	t.Helper()
	o := &Options{
		Target: TargetContext, KubeContext: "prod", OutDir: dir, Image: "img:v1", UIImage: "ui:v1",
		APINodePort: apiPort, UINodePort: 32183, ExternalAPIURL: api, ExternalUIURL: ui,
	}
	if err := o.Defaults(); err != nil {
		t.Fatal(err)
	}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	return o
}

func wantSurface(t *testing.T, s *config.Surface, want map[string]string) {
	t.Helper()
	for name, value := range want {
		if got := s.Get(name); got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}
}

// The addresses reach every setting made from them, and a re-run that does not
// name them again keeps them.
func TestExternalURLsAreRenderedAndKept(t *testing.T) {
	dir := t.TempDir()
	want := map[string]string{
		"CONFIGHUB_URL":       "https://confighub-api.example.com",
		"CONFIGHUB_UI_URL":    "https://confighub.example.com",
		config.ExternalURLEnv: "https://confighub-api.example.com",
	}
	// A trailing slash would double up in the paths appended to it.
	wantSurface(t, renderFor(t, urlOptions(t, dir, "https://confighub-api.example.com/", "https://confighub.example.com", 32180)), want)
	wantSurface(t, renderFor(t, urlOptions(t, dir, "", "", 32180)), want)
}

// Without the flags the addresses are the node ports', and follow them.
func TestLocalURLsFollowTheNodePort(t *testing.T) {
	dir := t.TempDir()
	renderFor(t, urlOptions(t, dir, "", "", 32180))
	wantSurface(t, renderFor(t, urlOptions(t, dir, "", "", 32190)), map[string]string{
		"CONFIGHUB_URL":       "http://localhost:32190",
		"CONFIGHUB_UI_URL":    "http://localhost:32183",
		config.ExternalURLEnv: "",
	})
}

func TestExternalURLsAreValidated(t *testing.T) {
	for flag, o := range map[string]Options{
		"--api-url": {ExternalAPIURL: "confighub-api.example.com"},
		"--ui-url":  {ExternalUIURL: "https://example.com/confighub"},
	} {
		o.Target, o.KubeContext, o.OutDir = TargetContext, "prod", t.TempDir()
		if err := o.Defaults(); err != nil {
			t.Fatal(err)
		}
		if err := o.Validate(); err == nil || !strings.Contains(err.Error(), flag) {
			t.Errorf("%s: err = %v, want the flag named", flag, err)
		}
	}
}
