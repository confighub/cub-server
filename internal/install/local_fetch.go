package install

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// What a local instance downloads, and from where.
//
// The server and the web UI are OCI artifacts published for each ConfigHub
// release. PostgreSQL is the stock build that the embedded-postgres project
// publishes to Maven Central, at one version this plugin names with its
// checksum, so what runs is what was tested.
const (
	LocalServerRepo = "ghcr.io/confighubai/confighub-server-darwin-arm64"
	LocalUIRepo     = "ghcr.io/confighubai/confighub-ui-dist"

	localServerArchive = "confighub-server-darwin-arm64.tar.gz"
	localUIArchive     = "confighub-ui-dist.tar.gz"
	localLicenseFile   = "EVALUATION-LICENSE.txt"

	localPostgresVersion = "17.12.0"
	localPostgresSHA256  = "31fcf0b329fa909e050c1bc615bdb0fd6180add1043c2612f5acd5a086449c0b"
	localPostgresURL     = "https://repo1.maven.org/maven2/io/zonky/test/postgres/embedded-postgres-binaries-darwin-arm64v8/" +
		localPostgresVersion + "/embedded-postgres-binaries-darwin-arm64v8-" + localPostgresVersion + ".jar"
)

// downloadClient fetches archives. No overall timeout, unlike registryClient:
// sixty megabytes on a slow link takes as long as it takes, and the context
// ends it when the command is interrupted. A variable for tests.
var downloadClient = &http.Client{}

// artifactFile is one file of an OCI artifact: a layer whose title annotation
// is the file's name.
type artifactFile struct {
	Name   string
	Digest string
	Size   int64
}

// artifact is an OCI artifact's files, and what is needed to download them.
type artifact struct {
	registry, repo, token string
	Files                 []artifactFile
}

func (a *artifact) file(name string) (artifactFile, bool) {
	for _, f := range a.Files {
		if f.Name == name {
			return f, true
		}
	}
	return artifactFile{}, false
}

// registryGet makes one registry request, asking for an anonymous pull token
// when the registry wants one. It returns the token it ended up using, for the
// requests that follow.
func registryGet(ctx context.Context, client *http.Client, url, repo, token, accept string) (*http.Response, string, error) {
	do := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		return client.Do(req)
	}
	resp, err := do()
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == http.StatusUnauthorized && token == "" {
		challenge := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		if token, err = pullToken(ctx, challenge, repo); err != nil {
			return nil, "", fmt.Errorf("getting a pull token: %w", err)
		}
		if resp, err = do(); err != nil {
			return nil, "", err
		}
	}
	return resp, token, nil
}

// fetchArtifact reads the manifest of image:tag.
func fetchArtifact(ctx context.Context, image, tag string) (*artifact, error) {
	registry, repo, ok := strings.Cut(image, "/")
	if !ok {
		return nil, fmt.Errorf("cannot read a registry from %q", image)
	}
	url := fmt.Sprintf("https://%s/v2/%s/manifests/%s", registry, repo, tag)
	resp, token, err := registryGet(ctx, registryClient, url, repo, "", "application/vnd.oci.image.manifest.v1+json")
	if err != nil {
		return nil, fmt.Errorf("reading %s:%s: %w", image, tag, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s:%s is not published", image, tag)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("reading %s:%s: %s", image, tag, resp.Status)
	}
	var manifest struct {
		Layers []struct {
			Digest      string            `json:"digest"`
			Size        int64             `json:"size"`
			Annotations map[string]string `json:"annotations"`
		} `json:"layers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&manifest); err != nil {
		return nil, fmt.Errorf("reading the manifest of %s:%s: %w", image, tag, err)
	}
	a := &artifact{registry: registry, repo: repo, token: token}
	for _, l := range manifest.Layers {
		a.Files = append(a.Files, artifactFile{
			Name:   l.Annotations["org.opencontainers.image.title"],
			Digest: l.Digest,
			Size:   l.Size,
		})
	}
	return a, nil
}

// download writes one of the artifact's files to dest, and fails unless what
// arrived has the digest the manifest names.
func (a *artifact) download(ctx context.Context, f artifactFile, dest string) error {
	want, ok := strings.CutPrefix(f.Digest, "sha256:")
	if !ok {
		return fmt.Errorf("%s has a digest that is not sha256: %s", f.Name, f.Digest)
	}
	url := fmt.Sprintf("https://%s/v2/%s/blobs/%s", a.registry, a.repo, f.Digest)
	resp, _, err := registryGet(ctx, downloadClient, url, a.repo, a.token, "")
	if err != nil {
		return fmt.Errorf("downloading %s: %w", f.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: %s", f.Name, resp.Status)
	}
	return saveVerified(resp.Body, dest, want, f.Name)
}

// downloadURL fetches a plain URL to dest and checks its SHA-256.
func downloadURL(ctx context.Context, url, dest, sha string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := downloadClient.Do(req)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: %s", url, resp.Status)
	}
	return saveVerified(resp.Body, dest, sha, url)
}

// saveVerified copies r to dest, and removes dest again unless its SHA-256 is
// the one expected.
func saveVerified(r io.Reader, dest, sha, what string) error {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), r)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if got := hex.EncodeToString(h.Sum(nil)); got != sha {
			err = fmt.Errorf("its SHA-256 is %s, and %s was expected", got, sha)
		}
	}
	if err != nil {
		os.Remove(dest)
		return fmt.Errorf("downloading %s: %w", what, err)
	}
	return nil
}

// unpackInto runs fill on a new directory beside dest and moves it to dest when
// fill succeeds, so a directory that exists is always a complete one.
func unpackInto(dest string, fill func(dir string) error) error {
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".unpack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := fill(tmp); err != nil {
		return err
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

// untarGz unpacks a .tar.gz into dir. Entries that would land outside dir, and
// anything that is not a file or a directory, are refused: these archives hold
// nothing else.
func untarGz(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s is not a gzip archive: %w", archive, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading %s: %w", archive, err)
		}
		name := filepath.Clean(hdr.Name)
		if name == "." {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("%s holds %q, which is outside the archive", archive, hdr.Name)
		}
		target := filepath.Join(dir, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o755)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, tr)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s holds %q, which is neither a file nor a directory", archive, hdr.Name)
		}
	}
}

// unpackPostgres unpacks the embedded-postgres jar into dir. The jar is a zip
// holding one .txz, and the .txz is PostgreSQL's bin, lib and share. xz is not
// in Go's standard library, and every Mac has a tar that reads it.
func unpackPostgres(ctx context.Context, jar, dir string) error {
	zr, err := zip.OpenReader(jar)
	if err != nil {
		return fmt.Errorf("%s is not a zip archive: %w", jar, err)
	}
	defer zr.Close()
	var inner *zip.File
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, ".txz") {
			inner = f
			break
		}
	}
	if inner == nil {
		return fmt.Errorf("%s holds no .txz archive", jar)
	}
	txz := filepath.Join(dir, "postgres.txz")
	src, err := inner.Open()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(txz, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		src.Close()
		return err
	}
	_, err = io.Copy(out, src)
	src.Close()
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	defer os.Remove(txz)
	if out, err := exec.CommandContext(ctx, "/usr/bin/tar", "-xJf", txz, "-C", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("unpacking PostgreSQL: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// megabytes is a size for a progress line.
func megabytes(n int64) string {
	return fmt.Sprintf("%d MB", (n+500_000)/1_000_000)
}
