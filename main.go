// LiteV — a lightweight, single-process video aggregation client.
//
// One process only: an in-process HTTP server on 127.0.0.1 plus a WebView2
// window pointed at it. No child processes, no tray, no autostart; closing
// the window exits the process and releases the port.
package main

import (
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"litv/internal/app"
)

//go:embed web
var webFS embed.FS

func main() {
	log.SetPrefix("[litv] ")

	store, err := app.OpenStore()
	if err != nil {
		log.Fatalf("打开配置失败: %v", err)
	}

	assets, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("前端资源加载失败: %v", err)
	}
	srv := app.NewServer(store, assets)

	// Pick a free port on loopback (LITV_ADDR overrides, used by tests).
	addr := os.Getenv("LITV_ADDR")
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("监听失败: %v", err)
	}
	url := "http://" + ln.Addr().String()

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("HTTP 服务退出: %v", err)
		}
	}()
	fmt.Println("喵看 已启动:", url)

	// Blocks until the window closes (Windows) or the process is
	// signalled (headless platforms). Returning from main exits the
	// process, which closes the listener and frees the port.
	runApp(url)
}
