//go:build !windows

package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"
)

// runApp on non-Windows platforms runs headless (used for development and
// smoke tests): serve until SIGINT/SIGTERM.
func runApp(url string) {
	log.Printf("headless 模式，服务地址 %s（Ctrl+C 退出）", url)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	<-ch
}
