package agentapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/JIRAYUTRPY/MineCManager/internal/lock"
	"github.com/JIRAYUTRPY/MineCManager/internal/updates"
)

func (a agent) pluginsDir() string {
	if a.pluginDir == "" {
		return "plugins"
	}
	return a.pluginDir
}

type agent struct {
	token      string
	root       string
	service    string
	stateRoot  string // MCM_STATE_ROOT when empty
	paperToken string // MCM_PAPER_TOKEN when empty
	pluginDir  string // "plugins" (Bukkit/Paper) or "mods" (Fabric); "plugins" when empty
	command    func(context.Context, string) ([]byte, error)
	paperHTTP  *http.Client
}

// Options configures the agent API of one Minecraft server.
type Options struct {
	Token      string // bearer token every request must carry (32+ characters)
	Root       string // absolute server root
	Service    string // systemd unit, e.g. mcm-survival.service
	StateRoot  string // absolute state directory outside Root; MCM_STATE_ROOT when empty
	PaperToken string // Paper bridge token; MCM_PAPER_TOKEN when empty
	PluginDir  string // "plugins" (default, Bukkit/Paper/Purpur) or "mods" (Fabric)
}

func (o Options) agent() (agent, error) {
	if len(o.Token) < 32 || o.Root == "" || o.Service == "" {
		return agent{}, errors.New("token (>=32 chars), server root and systemd unit required")
	}
	if !identifier.MatchString(o.Service) || !strings.HasSuffix(o.Service, ".service") || strings.ContainsAny(o.Service, "/ \\") {
		return agent{}, errors.New("invalid service unit")
	}
	if !filepath.IsAbs(o.Root) {
		return agent{}, errors.New("server root must be absolute")
	}
	if info, err := os.Lstat(o.Root); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return agent{}, errors.New("server root must exist")
	}
	if o.PluginDir != "" && o.PluginDir != "plugins" && o.PluginDir != "mods" {
		return agent{}, errors.New("plugin directory must be plugins or mods")
	}
	return agent{token: o.Token, root: o.Root, service: o.Service, stateRoot: o.StateRoot, paperToken: o.PaperToken, pluginDir: o.PluginDir}, nil
}

// Lock takes the per-server lease so two agents never manage the same server at once.
func Lock(o Options) (io.Closer, error) {
	a, err := o.agent()
	if err != nil {
		return nil, err
	}
	state, err := a.stateDirectory()
	if err != nil {
		return nil, err
	}
	return lock.Acquire(filepath.Join(state, "agent.lock"))
}

// New returns the authenticated HTTP API for one server (status, actions, files, plugins,
// config, backups, Paper bridge proxy and updates).
func New(o Options) (http.Handler, error) {
	a, err := o.agent()
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/updates", a.auth(updates.Handle))
	mux.HandleFunc("/v1/status", a.auth(a.status))
	mux.HandleFunc("/v1/metrics", a.auth(a.metrics))
	mux.HandleFunc("/v1/paper/", a.auth(a.paper))
	mux.HandleFunc("/v1/actions", a.auth(a.execute))
	mux.HandleFunc("/v1/files", a.auth(a.files))
	mux.HandleFunc("/v1/plugins", a.auth(a.plugins))
	mux.HandleFunc("/v1/plugins/", a.auth(a.plugin))
	mux.HandleFunc("/v1/backup/manifest", a.auth(a.backupManifest))
	mux.HandleFunc("/v1/config", a.auth(a.configFile))
	mux.HandleFunc("/v1/backups", a.auth(a.backups))
	mux.HandleFunc("/v1/backups/", a.auth(a.backups))
	return mux, nil
}

func (a agent) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		expected := "Bearer " + a.token
		if subtle.ConstantTimeCompare([]byte(h), []byte(expected)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}
func (a agent) execute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		http.Error(w, "invalid json", 400)
		return
	}
	switch body.Action {
	case "start", "stop", "restart":
	default:
		http.Error(w, "invalid action", 400)
		return
	}
	operationMu.Lock()
	defer operationMu.Unlock()
	if output, err := a.serviceCommand(r.Context(), body.Action); err != nil {
		log.Printf("systemctl %s failed: %v %s", body.Action, err, output)
		http.Error(w, "service action failed", 502)
		return
	}
	w.WriteHeader(204)
}
func (a agent) status(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	output, err := a.serviceCommand(r.Context(), "is-active")
	state := strings.TrimSpace(string(output))
	if err != nil && state == "" {
		state = "unknown"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"state": state})
}
func safePath(root, relative string) (string, error) {
	if filepath.IsAbs(relative) {
		return "", errors.New("absolute path denied")
	}
	clean := filepath.Clean(relative)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", errors.New("path traversal denied")
	}
	full := filepath.Join(root, clean)
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", err
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("path outside root")
	}
	return resolved, nil
}
func (a agent) files(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	root, err := os.OpenRoot(a.root)
	if err != nil {
		http.Error(w, "root unavailable", 503)
		return
	}
	defer root.Close()
	path := r.URL.Query().Get("path")
	if path == "" {
		path = "."
	}
	if !filepath.IsLocal(path) {
		http.Error(w, "invalid path", 400)
		return
	}
	f, err := root.Open(path)
	if err != nil {
		http.Error(w, "invalid path", 400)
		return
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		http.Error(w, "cannot list directory", 400)
		return
	}
	type item struct {
		Name      string `json:"name"`
		Directory bool   `json:"directory"`
	}
	result := make([]item, 0, len(entries))
	for _, e := range entries {
		result = append(result, item{e.Name(), e.IsDir()})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
