package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/JIRAYUTRPY/MineCManager/internal/lock"
)

// adminKeyEnv is an operator-chosen bootstrap key from MCM_ADMIN_KEY, for hosts where nobody can
// read /data/admin-key.txt (container platforms without a shell). Only its SHA-256 is stored.
func adminKeyEnv() (string, error) {
	k := strings.TrimSpace(os.Getenv("MCM_ADMIN_KEY"))
	if k == "" {
		return "", nil
	}
	if len(k) < 32 || len(k) > 256 || strings.ContainsAny(k, " \t\r\n") {
		return "", errors.New("MCM_ADMIN_KEY must be 32 to 256 characters without spaces (for example: openssl rand -hex 32)")
	}
	return k, nil
}

// allScopes is every scope; the bootstrap key holds all of them.
func allScopes() []string {
	all := []string{}
	for scope := range scopes {
		all = append(all, scope)
	}
	return all
}

// applyAdminKey makes MCM_ADMIN_KEY the bootstrap key of an existing Panel: it replaces (or
// re-enables) the "bootstrap" key and removes the now stale admin-key.txt. Whoever can set the
// Panel's environment already controls it, so this is the recovery path for a lost key too.
func applyAdminKey(path, key string) error {
	lease, e := lock.Acquire(path + ".lock")
	if e != nil {
		return e
	}
	defer lease.Close()
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	var cfg config
	if e = json.Unmarshal(b, &cfg); e != nil {
		return e
	}
	sum := sha256.Sum256([]byte(key))
	digest := hex.EncodeToString(sum[:])
	i := -1
	for j, k := range cfg.Keys {
		if k.ID == "bootstrap" {
			i = j
		}
	}
	if i >= 0 && cfg.Keys[i].SHA256 == digest && !cfg.Keys[i].Revoked && cfg.Keys[i].ExpiresAt == nil {
		return nil
	}
	k := keyConfig{ID: "bootstrap", SHA256: digest, Scopes: allScopes()}
	if i >= 0 {
		cfg.Keys[i] = k
	} else {
		cfg.Keys = append(cfg.Keys, k)
	}
	if e = persist(path, cfg); e != nil {
		return e
	}
	if e = os.Remove(filepath.Join(filepath.Dir(path), "admin-key.txt")); e != nil && !os.IsNotExist(e) {
		return e
	}
	fmt.Println("Bootstrap admin key set from MCM_ADMIN_KEY (admin-key.txt removed).")
	return nil
}

// initialize is for a new panel only. Existing configurations are never regenerated.
func initialize() error {
	path := os.Getenv("MCM_PANEL_CONFIG")
	keyPath := os.Getenv("MCM_VAULT_KEY_FILE")
	if path == "" || keyPath == "" {
		return errors.New("MCM_PANEL_CONFIG and MCM_VAULT_KEY_FILE required")
	}
	envKey, e := adminKeyEnv()
	if e != nil {
		return e
	}
	if _, e := os.Stat(path); e == nil {
		if b, e := os.ReadFile(keyPath); e != nil || len(b) != 32 {
			return errors.New("existing panel requires original 32-byte vault key; restore it from backup")
		}
		if envKey != "" {
			return applyAdminKey(path, envKey)
		}
		return nil
	} else if !os.IsNotExist(e) {
		return e
	}
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	var key [32]byte
	if _, e := rand.Read(key[:]); e != nil {
		return e
	}
	if e := exclusiveFile(keyPath, key[:]); e != nil {
		return fmt.Errorf("vault key exists or cannot be created; inspect incomplete initialization: %w", e)
	}
	text := envKey
	if text == "" {
		var token [32]byte
		if _, e := rand.Read(token[:]); e != nil {
			return e
		}
		text = hex.EncodeToString(token[:])
		if e := exclusiveFile(filepath.Join(filepath.Dir(path), "admin-key.txt"), []byte(text+"\n")); e != nil {
			return e
		}
	}
	digest := sha256.Sum256([]byte(text))
	if e := persist(path, config{Keys: []keyConfig{{ID: "bootstrap", SHA256: hex.EncodeToString(digest[:]), Scopes: allScopes()}}, Nodes: []nodeConfig{}}); e != nil {
		return e
	}
	if envKey != "" {
		fmt.Println("Panel initialized with the bootstrap key from MCM_ADMIN_KEY; open /setup.")
	} else {
		fmt.Println("Panel initialized. Read admin-key.txt from the protected data directory; open /fleet.")
	}
	return nil
}
func exclusiveFile(path string, b []byte) error {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if _, e = f.Write(b); e != nil {
		return e
	}
	return f.Sync()
}
