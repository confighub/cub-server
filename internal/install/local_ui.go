package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strings"
	"syscall"
	"time"
)

// The web UI's file server.
//
// The UI is static files that call the API from the browser. In a cluster an
// nginx container serves them; here this plugin does, as a process of its own,
// and behaves as that nginx does:
//
//   - /config.json says where the API is, and is never cached
//   - a path that is not a file answers index.html, so a deep link loads the app
//   - /assets/ holds files named by their content hash, cacheable for good;
//     everything else is revalidated

// localUIHandler serves the UI in dir, for a browser that reaches the API at
// apiURL.
func localUIHandler(dir fs.FS, apiURL string) http.Handler {
	config, _ := json.Marshal(map[string]string{"apiBaseUrl": apiURL})
	files := http.FileServerFS(dir)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "config.json" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(config)
			return
		}

		info, err := fs.Stat(dir, orDot(name))
		isFile := err == nil && !info.IsDir()
		switch {
		case isFile && strings.HasPrefix(name, "assets/"):
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case isFile:
			w.Header().Set("Cache-Control", "no-cache")
		case strings.HasPrefix(name, "assets/"):
			// A missing asset is a missing asset. Answering it with the app's
			// HTML would hand a script tag a page.
			http.NotFound(w, r)
			return
		default:
			// A route of the app, not a file: serve the app and let it route.
			w.Header().Set("Cache-Control", "no-cache")
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		files.ServeHTTP(w, r)
	})
}

func orDot(name string) string {
	if name == "" {
		return "."
	}
	return name
}

// ServeLocalUI serves the UI in dir on a loopback port until it is signalled.
// It is what `up` starts as the instance's third process.
func ServeLocalUI(ctx context.Context, dir string, port int, apiURL string) error {
	if _, err := os.Stat(dir + "/index.html"); err != nil {
		return fmt.Errorf("%s holds no web UI: %w", dir, err)
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           localUIHandler(os.DirFS(dir), apiURL),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	fmt.Fprintf(os.Stderr, "serving %s on http://localhost:%d for the API at %s\n", dir, port, apiURL)
	if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
