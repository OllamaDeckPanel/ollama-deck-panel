// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed all:web/dist
var webFS embed.FS

type User struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	Disabled  bool   `json:"disabled"`
	Created   int64  `json:"created_at"`
	LastLogin *int64 `json:"last_login_at"`
	// preset prompt appended to every model call this user makes (panel chat and all of their API keys)
	SystemPrompt string `json:"system_prompt"`
	// models this user may use; empty = all
	AllowedModels []string `json:"allowed_models"`
	TOTPEnabled   bool     `json:"totp_enabled"`
}

func parseModelList(s string) []string {
	out := []string{}
	json.Unmarshal([]byte(s), &out)
	if out == nil {
		out = []string{}
	}
	return out
}

func (u *User) isAdmin() bool { return u != nil && u.Role == "admin" }

type ctxKey int

const userKey ctxKey = 1

func currentUser(r *http.Request) *User {
	u, _ := r.Context().Value(userKey).(*User)
	return u
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	return readJSONLimit(r, v, 1<<20)
}

func readJSONLimit(r *http.Request, v any, limit int64) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	if err := dec.Decode(v); err != nil {
		return errors.New("请求格式错误")
	}
	return nil
}

func panelIP(r *http.Request) string {
	remote, _ := parseIP(r.RemoteAddr)
	if trustCFHeader(r, remote) {
		if h := r.Header.Get("CF-Connecting-IP"); h != "" {
			if ip, ok := parseIP(h); ok {
				return ip.String()
			}
		}
	}
	return remote.String()
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" || r.Header.Get("CF-Visitor") != ""
}

type failInfo struct {
	mu    sync.Mutex
	count int
	last  time.Time
	until time.Time
}

// ---------- router ----------

