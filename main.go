// OllamaDeck - a web panel for managing Ollama on a single Linux server.
// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var Version = "0.3.0"

type Config struct {
	PanelAddr   string // panel web UI + management API
	TunnelAddr  string // gateway entry used by cloudflared (trusts CF-Connecting-IP)
	LanAddr     string // gateway entry for direct LAN access ("" = disabled)
	OllamaURL   string
	DataDir     string
	Cloudflared string
	SelfBin     string // path used for "sudo <bin> helper ..."
	// ManageOllama: no systemd (Docker / Vast.ai): the panel runs "ollama serve" itself
	ManageOllama bool
	// QuickTunnel: on first start, open a temporary trycloudflare.com URL for the panel
	QuickTunnel bool
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return def
}

func loadConfig() *Config {
	self, _ := os.Executable()
	c := &Config{
		PanelAddr:   env("OLLAMADECK_PANEL_ADDR", "0.0.0.0:9090"),
		TunnelAddr:  env("OLLAMADECK_TUNNEL_ADDR", "127.0.0.1:8080"),
		LanAddr:     env("OLLAMADECK_LAN_ADDR", "0.0.0.0:8081"),
		OllamaURL:   strings.TrimRight(env("OLLAMADECK_OLLAMA_URL", "http://127.0.0.1:11434"), "/"),
		DataDir:     env("OLLAMADECK_DATA", "/var/lib/ollamadeck"),
		Cloudflared: env("OLLAMADECK_CLOUDFLARED", "/usr/local/bin/cloudflared"),
		SelfBin:     env("OLLAMADECK_BIN", self),
	}
	c.ManageOllama = env("OLLAMADECK_MANAGE_OLLAMA", "") == "1"
	c.QuickTunnel = env("OLLAMADECK_QUICK_TUNNEL", "") == "1"
	return c
}

func usage() {
	fmt.Println(`OllamaDeck ` + Version + `

用法:
  ollamadeck serve                         启动面板与网关（systemd 默认）
  ollamadeck reset-password <用户名> <新密码>  重置面板用户密码
  ollamadeck reset-acl                     清空全局 IP 规则（被自己锁在外面时用）
  ollamadeck setup-code                    显示首次初始化码
  ollamadeck helper <动作> ...              root 辅助动作（由面板通过 sudo 调用）
  ollamadeck version`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	cfg := loadConfig()
	switch os.Args[1] {
	case "serve":
		serve(cfg)
	case "helper":
		os.Exit(runHelper(os.Args[2:]))
	case "version", "-v", "--version":
		fmt.Println(Version)
	case "reset-password":
		if len(os.Args) != 4 {
			usage()
			os.Exit(1)
		}
		app := mustOpenApp(cfg)
		if err := app.setPassword(os.Args[2], os.Args[3]); err != nil {
			log.Fatal(err)
		}
		fmt.Println("密码已重置")
	case "reset-acl":
		app := mustOpenApp(cfg)
		n, err := app.resetGlobalRules()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("已删除 %d 条全局 IP 规则（重启服务或等待几秒后生效）\n", n)
	case "setup-code":
		b, err := os.ReadFile(filepath.Join(cfg.DataDir, "setup-code"))
		if err != nil {
			fmt.Println("没有待使用的初始化码（可能已经完成初始化）")
			return
		}
		fmt.Println(strings.TrimSpace(string(b)))
	default:
		usage()
		os.Exit(1)
	}
}

func mustOpenApp(cfg *Config) *App {
	app, err := NewApp(cfg)
	if err != nil {
		log.Fatalf("初始化失败: %v", err)
	}
	return app
}

func serve(cfg *Config) {
	app := mustOpenApp(cfg)
	if err := app.ensureSetupCode(); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	servers := []*http.Server{
		{Addr: cfg.PanelAddr, Handler: app.panelHandler(), ReadHeaderTimeout: 15 * time.Second},
		{Addr: cfg.TunnelAddr, Handler: app.gatewayHandler(EntryTunnel), ReadHeaderTimeout: 15 * time.Second},
	}
	if cfg.LanAddr != "" {
		servers = append(servers, &http.Server{Addr: cfg.LanAddr, Handler: app.gatewayHandler(EntryLAN), ReadHeaderTimeout: 15 * time.Second})
	}
	for _, s := range servers {
		s := s
		go func() {
			log.Printf("listening on %s", s.Addr)
			if err := s.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Fatalf("listen %s: %v", s.Addr, err)
			}
		}()
	}
	go app.backgroundLoop(ctx)
	go app.metrics.run(ctx)
	if cfg.ManageOllama {
		app.ollamaProc.startIfInstalled()
	}
	app.tunnel.startIfConfigured()
	app.quick.startConfigured()

	<-ctx.Done()
	log.Println("shutting down")
	app.tunnel.stop()
	app.quick.stopAll()
	if cfg.ManageOllama {
		app.ollamaProc.stop()
	}
	sctx, c2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer c2()
	for _, s := range servers {
		_ = s.Shutdown(sctx)
	}
	app.db.Close()
}
