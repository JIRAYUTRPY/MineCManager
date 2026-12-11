package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/JIRAYUTRPY/MineCManager/internal/accounts"
)

//go:embed web/*.html web/*.js web/*.css
var webFiles embed.FS
var pagesHTML = template.Must(template.New("").Funcs(template.FuncMap{"asset": assetURL}).ParseFS(webFiles, "web/*.html"))

// webAsset is an embedded script or stylesheet, hashed and pre-compressed once at start.
type webAsset struct {
	raw, gz          []byte
	kind, etag, hash string
}

var webAssets = func() map[string]webAsset {
	out := map[string]webAsset{}
	for _, name := range []string{"panel.css", "app.js", "nodes.js", "fleet.js", "manage.js", "dashboard.js", "servers.js", "hosting.js"} {
		raw, err := webFiles.ReadFile("web/" + name)
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(raw)
		var gz bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
		zw.Write(raw)
		zw.Close()
		kind := "text/javascript"
		if strings.HasSuffix(name, ".css") {
			kind = "text/css"
		}
		h := hex.EncodeToString(sum[:6])
		out[name] = webAsset{raw, gz.Bytes(), kind, `"` + h + `"`, h}
	}
	return out
}()

// assetURL is an asset's fingerprinted URL: the ?v= hash changes with the content, so browsers
// may keep it for a year.
func assetURL(name string) string { return "/assets/" + name + "?v=" + webAssets[name].hash }

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		if name, q, _ := strings.Cut(strings.TrimSpace(part), ";"); strings.TrimSpace(name) == "gzip" && strings.ReplaceAll(q, " ", "") != "q=0" {
			return true
		}
	}
	return false
}