func (a *App) panelHandler() http.Handler {
	mux := http.NewServeMux()
	api := func(pattern string, role string, h func(w http.ResponseWriter, r *http.Request)) {
		hh := a.withAuth(role, h)
		if role == "admin" {
			hh = adminOnly(hh)
		}
		mux.HandleFunc(pattern, hh)
	}
	// public
	mux.HandleFunc("GET /panel/api/setup/status", a.hSetupStatus)
	mux.HandleFunc("POST /panel/api/setup", adminOnly(a.csrf(a.hSetup)))
	mux.HandleFunc("POST /panel/api/auth/login", a.csrf(a.hLogin))
	mux.HandleFunc("POST /panel/api/auth/logout", a.csrf(a.hLogout))
	// any logged-in user
	api("GET /panel/api/auth/me", "user", a.hMe)
	api("GET /panel/api/home", "user", a.hMyHome)
	api("GET /panel/api/products", "user", a.hProducts)
	api("POST /panel/api/products", "admin", a.hProductSave)
	api("PUT /panel/api/products/{id}", "admin", a.hProductSave)
	api("DELETE /panel/api/products/{id}", "admin", a.hProductDelete)
	api("POST /panel/api/products/enforce", "admin", a.hPlansEnforce)
	api("GET /panel/api/plans", "admin", a.hPlans)
	api("POST /panel/api/plans", "admin", a.hPlanGrant)
	api("PUT /panel/api/plans/{id}", "admin", a.hPlanUpdate)
	api("GET /panel/api/version", "user", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"version": Version}) })
	api("PUT /panel/api/brand", "admin", a.hBrandSave)
	api("POST /panel/api/auth/password", "user", a.hChangePassword)
	api("GET /panel/api/overview", "user", a.hOverview)
	api("GET /panel/api/models", "user", a.hModels)
	api("GET /panel/api/models/all", "user", a.hModelsAll)
	api("GET /panel/api/keys", "user", a.hListKeys)
	api("POST /panel/api/keys", "user", a.hCreateKey)
	api("PUT /panel/api/keys/{id}", "user", a.hUpdateKey)
	api("POST /panel/api/keys/{id}/revoke", "user", a.hRevokeKey)
	api("DELETE /panel/api/keys/{id}", "user", a.hDeleteKey)
	api("POST /panel/api/keys/{id}/reveal", "user", a.hRevealKey)
	api("GET /panel/api/auth/totp", "user", a.hTOTPStatus)
	api("POST /panel/api/auth/totp/setup", "user", a.hTOTPSetup)
	api("POST /panel/api/auth/totp/enable", "user", a.hTOTPEnable)
	api("POST /panel/api/auth/totp/verify", "user", a.hTOTPVerify)
	api("GET /panel/api/usage", "user", a.hUsage)
	api("GET /panel/api/logs/requests", "user", a.hRequestLogs)
	api("POST /panel/api/playground", "user", a.hPlayground)
	api("POST /panel/api/playground/embed", "user", a.hEmbedTest)
	api("GET /panel/api/auth/myip", "user", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"ip": panelIP(r)})
	})
	// admin
	api("GET /panel/api/system", "admin", a.hSystem)
	api("GET /panel/api/devices", "admin", a.hListDevices)
	api("POST /panel/api/devices", "admin", a.hCreateDevice)
	api("PUT /panel/api/devices/{id}", "admin", a.hUpdateDevice)
	api("DELETE /panel/api/devices/{id}", "admin", a.hDeleteDevice)
	api("POST /panel/api/devices/{id}/action", "admin", a.hDeviceAction)
	api("POST /panel/api/devices/{id}/edge", "admin", a.hDeviceEdge)
	api("GET /panel/api/admin/sites", "admin", a.hSitesGet)
	api("PUT /panel/api/admin/sites", "admin", a.hSitesSave)
	api("POST /panel/api/admin/sites/test", "admin", a.hSitesTest)
	a.sysRoutes(api)
	a.libRoutes(api)
	a.modelRouteRoutes(api)
	a.tgRoutes(api)
	a.updateRoutes(api)
	api("POST /panel/api/models/upload-chunk", "admin", a.hUploadChunk)
	api("GET /panel/api/endpoints", "user", a.hEndpoints)
	api("GET /panel/api/vast", "admin", a.hVastGet)
	api("PUT /panel/api/vast", "admin", a.hVastSave)
	api("POST /panel/api/vast/search", "admin", a.hVastSearch)
	api("POST /panel/api/vast/rent", "admin", a.hVastRent)
	api("GET /panel/api/vast/rentals", "admin", a.hVastRentals)
	api("POST /panel/api/vast/rentals/{id}/action", "admin", a.hVastAction)
	api("GET /panel/api/groups", "user", a.hListGroups)
	api("POST /panel/api/groups", "admin", a.hSaveGroup)
	api("DELETE /panel/api/groups/{id}", "admin", a.hDeleteGroup)
	api("GET /panel/api/bench", "admin", a.hBenchSettings)
	api("PUT /panel/api/bench", "admin", a.hSaveBenchSettings)
	api("POST /panel/api/bench/run", "admin", a.hRunBench)
	api("GET /panel/api/bench/results", "admin", a.hBenchResults)
	api("DELETE /panel/api/bench/results", "admin", a.hClearBench)
	api("PUT /panel/api/model-meta", "admin", a.hSaveModelMeta)
	api("POST /panel/api/models/pull-url", "admin", a.hPullURL)
	api("GET /panel/api/prefs", "user", a.hGetPrefs)
	api("GET /panel/api/chat/conversations", "user", a.hListConversations)
	api("GET /panel/api/chat/conversations/{id}", "user", a.hGetConversation)
	api("POST /panel/api/chat/conversations", "user", a.hSaveConversation)
	api("PUT /panel/api/chat/conversations/{id}", "user", a.hSaveConversation)
	api("DELETE /panel/api/chat/conversations/{id}", "user", a.hDeleteConversation)
	api("GET /panel/api/chat/profile", "user", a.hGetProfile)
	api("PUT /panel/api/chat/profile", "user", a.hSaveProfile)
	api("POST /panel/api/chat/memories", "user", a.hAddMemory)
	api("DELETE /panel/api/chat/memories/{id}", "user", a.hDeleteMemory)
	api("PUT /panel/api/prefs", "user", a.hSavePrefs)
	api("GET /panel/api/metrics", "admin", a.hMetrics)
	api("GET /panel/api/ollama/status", "admin", a.hOllamaStatus)
	api("POST /panel/api/ollama/install", "admin", a.hOllamaInstall)
	api("POST /panel/api/ollama/service", "admin", a.hOllamaService)
	api("GET /panel/api/ollama/config", "admin", a.hOllamaConfig)
	api("PUT /panel/api/ollama/config", "admin", a.hOllamaConfigSave)
	api("GET /panel/api/ollama/logs", "admin", a.hOllamaLogs)
	api("GET /panel/api/ollama/latest", "admin", a.hOllamaLatest)
	api("POST /panel/api/models/show", "admin", a.hModelShow)
	api("POST /panel/api/models/pull", "admin", a.hModelPull)
	api("POST /panel/api/models/pull-cli", "admin", a.hModelPullCLI)
	api("POST /panel/api/models/delete", "admin", a.hModelDelete)
	api("POST /panel/api/models/copy", "admin", a.hModelCopy)
	api("POST /panel/api/models/unload", "admin", a.hModelUnload)
	api("POST /panel/api/models/load", "admin", a.hModelLoad)
	api("POST /panel/api/models/create", "admin", a.hModelCreate)
	api("POST /panel/api/models/import-gguf", "admin", a.hImportGGUF)
	api("GET /panel/api/catalog", "admin", a.hCatalog)
	api("GET /panel/api/ollama/disk-models", "admin", a.hDiskModels)
	api("POST /panel/api/ollama/import-models", "admin", a.hImportDiskModels)
	api("GET /panel/api/ollama/account", "admin", a.hOllamaAccount)
	api("POST /panel/api/ollama/signout", "admin", a.hOllamaSignout)
	api("POST /panel/api/tasks/clear", "admin", a.hTasksClear)
	api("DELETE /panel/api/logs/requests", "admin", a.hClearRequestLogs)
	api("DELETE /panel/api/logs/audit", "admin", a.hClearAuditLogs)
	api("DELETE /panel/api/usage", "admin", a.hClearUsage)
	api("GET /panel/api/tasks", "admin", a.hTasks)
	api("POST /panel/api/tasks/{id}/cancel", "admin", a.hTaskCancel)
	api("GET /panel/api/users", "admin", a.hListUsers)
	api("POST /panel/api/users", "admin", a.hCreateUser)
	api("PUT /panel/api/users/{id}", "admin", a.hUpdateUser)
	api("DELETE /panel/api/users/{id}", "admin", a.hDeleteUser)
	api("GET /panel/api/ip-rules", "admin", a.hListRules)
	api("POST /panel/api/ip-rules", "admin", a.hCreateRule)
	api("DELETE /panel/api/ip-rules/{id}", "admin", a.hDeleteRule)
	api("POST /panel/api/ip-rules/test", "admin", a.hTestRule)
	api("GET /panel/api/settings", "admin", a.hGetSettings)
	api("PUT /panel/api/settings", "admin", a.hSaveSettings)
	api("GET /panel/api/logs/audit", "admin", a.hAuditLogs)
	api("GET /panel/api/tunnel", "admin", a.hTunnelStatus)
	api("POST /panel/api/tunnel/cf/zones", "admin", a.hTunnelZones)
	api("POST /panel/api/tunnel/cf/setup", "admin", a.hTunnelSetup)
	api("POST /panel/api/tunnel/manual", "admin", a.hTunnelManual)
	api("POST /panel/api/tunnel/restart", "admin", a.hTunnelRestart)
	api("POST /panel/api/tunnel/quick", "admin", a.hQuickTunnel)
	api("POST /panel/api/tunnel/panel-host", "admin", a.hTunnelPanelHost)
	api("POST /panel/api/tunnel/test-panel", "admin", a.hTunnelTestPanel)
	api("GET /panel/api/tunnel/saved-zones", "admin", a.hTunnelSavedZones)
	api("POST /panel/api/tunnel/test", "admin", a.hTunnelTest)
	api("POST /panel/api/tunnel/cf-allow", "admin", a.hTunnelCFAllow)
	api("GET /panel/api/tunnel/diagnose", "admin", a.hTunnelDiagnose)
	api("POST /panel/api/devices/{id}/ssh-harden/prepare", "admin", a.hSSHHardenPrepare)
	api("POST /panel/api/devices/{id}/ssh-harden/apply", "admin", a.hSSHHardenApply)
	api("GET /panel/api/backup", "admin", a.hBackupGet)
	api("PUT /panel/api/backup", "admin", a.hBackupSave)
	api("POST /panel/api/backup/run", "admin", a.hBackupRun)
	api("GET /panel/api/backup/remote", "admin", a.hBackupList)
	api("GET /panel/api/backup/download", "admin", a.hBackupDownload)
	api("POST /panel/api/backup/restore", "admin", a.hBackupRestore)
	api("POST /panel/api/backup/export", "admin", a.hBackupExport)
	api("POST /panel/api/devices/{id}/terminal", "admin", a.hTermTicket)
	api("GET /panel/api/terminal/ws", "admin", a.hTermWS)
	api("GET /panel/api/terminal/logs", "admin", a.hTermLogs)
	api("GET /panel/api/terminal/logs/{name}", "admin", a.hTermLog)
	api("GET /panel/api/domains", "admin", a.hDomains)
	api("POST /panel/api/domains", "admin", a.hDomainAdd)
	api("PUT /panel/api/domains/{id}", "admin", a.hDomainUpdate)
	api("DELETE /panel/api/domains/{id}", "admin", a.hDomainDelete)
	api("POST /panel/api/domains/{id}/test", "admin", a.hDomainTest)
	api("POST /panel/api/domains/settings", "admin", a.hDomainSettings)
	api("GET /panel/api/domains/check", "admin", a.hDomainCheck)
	api("POST /panel/api/tunnel/repair", "admin", a.hTunnelRepair)
	api("DELETE /panel/api/tunnel/aliases", "admin", a.hTunnelAliasClear)
	api("DELETE /panel/api/tunnel", "admin", a.hTunnelRemove)
	a.portalRoutes(mux, api)

	mux.HandleFunc("/panel/api/", func(w http.ResponseWriter, r *http.Request) { writeErr(w, 404, "接口不存在") })

	mux.HandleFunc("/favicon.ico", a.hFavicon)

	// static SPA
	sub, _ := fs.Sub(webFS, "web/dist")
	files := http.FileServer(http.FS(sub))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if strings.HasPrefix(path.Clean("/"+p), "/assets/admin") && siteOf(r) == siteUser {
			http.NotFound(w, r) // code of the management pages
			return
		}
		if p != "" {
			if _, err := fs.Stat(sub, p); err == nil {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		b, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "前端未打包", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(a.brandIndex(b))
	})
	return securityHeaders(a.siteGate(mux))
}

