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

var Version = "0.14.0"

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
	// DatabaseURL: postgres://… to use PostgreSQL; empty = SQLite in DataDir
	DatabaseURL string
	// NoLocalOllama: manager-only install (separate VPS); the local device starts disabled
	NoLocalOllama bool
	// Edge: this process is a direct entry on a remote device, managed by another panel
	Edge bool
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return def
}

// loadEnvFile lets CLI commands run by hand (sudo ollamadeck reset-password …) see the
// same settings as the service, e.g. the PostgreSQL connection string.
func loadEnvFile() {
	if _, set := os.LookupEnv("OLLAMADECK_DATA"); set {
		return // started by systemd / ollamadeck-start / edge with its own environment
	}
	b, err := os.ReadFile(env("OLLAMADECK_ENV_FILE", "/etc/ollamadeck/ollamadeck.env"))
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if _, set := os.LookupEnv(k); !set {
			os.Setenv(k, strings.Trim(v, `"'`))
		}
	}
}

func loadConfig() *Config {
	loadEnvFile()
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
	c.DatabaseURL = strings.TrimSpace(env("OLLAMADECK_DATABASE_URL", ""))
	c.NoLocalOllama = env("OLLAMADECK_LOCAL_OLLAMA", "1") == "0"
	c.Edge = env("OLLAMADECK_EDGE", "") == "1"
	return c
}

func usage() {
	fmt.Println(`OllamaDeck ` + Version + `

用法:
  ollamadeck serve                         启动面板与网关（systemd 默认）
  ollamadeck reset-password <用户名> <新密码>  重置面板用户密码
  ollamadeck reset-acl                     清空全局 IP 规则（被自己锁在外面时用）
  ollamadeck reset-sites                   关闭后台与用户端的域名分离（打不开后台时用）
  ollamadeck setup-code                    显示首次初始化码
  ollamadeck reset-totp <用户名>             解除用户的谷歌验证器绑定（手机丢失时用）
  ollamadeck migrate-to-postgres <URL>      把 SQLite 数据复制到 PostgreSQL（目标库需为空）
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
	case "reset-sites":
		app := mustOpenApp(cfg)
		var sc SiteConfig
		app.getSettingJSON("sites", &sc)
		sc.Off = true
		if err := app.setSettingJSON("sites", sc); err != nil {
			log.Fatal(err)
		}
		fmt.Println("已关闭后台与用户端的域名分离，所有域名恢复为都能打开（几秒后生效）。域名设置保留，可在「外网访问」里重新开启")
	case "reset-totp":
		if len(os.Args) != 3 {
			usage()
			os.Exit(1)
		}
		app := mustOpenApp(cfg)
		res, err := app.db.Exec(`UPDATE users SET totp_enabled=0, totp_secret_enc='', totp_last=0 WHERE username=?`, os.Args[2])
		if err != nil {
			log.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			log.Fatal("用户不存在")
		}
		fmt.Println("已解除谷歌验证器绑定，用户下次创建或查看密钥时需要重新绑定")
	case "migrate-to-postgres":
		if len(os.Args) != 3 {
			usage()
			os.Exit(1)
		}
		src, err := openDB("", filepath.Join(cfg.DataDir, "data.db"))
		if err != nil {
			log.Fatal(err)
		}
		if err := src.migrate(); err != nil {
			log.Fatal(err)
		}
		dst, err := openDB(os.Args[2], "")
		if err != nil {
			log.Fatal(err)
		}
		if err := dst.migrate(); err != nil {
			log.Fatal(err)
		}
		counts, err := copyAll(src, dst)
		if err != nil {
			log.Fatal("迁移失败: ", err)
		}
		for t, n := range counts {
			fmt.Printf("  %-14s %d 行\n", t, n)
		}
		fmt.Println("迁移完成。原 SQLite 文件保留在", filepath.Join(cfg.DataDir, "data.db"))
	case "edge-sync": // run by the manager over SSH on a direct-entry device
		app := mustOpenApp(cfg)
		if err := edgeImport(app, os.Stdin); err != nil {
			log.Fatal("同步失败: ", err)
		}
		fmt.Println("synced")
	case "edge-export":
		app := mustOpenApp(cfg)
		var after int64
		if len(os.Args) > 2 {
			fmt.Sscan(os.Args[2], &after)
		}
		if err := edgeExport(app, after, os.Stdout); err != nil {
			log.Fatal(err)
		}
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
	if cfg.Edge {
		// the edge never shows a setup screen: users come from the manager
	} else if err := app.ensureSetupCode(); err != nil {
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
	go app.devices.loop(ctx)
	if cfg.Edge {
		go app.edgeWatch(ctx)
	} else {
		go app.benchLoop(ctx)
		go app.edgeLoop(ctx)
		go app.vastLoop(ctx)
		go app.guardLoop(ctx)
		go app.backupLoop(ctx)
		go app.payLoop(ctx)
		go app.updateLoop(ctx)
		go app.tgWatch(ctx)
	}
	if cfg.ManageOllama {
		app.ollamaProc.startIfInstalled()
	}
	app.startAliases()
	if !cfg.Edge {
		app.direct.apply()
	}
	app.tunnel.startIfConfigured()
	app.quick.startConfigured()

	<-ctx.Done()
	log.Println("shutting down")
	app.tunnel.stop()
	app.direct.stop()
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