// serveAsset answers with ETag/304, a year of caching for the current fingerprint (revalidate
// otherwise) and gzip when the browser accepts it.
func serveAsset(w http.ResponseWriter, r *http.Request, a webAsset) {
	h := w.Header()
	h.Set("Content-Type", a.kind+"; charset=utf-8")
	h.Set("ETag", a.etag)
	h.Set("Vary", "Accept-Encoding")
	if r.URL.Query().Get("v") == a.hash {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && (inm == a.etag || strings.Contains(inm, a.etag)) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := a.raw
	if acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		body = a.gz
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.Write(body)
}

type panelPage struct{ ID, Path, Title, Group, Scopes, Fields string }

var pages = []panelPage{
	{"overview", "/", "ภาพรวม", "Panel", "", ""},
	{"hosts", "/fleet", "เครื่อง VM", "Fleet", "admin:fleet", "host"},
	{"minecraft", "/fleet/minecraft", "ติดตั้ง Minecraft", "Fleet", "admin:fleet", "host serverID platform"},
	{"files", "/fleet/files", "ไฟล์และคำสั่ง OS", "Fleet", "admin:fleet", "host"},
	{"cloud", "/fleet/hosting", "Hosting", "Fleet", "admin:fleet", "dnsType"},
	{"backup", "/fleet/backups", "สำรองและกู้คืน VM", "Fleet", "admin:fleet", "host serverID"},
	{"jobs", "/fleet/jobs", "งานล่าสุด", "Fleet", "admin:fleet", "jobStatus"},
	{"updates", "/fleet/updates", "อัปเดตระบบ", "Fleet", "admin:fleet", "updateTarget"},
	{"nodes", "/nodes", "สถานะเซิร์ฟเวอร์", "Minecraft", "nodes:read nodes:control", "node"},
	{"plugins", "/nodes/plugins", "ปลั๊กอิน", "Minecraft", "plugins:read plugins:write", "node"},
	{"config", "/nodes/config", "ไฟล์ Config", "Minecraft", "configs:read configs:write", "node"},
	{"snapshots", "/nodes/backups", "สำเนาเซิร์ฟเวอร์", "Minecraft", "backups:read backups:write backups:restore", "node"},
	{"health", "/nodes/health", "สุขภาพเซิร์ฟ", "Minecraft", "metrics:read", "node"},
	{"console", "/nodes/console", "คอนโซล RCON", "Minecraft", "rcon:execute", "node"},
	{"whitelist", "/nodes/whitelist", "Whitelist", "Minecraft", "whitelist:read whitelist:write", "node"},
	{"players", "/nodes/players", "ผู้เล่นและ Inventory", "Minecraft", "players:read inventory:read inventory:write resources:read", "node playerUUID"},
	{"users", "/admin/users", "ผู้ใช้", "ผู้ดูแล", "users:manage", "roleFilter"},
	{"roles", "/admin/roles", "บทบาทและสิทธิ์", "ผู้ดูแล", "users:manage", "selectedRole"},
	{"keys", "/admin/keys", "API keys", "ผู้ดูแล", "admin:keys", ""},
	{"registrations", "/admin/nodes", "ทะเบียน Agent", "ผู้ดูแล", "admin:nodes", ""},
	{"audit", "/admin/audit", "บันทึก Audit", "ผู้ดูแล", "audit:read", ""},
	{"account", "/account", "บัญชีของฉัน", "บัญชี", "", "showOutput"},
}

func pageByID(id string) *panelPage {
	for i := range pages {
		if pages[i].ID == id {
			return &pages[i]
		}
	}
	return nil
}
func pageByPath(path string) *panelPage {
	for i := range pages {
		if pages[i].Path == path {
			return &pages[i]
		}
	}
	return nil
}
func (p panelPage) allowed(u *accounts.User) bool {
	if u == nil {
		return false
	}
	if p.Scopes == "" {
		return true
	}
	for _, scope := range strings.Fields(p.Scopes) {
		if u.Has(scope) {
			return true
		}
	}
	return false
}

var serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,119}\.service$`)
var playerID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (p panelPage) validPreferences(values map[string]string) bool {
	fields := strings.Fields(p.Fields)
	if len(values) == 0 || len(values) > len(fields) {
		return false
	}
	for k, v := range values {
		if !slices.Contains(fields, k) {
			return false
		}
		if v == "" {
			continue
		}
		switch k {
		case "platform":
			if !slices.Contains([]string{"paper", "purpur", "fabric", "vanilla"}, v) {
				return false
			}
		case "showOutput":
			if v != "on" && v != "off" {
				return false
			}
		case "dnsType":
			if !slices.Contains([]string{"A", "AAAA", "CNAME", "SRV"}, v) {
				return false
			}
		case "jobStatus":
			if !slices.Contains([]string{"queued", "running", "succeeded", "failed", "interrupted"}, v) {
				return false
			}
		case "service":
			if !serviceName.MatchString(v) {
				return false
			}
		case "playerUUID":
			if !playerID.MatchString(v) {
				return false
			}
		default:
			if !validID.MatchString(v) {
				return false
			}
		}
	}
	return true
}

type navGroup struct {
	Title string
	Pages []panelPage
}
type screen struct {
	Page        panelPage
	User        *accounts.User
	Groups      []navGroup
	Body        template.HTML
	Next        string
	Preferences map[string]string
	Settings    map[string]string // the account page preferences, which apply to every page
	Scopes      []scopeInfo       // the API key form's scope choices
	// Version and Commit identify the running Panel build (sidebar footer); RawVersion is the
	// stamped value that VM agents report too, for spotting agents that need an update.
	Version, Commit, RawVersion string
}

type scopeInfo struct{ Name, Label, Group string }

// scopeLabels describe each scope on the API key form, in display order.
var scopeLabels = []scopeInfo{
	{"nodes:read", "ดูสถานะ node", "Minecraft"}, {"nodes:control", "เริ่ม/หยุด/รีสตาร์ต", "Minecraft"},
	{"plugins:read", "ดูปลั๊กอิน", "Minecraft"}, {"plugins:write", "ติดตั้ง/ลบปลั๊กอิน", "Minecraft"},
	{"configs:read", "อ่าน config", "Minecraft"}, {"configs:write", "แก้ config", "Minecraft"},
	{"backups:read", "ดูสำเนา", "Minecraft"}, {"backups:write", "สร้างสำเนา", "Minecraft"}, {"backups:restore", "กู้คืนสำเนา", "Minecraft"},
	{"players:read", "ผู้เล่นออนไลน์", "Minecraft"}, {"inventory:read", "อ่าน inventory", "Minecraft"}, {"inventory:write", "แก้ inventory", "Minecraft"}, {"resources:read", "สถิติทรัพยากร", "Minecraft"},
	{"whitelist:read", "อ่าน whitelist", "Whitelist และ RCON"}, {"whitelist:write", "เพิ่ม/ลบ whitelist", "Whitelist และ RCON"}, {"rcon:execute", "ส่งคำสั่ง RCON (จำกัดคำสั่งได้)", "Whitelist และ RCON"},
	{"metrics:read", "ดูสุขภาพเซิร์ฟ (TPS, MSPT, ผู้เล่น, RAM)", "Minecraft"},
	{"ranks:read", "ดู rank (LuckPerms)", "Whitelist และ RCON"}, {"ranks:write", "ตั้ง rank (จำกัดกลุ่มได้)", "Whitelist และ RCON"},
	{"admin:fleet", "Fleet ทั้งหมด (เทียบเท่า root บนทุก VM)", "ผู้ดูแล"}, {"admin:keys", "จัดการ API keys", "ผู้ดูแล"}, {"admin:nodes", "ทะเบียน Agent", "ผู้ดูแล"}, {"audit:read", "อ่าน audit", "ผู้ดูแล"},
}

func (s *server) ui(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	path := r.URL.Path
	if name, ok := strings.CutPrefix(path, "/assets/"); ok {
		a, found := webAssets[name]
		if !found {
			http.NotFound(w, r)
			return
		}
		w.Header().Del("Cache-Control")
		serveAsset(w, r, a)
		return
	}
	if path == "/fleet/cloud" { // renamed page
		http.Redirect(w, r, "/fleet/hosting", http.StatusMovedPermanently)
		return
	}
	page := pageByPath(path)
	public := path == "/login" || path == "/setup" || path == "/reset-password"
	if page == nil && !public {
		http.NotFound(w, r)
		return
	}
	if s.accounts == nil {
		http.Error(w, "account database unavailable", 503)
		return
	}
	u, err := s.browserUser(r)
	if err != nil {
		http.Error(w, "account database unavailable", 503)
		return
	}
	view := screen{User: u, Next: "/", RawVersion: version}
	view.Version, view.Commit = buildInfo()
	if dest := pageByPath(r.URL.Query().Get("next")); dest != nil {
		view.Next = dest.Path
	}
	if u == nil {
		done, err := s.accounts.Bootstrapped(r.Context())
		if err != nil {
			http.Error(w, "account database unavailable", 503)
			return
		}
		entry, title := "/login", "เข้าสู่ระบบ"
		if !done {
			entry, title = "/setup", "สร้างบัญชีผู้ดูแลคนแรก"
		}
		if done && path == "/reset-password" {
			entry, title = path, "รีเซ็ตรหัสผ่านด้วย admin key"
		}
		if !public {
			view.Next = page.Path
		}
		if path != entry {
			http.Redirect(w, r, entry+"?next="+url.QueryEscape(view.Next), 303)
			return
		}
		view.Page = panelPage{ID: entry[1:], Title: title}
	} else {
		if public {
			http.Redirect(w, r, view.Next, 303)
			return
		}
		if !page.allowed(u) {
			http.Error(w, "ไม่มีสิทธิ์เข้าหน้านี้", 403)
			return
		}
		view.Page = *page
		if page.ID == "keys" {
			view.Scopes = scopeLabels
		}
		if view.Settings, err = s.accounts.Preferences(r.Context(), u.Name, "account"); err == nil {
			view.Preferences, err = s.accounts.Preferences(r.Context(), u.Name, page.ID)
		}
		if err != nil {
			http.Error(w, "page preferences unavailable", 503)
			return
		}
		for _, p := range pages {
			if p.allowed(u) {
				if len(view.Groups) == 0 || view.Groups[len(view.Groups)-1].Title != p.Group {
					view.Groups = append(view.Groups, navGroup{Title: p.Group})
				}
				g := &view.Groups[len(view.Groups)-1]
				g.Pages = append(g.Pages, p)
			}
		}
	}
	var body bytes.Buffer
	if err = pagesHTML.ExecuteTemplate(&body, view.Page.ID, view); err != nil {
		http.Error(w, "page unavailable", 500)
		return
	}
	view.Body = template.HTML(body.String()) // Rendered and escaped by html/template.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var out io.Writer = w
	if acceptsGzip(r) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
		zw := gzip.NewWriter(w)
		defer zw.Close()
		out = zw
	}
	if err = pagesHTML.ExecuteTemplate(out, "layout", view); err != nil {
		return
	}
}