// panelCSP: scripts only from the panel itself; pages may post to payment gateways (https) but
// not be framed. Pictures come from the panel, uploads and data URLs, never from other sites.
const panelCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' data: blob:; " +
	"font-src 'self' data:; connect-src 'self' ws: wss:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self' https:"

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", panelCSP)
		h.ServeHTTP(w, r)
	})
}

// csrf: state-changing requests must carry a custom header (blocked cross-site without CORS).
func (a *App) csrf(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Header.Get("X-OllamaDeck") != "1" {
			writeErr(w, 403, "缺少 CSRF 头")
			return
		}
		h(w, r)
	}
}

const sessionCookie = "odk_session"

func (a *App) sessionUser(r *http.Request) *User {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	var u User
	var ll *int64
	var models string
	err = a.db.QueryRow(`SELECT u.id,u.username,u.role,u.disabled,u.created_at,u.last_login_at,u.system_prompt,u.allowed_models,u.totp_enabled FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=? AND s.expires_at>?`,
		sha256hex(c.Value), time.Now().Unix()).Scan(&u.ID, &u.Username, &u.Role, &u.Disabled, &u.Created, &ll, &u.SystemPrompt, &models, &u.TOTPEnabled)
	if err != nil || u.Disabled || !siteOf(r).allows(u.Role) {
		return nil
	}
	u.AllowedModels = parseModelList(models)
	u.LastLogin = ll
	return &u
}

func (a *App) withAuth(role string, h http.HandlerFunc) http.HandlerFunc {
	return a.csrf(func(w http.ResponseWriter, r *http.Request) {
		u := a.sessionUser(r)
		if u == nil {
			writeErr(w, 401, "未登录")
			return
		}
		if role == "admin" && !u.isAdmin() {
			writeErr(w, 403, "需要管理员权限")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
	})
}

func (a *App) newSession(w http.ResponseWriter, r *http.Request, uid int64) {
	tok := randString(48)
	exp := time.Now().Add(7 * 24 * time.Hour)
	a.db.Exec(`INSERT INTO sessions(token_hash,user_id,ip,expires_at) VALUES(?,?,?,?)`, sha256hex(tok), uid, panelIP(r), exp.Unix())
	a.db.Exec(`UPDATE users SET last_login_at=? WHERE id=?`, time.Now().Unix(), uid)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r), Expires: exp})
}

// ---------- auth handlers ----------

func (a *App) hSetupStatus(w http.ResponseWriter, r *http.Request) {
	// no version number here: the login page is public and should not tell scanners what is running
	k := siteOf(r)
	out := map[string]any{"needs_setup": a.userCount() == 0 && k != siteUser, "brand": a.brand(), "site": k.String()}
	if k == siteAdmin { // never the other way round: the customer domain does not reveal the admin domain
		out["user_url"] = a.customerBase()
	}
	writeJSON(w, 200, out)
}

type Brand struct {
	Name   string `json:"name"`
	Slogan string `json:"slogan"`
	Logo   string `json:"logo"`   // data: URL, empty = default
	Notice string `json:"notice"` // free text under the login form, e.g. "暂未开放，敬请期待"
}

func (a *App) brand() Brand {
	b := Brand{Name: "OllamaDeck"}
	a.getSettingJSON("brand", &b)
	if strings.TrimSpace(b.Name) == "" {
		b.Name = "OllamaDeck"
	}
	return b
}

