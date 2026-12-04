package fleet

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Cloudflare endpoints; variables so tests can point them at a fake.
var (
	cloudflareAPI = "https://api.cloudflare.com/client/v4"
	cfOAuthAuth   = "https://dash.cloudflare.com/oauth2/auth"
	cfOAuthToken  = "https://dash.cloudflare.com/oauth2/token"
	cfID          = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// TokenTemplate opens Cloudflare's "create API token" page with every permission the Panel uses
// selected: zones and DNS for game and Panel records, Tunnel for the Panel, R2 for backups.
const TokenTemplate = `https://dash.cloudflare.com/profile/api-tokens?name=MineCManager&accountId=*&zoneId=all&permissionGroupKeys=` +
	`%5B%7B%22key%22%3A%22zone%22%2C%22type%22%3A%22read%22%7D%2C%7B%22key%22%3A%22dns%22%2C%22type%22%3A%22edit%22%7D%2C` +
	`%7B%22key%22%3A%22argotunnel%22%2C%22type%22%3A%22edit%22%7D%2C%7B%22key%22%3A%22workers_r2%22%2C%22type%22%3A%22edit%22%7D%2C` +
	`%7B%22key%22%3A%22account_settings%22%2C%22type%22%3A%22read%22%7D%5D`

type cfEnvelope struct {
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	ResultInfo *struct {
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

func (s *Service) httpClient() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// cfCall sends one Cloudflare API request and returns the envelope.
func (s *Service) cfCall(ctx context.Context, c Cloud, method, path string, body any) (cfEnvelope, error) {
	var env cfEnvelope
	if c.Token == "" {
		return env, errors.New("connect a Cloudflare account first")
	}
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, e := http.NewRequestWithContext(ctx, method, cloudflareAPI+path, &buf)
	if e != nil {
		return env, e
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, e := s.httpClient().Do(req)
	if e != nil {
		return env, errors.New("Cloudflare connection failed")
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if e != nil {
		return env, e
	}
	if json.Unmarshal(b, &env) != nil || resp.StatusCode/100 != 2 || !env.Success {
		msg := ""
		if len(env.Errors) > 0 {
			msg = ": " + strings.Map(func(r rune) rune {
				if r < 32 {
					return ' '
				}
				return r
			}, env.Errors[0].Message)
			if len(msg) > 200 {
				msg = msg[:200]
			}
		}
		return env, fmt.Errorf("Cloudflare rejected %s %s (HTTP %d%s); check the token's permissions", method, strings.SplitN(path, "?", 2)[0], resp.StatusCode, msg)
	}
	return env, nil
}

// cloudflare returns the raw response body (kept for the DNS job's result).
func (s *Service) cloudflare(ctx context.Context, c Cloud, method, path string, body any) (json.RawMessage, error) {
	env, e := s.cfCall(ctx, c, method, path, body)
	if e != nil {
		return nil, e
	}
	return json.Marshal(env)
}

// cfResult decodes the envelope's result into out.
func (s *Service) cfResult(ctx context.Context, c Cloud, method, path string, body, out any) error {
	env, e := s.cfCall(ctx, c, method, path, body)
	if e != nil || out == nil {
		return e
	}
	return json.Unmarshal(env.Result, out)
}

type cfZone struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (s *Service) zones(ctx context.Context, c Cloud) ([]cfZone, error) {
	out := []cfZone{}
	for page := 1; page <= 10; page++ {
		env, e := s.cfCall(ctx, c, "GET", fmt.Sprintf("/zones?per_page=50&page=%d", page), nil)
		if e != nil {
			return nil, e
		}
		var list []cfZone
		if e = json.Unmarshal(env.Result, &list); e != nil {
			return nil, e
		}
		out = append(out, list...)
		if env.ResultInfo == nil || page >= env.ResultInfo.TotalPages {
			break
		}
	}
	return out, nil
}
func (s *Service) zoneName(ctx context.Context, c Cloud, zone string) (string, error) {
	if !cfID.MatchString(zone) {
		return "", errors.New("choose a zone")
	}
	var z cfZone
	if e := s.cfResult(ctx, c, "GET", "/zones/"+zone, nil, &z); e != nil {
		return "", e
	}
	return z.Name, nil
}

var hostLabel = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// fqdn joins a subdomain ("" or "@" = the zone apex) with the zone's name.
func fqdn(sub, zone string) (string, error) {
	sub = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(sub), "."))
	if sub == "" || sub == "@" {
		return zone, nil
	}
	if strings.HasSuffix(sub, "."+zone) || sub == zone {
		sub = strings.TrimSuffix(strings.TrimSuffix(sub, zone), ".")
		if sub == "" {
			return zone, nil
		}
	}
	if !hostLabel.MatchString(sub) || len(sub)+1+len(zone) > 253 {
		return "", errors.New("subdomain: letters, digits and - only, e.g. mc or play.eu")
	}
	return sub + "." + zone, nil
}

// freshCloud returns the configuration, refreshing an OAuth access token close to expiry.
func (s *Service) freshCloud(ctx context.Context) (Cloud, error) {
	s.Store.mu.Lock()
	c := s.Store.data.Cloud
	s.Store.mu.Unlock()
	if c.OAuth == nil || time.Until(c.OAuth.Expiry) > 2*time.Minute || c.OAuth.Refresh == "" {
		return c, nil
	}
	tok, e := s.oauthExchange(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.OAuth.Refresh}})
	if e != nil {
		return c, errors.New("Cloudflare sign-in expired; connect the account again")
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	if s.Store.data.Cloud.OAuth == nil {
		return s.Store.data.Cloud, nil
	}
	s.Store.data.Cloud.Token = tok.Access
	s.Store.data.Cloud.OAuth = &OAuthToken{Refresh: firstNonEmpty(tok.Refresh, c.OAuth.Refresh), Expiry: tok.Expiry}
	_ = s.Store.save()
	return s.Store.data.Cloud, nil
}

type cfAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// connectToken verifies a token, finds its account and stores both. With several accounts and
// none chosen it returns the list instead.
func (s *Service) connectToken(ctx context.Context, token, account string, oauth *OAuthToken) (map[string]any, error) {
	if len(token) < 20 || len(token) > 4096 || strings.ContainsAny(token, " \r\n\t") {
		return nil, errors.New("paste the whole API token")
	}
	c := Cloud{Token: token}
	var accounts []cfAccount
	if e := s.cfResult(ctx, c, "GET", "/accounts?per_page=50", nil, &accounts); e != nil {
		return nil, errors.New("Cloudflare did not accept this token; it needs Account Settings Read")
	}
	if len(accounts) == 0 {
		return nil, errors.New("the token has no account access")
	}
	chosen := accounts[0]
	if len(accounts) > 1 {
		found := false
		for _, a := range accounts {
			if a.ID == account {
				chosen, found = a, true
			}
		}
		if !found {
			return map[string]any{"choose_account": accounts}, nil
		}
	}
	// API tokens have an ID (user or account owned); it doubles as the R2 access key ID.
	tokenID := ""
	if oauth == nil {
		var v struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if s.cfResult(ctx, c, "GET", "/user/tokens/verify", nil, &v) != nil {
			_ = s.cfResult(ctx, c, "GET", "/accounts/"+chosen.ID+"/tokens/verify", nil, &v)
		}
		if v.Status != "" && v.Status != "active" {
			return nil, errors.New("this token is " + v.Status)
		}
		tokenID = v.ID
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	cl := &s.Store.data.Cloud
	if cl.Account != "" && cl.Account != chosen.ID && (cl.Tunnel.ID != "" || len(cl.Domains) > 0) {
		return nil, errors.New("remove the Panel tunnel and game domains before switching Cloudflare account")
	}
	cl.Token, cl.TokenID, cl.OAuth, cl.Account, cl.AccountName = token, tokenID, oauth, chosen.ID, chosen.Name
	// R2 on this account uses keys derived from the token unless explicit keys were set.
	if cl.Storage.Provider == "" || cl.Storage.Provider == "r2" && cl.Storage.AccessKey == "" {
		cl.Storage.Provider, cl.Storage.Derived = "r2", tokenID != ""
	}
	if e := s.Store.save(); e != nil {
		return nil, errors.New("vault persistence failed")
	}
	s.caps.reset()
	return map[string]any{"connected": true, "account_name": chosen.Name}, nil
}

// capabilities probes, read-only, what the token may do; cached for a minute.
type capCache struct {
	mu   sync.Mutex
	at   time.Time
	key  string
	caps map[string]bool
}

func (c *capCache) reset() { c.mu.Lock(); c.at = time.Time{}; c.mu.Unlock() }
func (s *Service) capabilities(ctx context.Context, c Cloud) map[string]bool {
	key := c.Account + c.TokenID + fmt.Sprint(len(c.Token))
	s.caps.mu.Lock()
	if s.caps.key == key && time.Since(s.caps.at) < time.Minute {
		out := s.caps.caps
		s.caps.mu.Unlock()
		return out
	}
	s.caps.mu.Unlock()
	probe := map[string]string{"zones": "/zones?per_page=5", "tunnel": "/accounts/" + c.Account + "/cfd_tunnel?per_page=1", "r2": "/accounts/" + c.Account + "/r2/buckets?per_page=1"}
	out := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for k, p := range probe {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := s.cfCall(ctx, c, "GET", p, nil)
			mu.Lock()
			out[k] = e == nil
			mu.Unlock()
		}()
	}
	wg.Wait()
	s.caps.mu.Lock()
	s.caps.at, s.caps.key, s.caps.caps = time.Now(), key, out
	s.caps.mu.Unlock()
	return out
}

// OAuth (optional): authorization code with PKCE against a client registered on the account.
type oauthPending struct {
	verifier, actor, redirect string
	expires                   time.Time
}
type oauthState struct {
	mu sync.Mutex
	m  map[string]oauthPending
}
type oauthTokens struct {
	Access, Refresh string
	Expiry          time.Time
}

func randomURLToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func (s *Service) oauthStart(actor, redirect string) (string, error) {
	if s.OAuthClientID == "" {
		return "", errors.New("OAuth is not configured; set MCM_CF_OAUTH_CLIENT_ID")
	}
	state, verifier := randomURLToken(24), randomURLToken(48)
	sum := sha256.Sum256([]byte(verifier))
	s.oauth.mu.Lock()
	if s.oauth.m == nil {
		s.oauth.m = map[string]oauthPending{}
	}
	for k, p := range s.oauth.m {
		if time.Now().After(p.expires) {
			delete(s.oauth.m, k)
		}
	}
	s.oauth.m[state] = oauthPending{verifier: verifier, actor: actor, redirect: redirect, expires: time.Now().Add(10 * time.Minute)}
	s.oauth.mu.Unlock()
	q := url.Values{"response_type": {"code"}, "client_id": {s.OAuthClientID}, "redirect_uri": {redirect}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	if s.OAuthScopes != "" {
		q.Set("scope", s.OAuthScopes)
	}
	return cfOAuthAuth + "?" + q.Encode(), nil
}
func (s *Service) oauthExchange(ctx context.Context, form url.Values) (oauthTokens, error) {
	form.Set("client_id", s.OAuthClientID)
	req, e := http.NewRequestWithContext(ctx, "POST", cfOAuthToken, strings.NewReader(form.Encode()))
	if e != nil {
		return oauthTokens{}, e
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, e := s.httpClient().Do(req)
	if e != nil {
		return oauthTokens{}, errors.New("Cloudflare sign-in failed")
	}
	defer resp.Body.Close()
	var t struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t) != nil || t.Access == "" {
		return oauthTokens{}, fmt.Errorf("Cloudflare sign-in was rejected (HTTP %d)", resp.StatusCode)
	}
	if t.Expires <= 0 {
		t.Expires = 3600
	}
	return oauthTokens{Access: t.Access, Refresh: t.Refresh, Expiry: time.Now().Add(time.Duration(t.Expires) * time.Second)}, nil
}
func (s *Service) oauthFinish(ctx context.Context, actor, code, state, account string) (map[string]any, error) {
	s.oauth.mu.Lock()
	p, ok := s.oauth.m[state]
	delete(s.oauth.m, state)
	s.oauth.mu.Unlock()
	if !ok || p.actor != actor || time.Now().After(p.expires) || code == "" {
		return nil, errors.New("sign-in expired or was started by another user; try again")
	}
	tok, e := s.oauthExchange(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {p.redirect}, "code_verifier": {p.verifier}})
	if e != nil {
		return nil, e
	}
	return s.connectToken(ctx, tok.Access, account, &OAuthToken{Refresh: tok.Refresh, Expiry: tok.Expiry})
}

// dns is the manual record job (advanced form).
func (s *Service) dns(ctx context.Context, c Cloud, q map[string]any) (json.RawMessage, error) {
	zone := stringField(q, "zone")
	name := stringField(q, "name")
	kind := stringField(q, "type")
	content := stringField(q, "content")
	record := stringField(q, "record_id")
	if !cfID.MatchString(zone) || len(name) > 253 || name == "" {
		return nil, errors.New("zone ID and DNS name required")
	}
	path := "/zones/" + zone + "/dns_records"
	method := "POST"
	if record != "" {
		if !cfID.MatchString(record) {
			return nil, errors.New("invalid record ID")
		}
		path += "/" + record
		method = "PUT"
	}
	body := map[string]any{"name": name, "type": kind, "ttl": 300, "proxied": false}
	switch kind {
	case "A":
		if ip := net.ParseIP(content); ip == nil || ip.To4() == nil {
			return nil, errors.New("A requires IPv4")
		}
		body["content"] = content
	case "AAAA":
		if ip := net.ParseIP(content); ip == nil || ip.To4() != nil {
			return nil, errors.New("AAAA requires IPv6")
		}
		body["content"] = content
	case "CNAME":
		if content == "" {
			return nil, errors.New("CNAME target required")
		}
		body["content"] = content
	case "SRV":
		data, ok := q["data"].(map[string]any)
		if !ok {
			return nil, errors.New("SRV data required")
		}
		body["data"] = data
	default:
		return nil, errors.New("supported DNS types: A, AAAA, CNAME, SRV")
	}
	// Game records always use DNS only. Explicit web=true enables HTTP proxy for web records.
	if q["web"] == true && kind != "SRV" {
		body["proxied"] = true
	}
	return s.cloudflare(ctx, c, method, path, body)
}
