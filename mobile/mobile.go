// Package mobile is the gomobile entry point for the Android shell.
// It starts the same in-process HTTP server the Windows build uses
// and hands the loopback URL to the Java side, which loads it in a
// WebView. The exported surface stays plain string/error so gomobile
// can bind it.
//
// The web/ frontend is copied into webassets/ by the Android build
// script (android/build.sh) before binding, because go:embed cannot
// reach outside this package's directory. webassets/ is generated —
// never edit it by hand.
package mobile

import (
	"embed"
	"io/fs"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"litv/internal/app"
)

//go:embed webassets
var webFS embed.FS

var (
	mu  sync.Mutex
	url string
)

// Start boots the backend with its config rooted at dataDir (the
// Android app-private files dir) and returns the loopback URL to
// load. Idempotent: later calls return the same URL.
func Start(dataDir string) (string, error) {
	mu.Lock()
	defer mu.Unlock()
	if url != "" {
		return url, nil
	}
	if err := os.Setenv("LITV_CONFIG_DIR", dataDir); err != nil {
		return "", err
	}
	store, err := app.OpenStore()
	if err != nil {
		return "", err
	}
	assets, err := fs.Sub(webFS, "webassets")
	if err != nil {
		return "", err
	}
	srv := app.NewServer(store, assets)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = httpSrv.Serve(ln) }()
	url = "http://" + ln.Addr().String()
	return url, nil
}