func (a *App) hBrandSave(w http.ResponseWriter, r *http.Request) {
	var in Brand
	if err := readJSONLimit(r, &in, 600<<10); err != nil {
		writeErr(w, 400, "请求太大或格式错误（Logo 请小于 300 KB）")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Slogan = strings.TrimSpace(in.Slogan)
	in.Notice = strings.TrimSpace(in.Notice)
	if len([]rune(in.Name)) > 40 || len([]rune(in.Slogan)) > 200 || len([]rune(in.Notice)) > 200 {
		writeErr(w, 400, "名称最多 40 字，广告语和底部文字各最多 200 字")
		return
	}
	if in.Logo != "" {
		ok := false
		for _, p := range []string{"data:image/png;base64,", "data:image/jpeg;base64,", "data:image/webp;base64,", "data:image/svg+xml;base64,", "data:image/gif;base64,"} {
			if strings.HasPrefix(in.Logo, p) {
				ok = true
			}
		}
		if !ok || len(in.Logo) > 400<<10 {
			writeErr(w, 400, "Logo 只支持 PNG / JPG / WebP / SVG / GIF，且小于 300 KB")
			return
		}
	}
	a.setSettingJSON("brand", in)
	a.audit(currentUser(r), panelIP(r), "brand_update", in.Name, map[string]string{"slogan": in.Slogan})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hSetup(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code, Username, Password string }
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if a.userCount() > 0 {
		writeErr(w, 400, "已经初始化过了")
		return
	}
	if a.loginBlocked(panelIP(r)) {
		writeErr(w, 429, "失败次数过多，请稍后再试")
		return
	}
	if !a.checkSetupCode(in.Code) {
		a.recordLoginFail(panelIP(r))
		writeErr(w, 403, "初始化码错误（在服务器上运行 sudo ollamadeck setup-code 查看）")
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Username == "" || len(in.Password) < 8 {
		writeErr(w, 400, "用户名不能为空，密码至少 8 位")
		return
	}
	id, err := a.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES(?,?,'admin',?)`, in.Username, hashPassword(in.Password), time.Now().Unix())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	os.Remove(a.setupCodePath())
	a.newSession(w, r, id)
	a.audit(&User{ID: id, Username: in.Username}, panelIP(r), "setup", in.Username, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) loginBlocked(ip string) bool { return a.attemptsBlocked(ip) }

func (a *App) recordLoginFail(ip string) { a.recordFail(ip, maxFailsIP) }

func (a *App) hLogin(w http.ResponseWriter, r *http.Request) {
	ip := panelIP(r)
	if a.loginBlocked(ip) {
		writeErr(w, 429, "失败次数过多，请稍后再试")
		return
	}
	var in struct{ Username, Password string }
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var id int64
	var hash, role string
	var disabled bool
	// customers sign in with their email; it is also their username unless they came from OAuth
	err := a.db.QueryRow(`SELECT id,password_hash,disabled,role FROM users WHERE username=? OR (email<>'' AND email=?) ORDER BY CASE WHEN username=? THEN 0 ELSE 1 END LIMIT 1`,
		strings.TrimSpace(in.Username), normEmail(in.Username), strings.TrimSpace(in.Username)).Scan(&id, &hash, &disabled, &role)
	acct := accountFailKey(in.Username)
	if a.attemptsBlocked(acct) && !(err == nil && a.knownLoginIP(id, ip)) {
		writeErr(w, 429, "失败次数过多，请稍后再试")
		return
	}
	passOK := checkPasswordOrDummy(err == nil, hash, in.Password) && !disabled
	site := siteOf(r)
	// an admin account on the customer domain gets the answer of a wrong password: the public
	// site must not help anyone guess admin passwords. The audit log tells the owner why.
	if !passOK || (site == siteUser && role == "admin") {
		a.recordLoginFail(ip)
		a.recordFail(acct, maxFailsAccount)
		var why any
		if passOK {
			why = "管理员账号不能从用户端域名登录"
		}
		a.audit(nil, ip, "login_failed", clip(in.Username, 200), why)
		writeErr(w, 401, "用户名或密码错误")
		return
	}
	a.clearFails(ip)
	a.clearFails(acct)
	if !site.allows(role) {
		writeJSON(w, 403, map[string]any{"error": "这里只允许管理员登录，请到用户端登录", "code": "use_user_site", "user_url": a.customerBase()})
		return
	}
	a.newSession(w, r, id)
	a.audit(&User{ID: id, Username: in.Username}, ip, "login", in.Username, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, sha256hex(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, currentUser(r))
}

func (a *App) hChangePassword(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct{ Old, New string }
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var hash string
	a.db.QueryRow(`SELECT password_hash FROM users WHERE id=?`, u.ID).Scan(&hash)
	pwKey := "pw:" + strconv.FormatInt(u.ID, 10)
	if a.attemptsBlocked(pwKey) {
		writeErr(w, 429, "失败次数过多，请稍后再试")
		return
	}
	if !checkPassword(hash, in.Old) {
		a.recordFail(pwKey, maxFailsIP)
		writeErr(w, 400, "原密码错误")
		return
	}
	if err := a.setPassword(u.Username, in.New); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	a.newSession(w, r, u.ID)
	a.audit(u, panelIP(r), "change_password", u.Username, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- overview / system ----------

type Endpoints struct {
	TunnelURL     string   `json:"tunnel_url"`
	LANURLs       []string `json:"lan_urls"`
	LANEnabled    bool     `json:"lan_enabled"`
	QuickAPIURL   string   `json:"quick_api_url"`
	QuickPanelURL string   `json:"quick_panel_url"`
	PanelURL      string   `json:"panel_url"`
}

func (a *App) endpoints() Endpoints {
	e := Endpoints{LANURLs: []string{}}
	if c, ok := a.tunnel.config(); ok && c.Hostname != "" {
		e.TunnelURL = "https://" + c.Hostname
		if c.PanelHostname != "" {
			e.PanelURL = "https://" + c.PanelHostname
		}
	}
	qs := a.quick.status()
	e.QuickAPIURL, e.QuickPanelURL = qs["api"].URL, qs["panel"].URL
	if a.cfg.LanAddr != "" {
		e.LANEnabled = true
		port := a.cfg.LanAddr[strings.LastIndex(a.cfg.LanAddr, ":")+1:]
		host := a.cfg.LanAddr[:strings.LastIndex(a.cfg.LanAddr, ":")]
		if host == "0.0.0.0" || host == "" {
			for _, ip := range lanIPs() {
				e.LANURLs = append(e.LANURLs, "http://"+ip+":"+port)
			}
		} else {
			e.LANURLs = append(e.LANURLs, "http://"+a.cfg.LanAddr)
		}
	}
	return e
}

// endpointsFor leaves the panel's own addresses out for customers.
func (a *App) endpointsFor(r *http.Request) Endpoints {
	e := a.endpoints()
	if siteOf(r) == siteUser {
		e.PanelURL, e.QuickPanelURL = "", ""
	}
	return e
}

func (a *App) hOverview(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	out := map[string]any{"endpoints": a.endpointsFor(r), "version": Version, "container_mode": a.cfg.ManageOllama}
	if u.isAdmin() {
		out["system"] = a.systemInfo()
		out["ollama"] = a.ollamaStatus(r.Context())
		var ps json.RawMessage
		if raw, err := a.ollama.raw(r.Context(), "GET", "/api/ps", nil); err == nil {
			ps = raw
		}
		out["running"] = ps
		ts := a.tunnel.status(r.Context())
		ts.Logs = nil
		out["tunnel"] = ts
	}
	var today struct{ Req, P, C int64 }
	q := `SELECT COALESCE(SUM(requests),0),COALESCE(SUM(prompt_tokens),0),COALESCE(SUM(completion_tokens),0) FROM ` + usageUnion + ` WHERE t.date=?`
	args := []any{time.Now().Format("2006-01-02")}
	if !u.isAdmin() {
		q += ` AND t.uid=?`
		args = append(args, u.ID)
	}
	a.db.QueryRow(q, args...).Scan(&today.Req, &today.P, &today.C)
	out["today"] = map[string]int64{"requests": today.Req, "prompt_tokens": today.P, "completion_tokens": today.C}
	var nk int64
	if u.isAdmin() {
		a.db.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE revoked_at IS NULL`).Scan(&nk)
	} else {
		a.db.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE revoked_at IS NULL AND user_id=?`, u.ID).Scan(&nk)
	}
	out["key_count"] = nk
	devs, _ := a.devices.list()
	online, total := 0, 0
	for _, d := range devs {
		if d.Enabled {
			total++
			if a.devices.getStatus(d.ID).Online {
				online++
			}
		}
	}
	out["devices"] = map[string]int{"online": online, "total": total}
	out["database"] = a.db.Kind()
	writeJSON(w, 200, out)
}

func (a *App) hSystem(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.systemInfo())
}

// ---------- Ollama ----------

func (a *App) hOllamaStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.ollamaStatus(r.Context()))
}

func (a *App) hOllamaLatest(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/repos/ollama/ollama/releases?per_page=10", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := shortHTTP.Do(req)
	if err != nil {
		writeErr(w, 502, "获取版本列表失败: "+err.Error())
		return
	}
	defer resp.Body.Close()
	var rels []struct {
		Tag        string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
		Published  string `json:"published_at"`
	}
	json.NewDecoder(resp.Body).Decode(&rels)
	type V struct {
		Version   string `json:"version"`
		Pre       bool   `json:"prerelease"`
		Published string `json:"published_at"`
	}
	out := []V{}
	for _, rl := range rels {
		out = append(out, V{strings.TrimPrefix(rl.Tag, "v"), rl.Prerelease, rl.Published})
	}
	writeJSON(w, 200, out)
}

func (a *App) hOllamaInstall(w http.ResponseWriter, r *http.Request) {
	var in struct{ Version string }
	readJSON(r, &in)
	args := []string{"install-ollama"}
	if v := strings.TrimPrefix(strings.TrimSpace(in.Version), "v"); v != "" {
		if !reVersion.MatchString(v) {
			writeErr(w, 400, "版本号格式错误，例如 0.13.5")
			return
		}
		args = append(args, "--version", v)
	}
	if p := a.getSetting("http_proxy"); p != "" {
		args = append(args, "--proxy", p)
	}
	title := "安装/升级 Ollama"
	if in.Version != "" {
		title += " " + in.Version
	}
	t := a.tasks.start("install", title, func(ctx context.Context, t *Task) error {
		if a.cfg.ManageOllama {
			a.ollamaProc.stop()
		}
		err := a.sudoHelper(ctx, "", func(l string) {
			a.tasks.update(t, func(t *Task) { t.Log = append(t.Log, l); t.Message = l })
		}, args...)
		if a.cfg.ManageOllama {
			if e := a.ollamaProc.start(); e != nil && err == nil {
				return e
			}
		}
		return err
	})
	a.audit(currentUser(r), panelIP(r), "ollama_install", in.Version, nil)
	writeJSON(w, 202, t)
}

func (a *App) hOllamaService(w http.ResponseWriter, r *http.Request) {
	var in struct{ Action string }
	readJSON(r, &in)
	if in.Action != "start" && in.Action != "stop" && in.Action != "restart" {
		writeErr(w, 400, "未知操作")
		return
	}
	a.audit(currentUser(r), panelIP(r), "ollama_"+in.Action, "", nil)
	if a.cfg.ManageOllama {
		var err error
		switch in.Action {
		case "start":
			err = a.ollamaProc.start()
		case "stop":
			a.ollamaProc.stop()
		case "restart":
			err = a.ollamaProc.restart()
		}
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	out, err := a.sudoHelperOutput(r.Context(), "", "ollama-service", in.Action)
	if err != nil {
		writeErr(w, 500, err.Error()+"\n"+out)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hOllamaConfig(w http.ResponseWriter, r *http.Request) {
	env := map[string]string{}
	a.getSettingJSON("ollama_env", &env)
	keys := []string{}
	for k := range allowedOllamaEnv {
		keys = append(keys, k)
	}
	writeJSON(w, 200, map[string]any{"env": env, "allowed": keys, "managed": a.cfg.ManageOllama})
}

func (a *App) hOllamaConfigSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Env map[string]string `json:"env"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	clean := map[string]string{}
	for k, v := range in.Env {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if !allowedOllamaEnv[k] {
			writeErr(w, 400, "不允许设置: "+k)
			return
		}
		if !reEnvVal.MatchString(v) {
			writeErr(w, 400, k+" 的值包含非法字符")
			return
		}
		clean[k] = v
	}
	if a.cfg.ManageOllama {
		c2, err := validateOllamaEnv(clean)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if d := c2["OLLAMA_MODELS"]; d != "" {
			if err := os.MkdirAll(d, 0o755); err != nil {
				writeErr(w, 400, "创建模型目录失败: "+err.Error())
				return
			}
		}
		a.setSettingJSON("ollama_env", c2)
		a.audit(currentUser(r), panelIP(r), "ollama_config", "", c2)
		if err := a.ollamaProc.restart(); err != nil {
			writeErr(w, 500, "已保存，但重启 Ollama 失败: "+err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	b, _ := json.Marshal(clean)
	out, err := a.sudoHelperOutput(r.Context(), string(b), "ollama-env")
	if err != nil {
		writeErr(w, 500, strings.TrimSpace(out)+" "+err.Error())
		return
	}
	a.setSettingJSON("ollama_env", clean)
	a.audit(currentUser(r), panelIP(r), "ollama_config", "", clean)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hOllamaLogs(w http.ResponseWriter, r *http.Request) {
	if a.cfg.ManageOllama {
		writeJSON(w, 200, map[string]string{"logs": strings.Join(a.ollamaProc.sup.tail(300), "\n")})
		return
	}
	out, err := a.sudoHelperOutput(r.Context(), "", "ollama-logs")
	if err != nil && out == "" {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"logs": out})
}

// ---------- models ----------

func (a *App) hModels(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Device") == "" && r.URL.Query().Get("device") == "" {
		a.hModelsAll(w, r)
		return
	}
	c, _, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var tags struct {
		Models []map[string]any `json:"models"`
	}
	if err := c.do(r.Context(), "GET", "/api/tags", nil, &tags); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	if tags.Models == nil {
		tags.Models = []map[string]any{}
	}
	var ps struct {
		Models []map[string]any `json:"models"`
	}
	c.do(r.Context(), "GET", "/api/ps", nil, &ps)
	if ps.Models == nil {
		ps.Models = []map[string]any{}
	}
	if u := currentUser(r); u != nil && !u.isAdmin() {
		v, routes := a.userViewer(u), a.modelRoutes()
		filter := func(in []map[string]any) []map[string]any {
			out := []map[string]any{}
			for _, m := range in {
				n, _ := m["name"].(string)
				if a.mayUse(v, n, "") && !routes.covers(n, realHide, realBlock) {
					out = append(out, m)
				}
			}
			return out
		}
		tags.Models, ps.Models = filter(tags.Models), filter(ps.Models)
	}
	writeJSON(w, 200, map[string]any{"models": tags.Models, "running": ps.Models})
}

type nameIn struct {
	Name string `json:"name"`
}

func (a *App) hModelShow(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_ = dev
	var in nameIn
	readJSON(r, &in)
	raw, err := c.raw(r.Context(), "POST", "/api/show", map[string]any{"model": in.Name})
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(raw)
}

func validModelName(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && len(s) < 300 && !strings.ContainsAny(s, " \t\n\"'\\")
}

func (a *App) hModelPull(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_ = dev
	var in nameIn
	readJSON(r, &in)
	name, err := normalizePullName(in.Name)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if a.pullBlocked(w, r, dev, name) {
		return
	}
	t := a.startPull(c, dev, name)
	a.audit(currentUser(r), panelIP(r), "model_pull", name, nil)
	writeJSON(w, 202, t)
}

func (a *App) hModelDelete(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_ = dev
	var in nameIn
	readJSON(r, &in)
	if err := c.do(r.Context(), "DELETE", "/api/delete", map[string]any{"model": in.Name}, nil); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "model_delete", in.Name, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hModelCopy(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_ = dev
	var in struct{ Source, Destination string }
	readJSON(r, &in)
	if !validModelName(in.Destination) {
		writeErr(w, 400, "新模型名不合法")
		return
	}
	if err := c.do(r.Context(), "POST", "/api/copy", map[string]any{"source": in.Source, "destination": in.Destination}, nil); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "model_copy", in.Source+" -> "+in.Destination, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hModelUnload(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_ = dev
	var in nameIn
	readJSON(r, &in)
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := c.do(ctx, "POST", "/api/generate", map[string]any{"model": in.Name, "keep_alive": 0}, nil); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hModelLoad(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_ = dev
	var in nameIn
	readJSON(r, &in)
	t := a.tasks.start("load", "加载模型 "+in.Name, func(ctx context.Context, t *Task) error {
		// embedding-only models (bert family etc.) can't /api/generate; load them through /api/embed
		var show struct {
			Capabilities []string `json:"capabilities"`
		}
		c.do(ctx, "POST", "/api/show", map[string]any{"model": in.Name}, &show)
		embedOnly := len(show.Capabilities) > 0
		for _, cp := range show.Capabilities {
			if cp == "completion" {
				embedOnly = false
			}
		}
		if embedOnly {
			return c.doLong(ctx, "POST", "/api/embed", map[string]any{"model": in.Name, "input": "warm up"}, nil)
		}
		return c.stream(ctx, "/api/generate", map[string]any{"model": in.Name, "stream": false}, func(map[string]any) error { return nil })
	})
	writeJSON(w, 202, t)
}

func (a *App) hModelCreate(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_ = dev
	var in struct {
		Name       string         `json:"name"`
		Modelfile  string         `json:"modelfile"`
		From       string         `json:"from"`
		System     string         `json:"system"`
		Template   string         `json:"template"`
		Parameters map[string]any `json:"parameters"`
		Quantize   string         `json:"quantize"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !validModelName(in.Name) {
		writeErr(w, 400, "模型名不合法")
		return
	}
	var req map[string]any
	if strings.TrimSpace(in.Modelfile) != "" {
		m, err := parseModelfile(in.Modelfile)
		if err != nil {
			writeErr(w, 400, "Modelfile 解析失败: "+err.Error())
			return
		}
		req = m
	} else {
		if in.From == "" {
			writeErr(w, 400, "请选择基础模型")
			return
		}
		req = map[string]any{"from": in.From}
		if in.System != "" {
			req["system"] = in.System
		}
		if in.Template != "" {
			req["template"] = in.Template
		}
		if len(in.Parameters) > 0 {
			req["parameters"] = in.Parameters
		}
	}
	if in.Quantize != "" {
		req["quantize"] = in.Quantize
	}
	t := a.startCreate(c, dev, strings.TrimSpace(in.Name), req)
	a.audit(currentUser(r), panelIP(r), "model_create", in.Name, req)
	writeJSON(w, 202, t)
}

var reUploadID = regexp.MustCompile(`^[a-f0-9]{16,64}$`)

// hUploadChunk appends one piece (≤ 64 MiB) of a large file. Cloudflare rejects request
// bodies over 100 MB on free plans, so the browser sends big GGUF files in pieces.
func (a *App) hUploadChunk(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("upload")
	if !reUploadID.MatchString(id) {
		writeErr(w, 400, "上传编号错误")
		return
	}
	off, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || off < 0 {
		writeErr(w, 400, "offset 错误")
		return
	}
	dir := filepath.Join(a.cfg.DataDir, "uploads")
	os.MkdirAll(dir, 0o750)
	path := filepath.Join(dir, "chunked-"+id+".part")
	if off == 0 {
		os.Remove(path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	if st.Size() != off {
		writeJSON(w, 409, map[string]any{"error": "分片顺序不对", "size": st.Size()})
		return
	}
	f.Seek(off, 0)
	n, err := io.Copy(f, io.LimitReader(r.Body, 64<<20+1))
	if err != nil || n > 64<<20 {
		f.Truncate(off)
		writeErr(w, 400, "分片上传失败")
		return
	}
	writeJSON(w, 200, map[string]any{"size": off + n})
}

// hImportGGUF: body is the raw GGUF file (?name=xxx&filename=yyy), or JSON {name, path} for a file already on the server.
func (a *App) hImportGGUF(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_ = dev
	name := r.URL.Query().Get("name")
	var path string
	cleanup := false
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var in struct {
			Name, Path string
			Upload     string `json:"upload"` // id from /models/upload-chunk
		}
		if err := readJSON(r, &in); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		name, path = in.Name, filepath.Clean(in.Path)
		if in.Upload != "" {
			if !reUploadID.MatchString(in.Upload) {
				writeErr(w, 400, "上传编号错误")
				return
			}
			path = filepath.Join(a.cfg.DataDir, "uploads", "chunked-"+in.Upload+".part")
			cleanup = true
		} else if !filepath.IsAbs(path) {
			writeErr(w, 400, "请填写服务器上的绝对路径")
			return
		}
		if _, err := os.Stat(path); err != nil {
			writeErr(w, 400, "文件不存在或无权读取（面板以 ollamadeck 用户运行）: "+err.Error())
			return
		}
	} else {
		dir := filepath.Join(a.cfg.DataDir, "uploads")
		os.MkdirAll(dir, 0o750)
		f, err := os.CreateTemp(dir, "upload-*.gguf")
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		path = f.Name()
		cleanup = true
		_, err = io.Copy(f, r.Body)
		f.Close()
		if err != nil {
			os.Remove(path)
			writeErr(w, 400, "上传中断: "+err.Error())
			return
		}
	}
	if !validModelName(name) {
		if cleanup {
			os.Remove(path)
		}
		writeErr(w, 400, "模型名不合法")
		return
	}
	quant := r.URL.Query().Get("quantize")
	system := r.URL.Query().Get("system")
	t := a.tasks.start("import", "导入 GGUF → "+name, func(ctx context.Context, t *Task) error {
		if cleanup {
			defer os.Remove(path)
		}
		a.tasks.update(t, func(t *Task) { t.Message = "计算 SHA-256" })
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			f.Close()
			return err
		}
		digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
		f.Seek(0, 0)
		st, _ := f.Stat()
		a.tasks.update(t, func(t *Task) { t.Message = "上传到 Ollama"; t.Log = append(t.Log, digest) })
		pr := &progressReader{r: f, total: st.Size(), on: func(p float64) { a.tasks.update(t, func(t *Task) { t.Progress = p }) }}
		req, _ := http.NewRequestWithContext(ctx, "POST", c.base+"/api/blobs/"+digest, pr)
		req.ContentLength = st.Size()
		resp, err := c.long().Do(req)
		f.Close()
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			return errors.New("上传 blob 失败: " + resp.Status)
		}
		fname := filepath.Base(r.URL.Query().Get("filename"))
		if fname == "" || fname == "." || !strings.HasSuffix(fname, ".gguf") {
			fname = "model.gguf"
		}
		creq := map[string]any{"model": name, "files": map[string]string{fname: digest}, "stream": true}
		if quant != "" {
			creq["quantize"] = quant
		}
		if system != "" {
			creq["system"] = system
		}
		a.tasks.update(t, func(t *Task) { t.Progress = -1; t.Message = "创建模型" })
		return c.stream(ctx, "/api/create", creq, func(m map[string]any) error {
			s, _ := m["status"].(string)
			a.tasks.update(t, func(t *Task) { t.Message = s; t.Log = append(t.Log, s) })
			return nil
		})
	})
	a.audit(currentUser(r), panelIP(r), "model_import", name, nil)
	writeJSON(w, 202, t)
}

type progressReader struct {
	r     io.Reader
	n     int64
	total int64
	on    func(float64)
	last  time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if p.total > 0 && time.Since(p.last) > 300*time.Millisecond {
		p.last = time.Now()
		p.on(float64(p.n) / float64(p.total))
	}
	return n, err
}

func (a *App) hCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, catalog)
}

func (a *App) hTasks(w http.ResponseWriter, r *http.Request) {
	l := a.tasks.list()
	if l == nil {
		l = []Task{}
	}
	writeJSON(w, 200, l)
}

func (a *App) hTaskCancel(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]bool{"ok": a.tasks.cancel(r.PathValue("id"))})
}

// ---------- playground (test chat through Ollama directly, non-streaming) ----------

func (a *App) hPlayground(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model    string           `json:"model"`
		Messages []map[string]any `json:"messages"`
		Think    *bool            `json:"think"`
		Device   int64            `json:"device"`
	}
	start := time.Now()
	if err := a.planAllows(currentUser(r).ID); err != nil {
		writeErr(w, planStatus(err), err.Error())
		return
	}
	// images (and video frames) arrive base64-encoded, so allow a large body here
	if err := readJSONLimit(r, &in, 64<<20); err != nil {
		writeErr(w, 400, "请求格式错误或图片太大（单次最多约 48 MB）")
		return
	}
	msgs := make([]map[string]any, 0, len(in.Messages))
	for _, m := range in.Messages {
		role, _ := m["role"].(string)
		content, _ := m["content"].(string)
		if role != "system" && role != "user" && role != "assistant" {
			continue
		}
		out := map[string]any{"role": role, "content": content}
		if imgs, ok := m["images"].([]any); ok && len(imgs) > 0 {
			clean := []string{}
			for _, im := range imgs {
				s, _ := im.(string)
				if i := strings.Index(s, ";base64,"); strings.HasPrefix(s, "data:") && i > 0 {
					s = s[i+8:]
				}
				if s != "" {
					clean = append(clean, s)
				}
			}
			out["images"] = clean
		}
		msgs = append(msgs, out)
	}
	u := currentUser(r)
	viewer := a.userViewer(u)
	if strings.EqualFold(in.Model, "auto") {
		if in.Model = a.autoChatModel(viewer, a.userModelOrder(u), chatNeeds(msgs)); in.Model == "" {
			writeErr(w, 404, "没有能处理这条消息的模型")
			return
		}
	}
	picks, rt, perr := a.pickModel(viewer, in.Model)
	if errors.Is(perr, errModelForbidden) {
		writeErr(w, 403, "你的账号没有使用模型 "+in.Model+" 的权限")
		return
	}
	// the user's own profile and memories (never another user's), then the admin preset
	if ctxText := a.userContext(u); ctxText != "" {
		msgs = appendSystemPrompt(msgs, ctxText)
	}
	if u != nil && strings.TrimSpace(u.SystemPrompt) != "" {
		msgs = appendSystemPrompt(msgs, u.SystemPrompt)
	}
	body := map[string]any{"model": in.Model, "messages": msgs, "stream": true}
	if in.Think != nil {
		body["think"] = *in.Think
	}
	if in.Device > 0 && u.isAdmin() {
		var only []modelPick
		for _, p := range picks {
			if p.dev.ID == in.Device {
				only = append(only, p)
			}
		}
		if d, err := a.devices.get(in.Device); err == nil && len(only) == 0 && rt == nil {
			only = []modelPick{{d, in.Model}}
		}
		picks = only
	}
	if len(picks) == 0 {
		writeErr(w, 404, "没有在线设备上有模型 "+in.Model)
		return
	}
	var resp *http.Response
	var err error
	var used modelPick
	for i, p := range picks {
		c, cerr := a.devices.client(p.dev.ID)
		if cerr != nil {
			err = cerr
			continue
		}
		inf := a.devices.inflightPtr(p.dev.ID)
		atomic.AddInt64(inf, 1)
		req, _ := http.NewRequestWithContext(r.Context(), "POST", c.base+"/api/chat", bytes.NewReader(withModel(body, p.model)))
		req.Header.Set("Content-Type", "application/json")
		resp, err = c.long().Do(req)
		if err == nil && (!tryNext(resp.StatusCode) || i == len(picks)-1) {
			used = p
			defer atomic.AddInt64(inf, -1) // busy until the answer is complete
			break
		}
		atomic.AddInt64(inf, -1)
		if r.Context().Err() != nil {
			break
		}
		if err != nil {
			a.cool.fail(p.dev.ID, "")
			logPickFailure(p, err)
		} else {
			a.cool.fail(p.dev.ID, p.model)
			logPickFailure(p, resp.Status)
			resp.Body.Close()
		}
	}
	if err != nil || used.dev == nil {
		writeErr(w, 502, "无法连接 Ollama: "+fmt.Sprint(err))
		return
	}
	logModel, upstream := in.Model, ""
	if rt != nil {
		logModel, upstream = rt.Name, used.model
		if !u.isAdmin() {
			resp.Body = &usageReader{rc: resp.Body, u: &usageCounter{}, ren: newRenamer(used.model, rt.Name)}
		}
	}
	w.Header().Set("X-OllamaDeck-Device", url.QueryEscape(used.dev.Name))
	w.Header().Set("X-OllamaDeck-Model", url.QueryEscape(logModel))
	defer resp.Body.Close()
	var nu ndjsonUsage
	status := resp.StatusCode
	defer func() {
		nu.flush()
		if r.Context().Err() != nil && nu.errMsg == "" {
			nu.errMsg = "用户中断"
			if est := (usageCounter{prompt: nu.prompt, completion: nu.compl, chunks: nu.chunks}); est.estimate(body) {
				nu.prompt, nu.compl, nu.errMsg = est.prompt, est.completion, "用户中断，用量按已输出的内容估算"
			}
		}
		a.recordUserUsage(userUsage{user: u, source: "web", model: logModel, upstream: upstream, device: used.dev.ID, ip: panelIP(r), path: "/api/chat",
			status: status, start: start, prompt: nu.prompt, complete: nu.compl, errMsg: nu.errMsg})
	}()
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(resp.Body)
		var e struct {
			Error     string `json:"error"`
			SigninURL string `json:"signin_url"`
		}
		json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		if e.SigninURL != "" || isAuthError(errors.New(e.Error)) {
			e.Error += "（需要登录 ollama.com 账号：到「Ollama 服务」页登录）"
		}
		if strings.Contains(e.Error, "image input is not supported") {
			e.Error = "这个模型不支持图片输入，请换一个视觉模型（例如 qwen2.5vl、gemma3、llava）。原始错误: " + e.Error
		}
		nu.errMsg = e.Error
		writeErr(w, 502, e.Error)
		return
	}
	// NDJSON passthrough with immediate flushing; padding header defeats proxy buffering
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	buf := make([]byte, 16*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			nu.feed(buf[:n])
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

// ---------- models on disk / ollama.com account / clearing ----------

func (a *App) hDiskModels(w http.ResponseWriter, r *http.Request) {
	out, err := a.sudoHelperOutput(r.Context(), "", "scan-models")
	if err != nil {
		writeErr(w, 500, strings.TrimSpace(out)+" "+err.Error())
		return
	}
	var sc DiskScan
	if err := json.Unmarshal([]byte(out), &sc); err != nil {
		writeErr(w, 500, "解析扫描结果失败: "+out)
		return
	}
	writeJSON(w, 200, sc)
}

func (a *App) hImportDiskModels(w http.ResponseWriter, r *http.Request) {
	var in struct{ Path string }
	if err := readJSON(r, &in); err != nil || in.Path == "" {
		writeErr(w, 400, "缺少目录")
		return
	}
	t := a.tasks.start("import", "导入 "+in.Path+" 中的模型", func(ctx context.Context, t *Task) error {
		return a.sudoHelper(ctx, "", func(l string) {
			a.tasks.update(t, func(t *Task) { t.Log = append(t.Log, l); t.Message = l })
		}, "import-models", in.Path)
	})
	a.audit(currentUser(r), panelIP(r), "models_import_dir", in.Path, nil)
	writeJSON(w, 202, t)
}

func (a *App) hOllamaAccount(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", a.cfg.OllamaURL+"/api/me", nil)
	resp, err := shortHTTP.Do(req)
	if err != nil {
		writeErr(w, 502, "无法连接 Ollama: "+err.Error())
		return
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var m map[string]any
	json.Unmarshal(data, &m)
	switch {
	case resp.StatusCode == 200:
		writeJSON(w, 200, map[string]any{"signed_in": true, "user": m})
	case resp.StatusCode == 401:
		writeJSON(w, 200, map[string]any{"signed_in": false, "signin_url": m["signin_url"]})
	case resp.StatusCode == 404:
		writeJSON(w, 200, map[string]any{"signed_in": false, "unsupported": true, "error": "当前 Ollama 版本不支持账号登录，请先升级 Ollama"})
	default:
		msg, _ := m["error"].(string)
		if msg == "" {
			msg = resp.Status
		}
		out := map[string]any{"signed_in": false, "error": "暂时无法查询 ollama.com 账号状态（服务器需要能访问 ollama.com）: " + msg}
		// still offer the connect link, built the same way Ollama does
		if pk, err := a.sudoHelperOutput(ctx, "", "ollama-pubkey"); err == nil && strings.HasPrefix(strings.TrimSpace(pk), "ssh-") {
			h, _ := os.Hostname()
			out["signin_url"] = "https://ollama.com/connect?name=" + url.PathEscape(h) + "&key=" + base64.RawURLEncoding.EncodeToString([]byte(strings.TrimSpace(pk)))
		}
		writeJSON(w, 200, out)
	}
}

func (a *App) hOllamaSignout(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", a.cfg.OllamaURL+"/api/signout", nil)
	resp, err := shortHTTP.Do(req)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	resp.Body.Close()
	a.audit(currentUser(r), panelIP(r), "ollama_signout", "", nil)
	writeJSON(w, 200, map[string]any{"ok": resp.StatusCode < 300})
}

func (a *App) hTasksClear(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"ok": true, "cleared": a.tasks.clearFinished()})
}

func (a *App) hClearRequestLogs(w http.ResponseWriter, r *http.Request) {
	res, _ := a.db.Exec(`DELETE FROM request_logs`)
	n, _ := res.RowsAffected()
	a.audit(currentUser(r), panelIP(r), "clear_request_logs", strconv.FormatInt(n, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true, "deleted": n})
}

func (a *App) hClearAuditLogs(w http.ResponseWriter, r *http.Request) {
	res, _ := a.db.Exec(`DELETE FROM audit_logs`)
	n, _ := res.RowsAffected()
	a.audit(currentUser(r), panelIP(r), "clear_audit_logs", strconv.FormatInt(n, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true, "deleted": n})
}

func (a *App) hClearUsage(w http.ResponseWriter, r *http.Request) {
	res, _ := a.db.Exec(`DELETE FROM usage_daily`)
	a.db.Exec(`DELETE FROM usage_user_daily`)
	n, _ := res.RowsAffected()
	a.audit(currentUser(r), panelIP(r), "clear_usage", strconv.FormatInt(n, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true, "deleted": n})
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}
