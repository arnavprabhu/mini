package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// OAuth endpoints and client identifiers (variables so tests can point at httptest servers).
var (
	codexClientID      = "app_EMoamEEZ73f0CkXaXp7hrann"
	codexAuthorizeURL  = "https://auth.openai.com/oauth/authorize"
	codexTokenURL      = "https://auth.openai.com/oauth/token"
	codexRedirectAddr  = "127.0.0.1:1455"
	codexRedirectURI   = "http://localhost:1455/auth/callback"
	codexOriginator    = "codex_cli_rs"
	codexClientVersion = "0.177.4"

	grokClientID        = "b1a00492-073a-47ea-816f-4c329264a828"
	grokDeviceAuthURL   = "https://auth.x.ai/oauth2/device/code"
	grokTokenURL        = "https://auth.x.ai/oauth2/token"
	grokScope           = "openid profile email offline_access grok-cli:access api:access"
	grokClientVersion   = "1.0.106"
	grokDefaultInterval = 5 * time.Second

	clineRefreshURL = "https://api.cline.bot/api/v1/auth/refresh"

	openBrowserFn = openBrowser
	oauthClock    = time.Now
)

// clineWorkOSPrefix is the bearer-token prefix Cline CLI uses for WorkOS OAuth tokens.
const clineWorkOSPrefix = "workos:"

// withClineWorkOSPrefix ensures a Cline OAuth access token carries the workos: prefix.
func withClineWorkOSPrefix(tok string) string {
	if tok == "" || strings.HasPrefix(tok, clineWorkOSPrefix) {
		return tok
	}
	return clineWorkOSPrefix + tok
}

// clineOAuthKey reports whether key is a Cline OAuth token rather than a plain API key.
func clineOAuthKey(key string) bool {
	return strings.HasPrefix(key, clineWorkOSPrefix)
}

// providerUsesOAuthKey reports whether cfg's provider/key uses an OAuth token that can be refreshed.
func providerUsesOAuthKey(p provider, cfg config) bool {
	if p.oauth {
		return true
	}
	return p.name == "clinepass" && (cfg.key == "" || clineOAuthKey(cfg.key))
}

// oauthToken holds the OAuth credentials for one subscription provider.
type oauthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
	AccountID    string `json:"account_id,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"` // unix seconds
}

// oauthMu serializes reads, refreshes and writes of OAuth tokens.
var oauthMu sync.Mutex

// authPath is the OAuth token store path (~/.config/mini/auth.json).
func authPath() string { return filepath.Join(homeDir(), ".config", "mini", "auth.json") }

// oauthReadAll reads ~/.config/mini/auth.json; a missing or invalid file returns an empty map.
func oauthReadAll() map[string]oauthToken {
	b, err := os.ReadFile(authPath())
	if err != nil {
		return map[string]oauthToken{}
	}
	var m map[string]oauthToken
	if json.Unmarshal(b, &m) != nil || m == nil {
		return map[string]oauthToken{}
	}
	return m
}

// oauthWriteAll writes ~/.config/mini/auth.json atomically with mode 0600.
func oauthWriteAll(m map[string]oauthToken) error {
	path := authPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	f, err := os.CreateTemp(dir, "auth-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// oauthSaveToken stores or updates a provider's OAuth token in ~/.config/mini/auth.json.
func oauthSaveToken(provName string, tok oauthToken) error {
	oauthMu.Lock()
	defer oauthMu.Unlock()
	m := oauthReadAll()
	m[provName] = tok
	return oauthWriteAll(m)
}

// oauthDeleteToken removes a provider's stored OAuth token from ~/.config/mini/auth.json.
func oauthDeleteToken(provName string) (bool, error) {
	oauthMu.Lock()
	defer oauthMu.Unlock()
	m := oauthReadAll()
	_, had := m[provName]
	if !had {
		return false, nil
	}
	delete(m, provName)
	return true, oauthWriteAll(m)
}

// oauthHasSavedToken reports whether provName has a token saved in ~/.config/mini/auth.json.
func oauthHasSavedToken(provName string) bool {
	oauthMu.Lock()
	defer oauthMu.Unlock()
	tok, ok := oauthReadAll()[provName]
	return ok && tok.AccessToken != ""
}

// oauthExternalPath returns the external CLI auth file path for an OAuth provider.
func oauthExternalPath(provName string) string {
	switch provName {
	case "codex":
		if dir := os.Getenv("CODEX_HOME"); dir != "" {
			return filepath.Join(dir, "auth.json")
		}
		return filepath.Join(homeDir(), ".codex", "auth.json")
	case "supergrok":
		return filepath.Join(homeDir(), ".grok", "auth.json")
	case "clinepass":
		return filepath.Join(homeDir(), ".cline", "data", "settings", "providers.json")
	}
	return ""
}

// parseClineProvidersToken extracts the newest valid Cline OAuth auth entry from
// ~/.cline/data/settings/providers.json (providers["cline-pass"] or providers["cline"]).
func parseClineProvidersToken(b []byte) (oauthToken, bool) {
	var file struct {
		Providers map[string]json.RawMessage `json:"providers"`
	}
	if json.Unmarshal(b, &file) != nil || len(file.Providers) == 0 {
		return oauthToken{}, false
	}
	var best oauthToken
	var bestExp int64
	found := false
	for _, name := range []string{"cline-pass", "cline"} {
		raw, ok := file.Providers[name]
		if !ok {
			continue
		}
		var entry struct {
			Settings struct {
				Auth json.RawMessage `json:"auth"`
			} `json:"settings"`
		}
		if json.Unmarshal(raw, &entry) != nil || len(entry.Settings.Auth) == 0 {
			continue
		}
		var auth struct {
			AccessToken  string          `json:"accessToken"`
			RefreshToken string          `json:"refreshToken"`
			AccountID    string          `json:"accountId"`
			ExpiresAt    json.RawMessage `json:"expiresAt"`
		}
		if json.Unmarshal(entry.Settings.Auth, &auth) != nil || auth.AccessToken == "" {
			continue
		}
		exp := parseUnixExpiry(auth.ExpiresAt)
		if exp == 0 {
			exp = jwtExpiry(auth.AccessToken)
		}
		if !found || exp > bestExp {
			best = oauthToken{
				AccessToken:  withClineWorkOSPrefix(auth.AccessToken),
				RefreshToken: auth.RefreshToken,
				AccountID:    auth.AccountID,
				ExpiresAt:    exp,
			}
			bestExp = exp
			found = true
		}
	}
	return best, found
}

// parseUnixExpiry parses a unix timestamp (seconds or milliseconds) or RFC3339 string.
func parseUnixExpiry(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		v := int64(n)
		if v > 1e12 { // milliseconds
			v /= 1000
		}
		return v
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// oauthExternalToken reads credentials from an external CLI auth file (~/.codex/auth.json or ~/.grok/auth.json).
func oauthExternalToken(provName string) (oauthToken, string, bool) {
	path := oauthExternalPath(provName)
	if path == "" {
		return oauthToken{}, "", false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return oauthToken{}, path, false
	}
	if provName == "clinepass" {
		tok, ok := parseClineProvidersToken(b)
		if !ok {
			return oauthToken{}, path, false
		}
		if tok.AccountID == "" {
			tok.AccountID = jwtAccountID(tok.AccessToken)
		}
		if tok.ExpiresAt == 0 {
			tok.ExpiresAt = jwtExpiry(strings.TrimPrefix(tok.AccessToken, clineWorkOSPrefix))
		}
		return tok, path, true
	}
	var payload struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		IDToken      string          `json:"id_token"`
		AccountID    string          `json:"account_id"`
		ExpiresAt    json.RawMessage `json:"expires_at"`
		Tokens       *struct {
			AccessToken  string          `json:"access_token"`
			RefreshToken string          `json:"refresh_token"`
			IDToken      string          `json:"id_token"`
			AccountID    string          `json:"account_id"`
			ExpiresAt    json.RawMessage `json:"expires_at"`
		} `json:"tokens"`
	}
	if json.Unmarshal(b, &payload) != nil {
		return oauthToken{}, path, false
	}
	tok := oauthToken{
		AccessToken:  payload.AccessToken,
		RefreshToken: payload.RefreshToken,
		IDToken:      payload.IDToken,
		AccountID:    payload.AccountID,
		ExpiresAt:    parseUnixExpiry(payload.ExpiresAt),
	}
	if payload.Tokens != nil && payload.Tokens.AccessToken != "" {
		tok.AccessToken = payload.Tokens.AccessToken
		tok.RefreshToken = payload.Tokens.RefreshToken
		tok.IDToken = payload.Tokens.IDToken
		tok.AccountID = payload.Tokens.AccountID
		if exp := parseUnixExpiry(payload.Tokens.ExpiresAt); exp > 0 {
			tok.ExpiresAt = exp
		}
	}
	if tok.AccessToken == "" && provName == "supergrok" {
		// grok CLI stores ~/.grok/auth.json as a map keyed by "<oidc_issuer>::<client_id>"
		// with the bearer token under "key".
		var entries map[string]struct {
			Key          string          `json:"key"`
			AccessToken  string          `json:"access_token"`
			RefreshToken string          `json:"refresh_token"`
			IDToken      string          `json:"id_token"`
			ExpiresAt    json.RawMessage `json:"expires_at"`
			OIDCIssuer   string          `json:"oidc_issuer"`
			OIDCClientID string          `json:"oidc_client_id"`
		}
		if json.Unmarshal(b, &entries) == nil {
			pick := func(eKey string) bool {
				e, ok := entries[eKey]
				if !ok {
					return false
				}
				at := e.Key
				if at == "" {
					at = e.AccessToken
				}
				if at == "" {
					return false
				}
				tok = oauthToken{
					AccessToken:  at,
					RefreshToken: e.RefreshToken,
					IDToken:      e.IDToken,
					ExpiresAt:    parseUnixExpiry(e.ExpiresAt),
				}
				return true
			}
			if !pick("https://auth.x.ai::" + grokClientID) {
				for k, e := range entries {
					if strings.HasPrefix(k, "https://auth.x.ai::") || e.OIDCIssuer == "https://auth.x.ai" {
						if pick(k) {
							break
						}
					}
				}
			}
		}
	}
	if tok.AccessToken == "" {
		return oauthToken{}, path, false
	}
	if tok.AccountID == "" {
		tok.AccountID = jwtAccountID(tok.AccessToken, tok.IDToken)
	}
	if tok.ExpiresAt == 0 {
		tok.ExpiresAt = jwtExpiry(tok.AccessToken)
	}
	return tok, path, true
}

// oauthGetToken returns the OAuth token for provName from mini's store or an external CLI store.
// For clinepass (which only saves refreshed tokens from external CLI auth), a fresher external
// login in ~/.cline/data/settings/providers.json takes precedence over an older saved token.
func oauthGetToken(provName string) (oauthToken, bool) {
	oauthMu.Lock()
	tok, ok := oauthReadAll()[provName]
	oauthMu.Unlock()
	if ok && tok.AccessToken != "" {
		if provName == "clinepass" {
			tok.AccessToken = withClineWorkOSPrefix(tok.AccessToken)
			if ext, _, extOK := oauthExternalToken(provName); extOK && ext.AccessToken != "" {
				tokExp := tok.ExpiresAt
				if tokExp == 0 {
					tokExp = jwtExpiry(tok.AccessToken)
				}
				extExp := ext.ExpiresAt
				if extExp == 0 {
					extExp = jwtExpiry(ext.AccessToken)
				}
				if tokExp > 0 && extExp > tokExp {
					return ext, true
				}
			}
		}
		return tok, true
	}
	ext, _, ok := oauthExternalToken(provName)
	return ext, ok
}

// jwtClaims decodes the payload JSON of a JWT without verifying its signature.
func jwtClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return nil
	}
	return claims
}

// jwtAccountID extracts chatgpt_account_id from one or more JWTs.
func jwtAccountID(tokens ...string) string {
	for _, t := range tokens {
		claims := jwtClaims(t)
		if claims == nil {
			continue
		}
		if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			if id, _ := auth["chatgpt_account_id"].(string); id != "" {
				return id
			}
		}
		for _, k := range []string{"chatgpt_account_id", "account_id"} {
			if id, _ := claims[k].(string); id != "" {
				return id
			}
		}
	}
	return ""
}

// jwtExpiry extracts the exp claim (unix seconds) from a JWT, or 0.
func jwtExpiry(token string) int64 {
	claims := jwtClaims(token)
	if claims == nil {
		return 0
	}
	if exp, ok := claims["exp"].(float64); ok && exp > 0 {
		return int64(exp)
	}
	return 0
}

// oauthCanRefresh reports whether provName has a refresh token available.
func oauthCanRefresh(provName string) bool {
	tok, ok := oauthGetToken(provName)
	return ok && tok.RefreshToken != ""
}

// oauthEnsureToken returns a valid access token and account ID for cfg, refreshing if needed.
func oauthEnsureToken(ctx context.Context, cfg config, forceRefresh bool) (string, string, error) {
	p, ok := provBuiltin(cfg.provider)
	if !ok || (!p.oauth && p.name != "clinepass") {
		return cfg.key, "", nil
	}
	if p.name == "clinepass" && cfg.key != "" && !clineOAuthKey(cfg.key) {
		// Plain ClinePass API keys are sent as-is and never refreshed or prefixed.
		return cfg.key, "", nil
	}
	tok, found := oauthGetToken(cfg.provider)
	if !found {
		if cfg.key != "" {
			return cfg.key, jwtAccountID(cfg.key), nil
		}
		return "", "", provNoKeyErr(p)
	}
	exp := tok.ExpiresAt
	if exp == 0 {
		exp = jwtExpiry(tok.AccessToken)
	}
	now := oauthClock().Unix()
	expired := exp > 0 && now >= exp
	needsRefresh := forceRefresh || (exp > 0 && now >= exp-60)
	if needsRefresh && tok.RefreshToken != "" {
		refreshed, err := oauthRefreshToken(ctx, cfg.provider, tok)
		if err == nil {
			_ = oauthSaveToken(cfg.provider, refreshed)
			tok = refreshed
		} else if forceRefresh || expired {
			return "", "", fmt.Errorf("%s token refresh failed (%v); run /login %s", cfg.provider, err, cfg.provider)
		}
	}
	acct := tok.AccountID
	if acct == "" {
		acct = jwtAccountID(tok.AccessToken, tok.IDToken)
	}
	access := tok.AccessToken
	if p.name == "clinepass" {
		access = withClineWorkOSPrefix(access)
	}
	return access, acct, nil
}

// oauthTokenResp is the standard OAuth 2.0 token response.
type oauthTokenResp struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

// oauthPostToken posts a form-encoded token request and decodes the response.
func oauthPostToken(ctx context.Context, endpoint string, form url.Values) (oauthTokenResp, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthTokenResp{}, 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mini/"+version)
	resp, err := apiClient.Do(req)
	if err != nil {
		return oauthTokenResp{}, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return oauthTokenResp{}, resp.StatusCode, err
	}
	var tr oauthTokenResp
	_ = json.Unmarshal(body, &tr)
	if resp.StatusCode != 200 && tr.Error == "" {
		tr.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, clip(strings.TrimSpace(string(body)), 200))
	}
	return tr, resp.StatusCode, nil
}

// clineRefreshToken exchanges a Cline WorkOS refresh token for a fresh access token.
// The refresh endpoint returns accessToken without the workos: prefix used for API requests.
func clineRefreshToken(ctx context.Context, cur oauthToken) (oauthToken, error) {
	payload, err := json.Marshal(map[string]string{
		"refreshToken": cur.RefreshToken,
		"grantType":    "refresh_token",
	})
	if err != nil {
		return oauthToken{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, clineRefreshURL, bytes.NewReader(payload))
	if err != nil {
		return oauthToken{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mini/"+version)
	resp, err := apiClient.Do(req)
	if err != nil {
		return oauthToken{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return oauthToken{}, err
	}
	var cr struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
		Data    struct {
			AccessToken  string          `json:"accessToken"`
			RefreshToken string          `json:"refreshToken"`
			ExpiresAt    json.RawMessage `json:"expiresAt"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &cr)
	if resp.StatusCode != 200 || cr.Data.AccessToken == "" {
		msg := cr.Message
		if cr.Error != nil {
			if s, ok := cr.Error.(string); ok && s != "" {
				msg = s
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, clip(strings.TrimSpace(string(body)), 200))
		}
		return oauthToken{}, fmt.Errorf("ClinePass token refresh failed: %s", msg)
	}
	next := oauthToken{
		AccessToken:  withClineWorkOSPrefix(cr.Data.AccessToken),
		RefreshToken: cr.Data.RefreshToken,
		AccountID:    cur.AccountID,
		IDToken:      cur.IDToken,
		ExpiresAt:    parseUnixExpiry(cr.Data.ExpiresAt),
	}
	if next.RefreshToken == "" {
		next.RefreshToken = cur.RefreshToken
	}
	if next.ExpiresAt == 0 {
		next.ExpiresAt = jwtExpiry(strings.TrimPrefix(next.AccessToken, clineWorkOSPrefix))
	}
	return next, nil
}

// oauthRefreshToken exchanges a refresh token for a fresh access token.
func oauthRefreshToken(ctx context.Context, provName string, cur oauthToken) (oauthToken, error) {
	if provName == "clinepass" {
		return clineRefreshToken(ctx, cur)
	}
	var endpoint, clientID string
	switch provName {
	case "codex":
		endpoint, clientID = codexTokenURL, codexClientID
	case "supergrok":
		endpoint, clientID = grokTokenURL, grokClientID
	default:
		return oauthToken{}, fmt.Errorf("provider %s does not support OAuth refresh", provName)
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"refresh_token": {cur.RefreshToken},
	}
	tr, status, err := oauthPostToken(ctx, endpoint, form)
	if err != nil {
		return oauthToken{}, err
	}
	if status != 200 || tr.AccessToken == "" {
		msg := tr.Error
		if tr.ErrorDesc != "" {
			msg += ": " + tr.ErrorDesc
		}
		return oauthToken{}, errors.New(msg)
	}
	next := oauthToken{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		IDToken:      tr.IDToken,
		AccountID:    cur.AccountID,
	}
	if next.RefreshToken == "" {
		next.RefreshToken = cur.RefreshToken
	}
	if next.IDToken == "" {
		next.IDToken = cur.IDToken
	}
	if tr.ExpiresIn > 0 {
		next.ExpiresAt = oauthClock().Unix() + tr.ExpiresIn
	} else {
		next.ExpiresAt = jwtExpiry(next.AccessToken)
	}
	if acct := jwtAccountID(next.AccessToken, next.IDToken); acct != "" {
		next.AccountID = acct
	}
	return next, nil
}

// pkcePair generates a PKCE code_verifier, S256 code_challenge, and random state.
func pkcePair() (verifier, challenge, state string, err error) {
	vb := make([]byte, 32)
	if _, err = rand.Read(vb); err != nil {
		return "", "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(vb)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	sb := make([]byte, 16)
	if _, err = rand.Read(sb); err != nil {
		return "", "", "", err
	}
	state = hex.EncodeToString(sb)
	return verifier, challenge, state, nil
}

// codexBuildAuthURL constructs the OpenAI Codex OAuth PKCE authorization URL.
func codexBuildAuthURL(challenge, state string) string {
	q := url.Values{
		"response_type":              {"code"},
		"client_id":                  {codexClientID},
		"redirect_uri":               {codexRedirectURI},
		"scope":                      {"openid profile email offline_access"},
		"code_challenge":             {challenge},
		"code_challenge_method":      {"S256"},
		"id_token_add_organizations": {"true"},
		"codex_cli_simplified_flow":  {"true"},
		"state":                      {state},
		"originator":                 {codexOriginator},
	}
	return codexAuthorizeURL + "?" + q.Encode()
}

// parseAuthCallback extracts the authorization code from a pasted redirect URL or raw code.
func parseAuthCallback(raw, wantState string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty callback input")
	}
	if strings.Contains(raw, "://") || strings.Contains(raw, "code=") {
		u, err := url.Parse(raw)
		if err == nil {
			q := u.Query()
			if errMsg := q.Get("error"); errMsg != "" {
				if desc := q.Get("error_description"); desc != "" {
					return "", fmt.Errorf("%s: %s", errMsg, desc)
				}
				return "", errors.New(errMsg)
			}
			if st := q.Get("state"); wantState != "" && st != "" && st != wantState {
				return "", errors.New("OAuth state mismatch")
			}
			if code := q.Get("code"); code != "" {
				return code, nil
			}
		}
	}
	return raw, nil
}

// codexExchangeCode exchanges an authorization code for Codex OAuth tokens.
func codexExchangeCode(ctx context.Context, code, verifier string) (oauthToken, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {codexClientID},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {codexRedirectURI},
	}
	tr, status, err := oauthPostToken(ctx, codexTokenURL, form)
	if err != nil {
		return oauthToken{}, err
	}
	if status != 200 || tr.AccessToken == "" {
		msg := tr.Error
		if tr.ErrorDesc != "" {
			msg += ": " + tr.ErrorDesc
		}
		return oauthToken{}, fmt.Errorf("token exchange failed: %s", msg)
	}
	tok := oauthToken{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		IDToken:      tr.IDToken,
		AccountID:    jwtAccountID(tr.AccessToken, tr.IDToken),
	}
	if tr.ExpiresIn > 0 {
		tok.ExpiresAt = oauthClock().Unix() + tr.ExpiresIn
	} else {
		tok.ExpiresAt = jwtExpiry(tok.AccessToken)
	}
	return tok, nil
}

// codexOAuthWait listens on ln for the OAuth callback, validates state, and exchanges the code.
func codexOAuthWait(ctx context.Context, ln net.Listener, out io.Writer, verifier, state, authURL string) (oauthToken, error) {
	type cbResult struct {
		code string
		err  error
	}
	ch := make(chan cbResult, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			msg := e
			if d := q.Get("error_description"); d != "" {
				msg += ": " + d
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, "<html><body><h2>Sign-in failed</h2><p>%s</p></body></html>", msg)
			select {
			case ch <- cbResult{err: errors.New(msg)}:
			default:
			}
			return
		}
		if q.Get("state") != state {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, "<html><body><h2>State mismatch</h2></body></html>")
			select {
			case ch <- cbResult{err: errors.New("OAuth state mismatch")}:
			default:
			}
			return
		}
		code := q.Get("code")
		if code == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><body><h2>Signed in to mini</h2><p>You can close this tab and return to your terminal.</p></body></html>")
		select {
		case ch <- cbResult{code: code}:
		default:
		}
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	fmt.Fprintf(out, "Opening browser for ChatGPT Sub sign-in...\nIf it does not open, visit:\n  %s\n", authURL)
	_ = openBrowserFn(authURL)
	uiWait("waiting for browser sign-in")
	defer uiWait("")

	select {
	case <-ctx.Done():
		return oauthToken{}, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return oauthToken{}, res.err
		}
		return codexExchangeCode(ctx, res.code, verifier)
	}
}

// codexOAuthLogin runs the ChatGPT/Codex browser OAuth PKCE flow with loopback callback.
// If the loopback port cannot be bound and promptFn is non-nil, it falls back to pasting the redirect URL.
func codexOAuthLogin(ctx context.Context, out io.Writer, promptFn func(string) (string, bool)) (oauthToken, error) {
	verifier, challenge, state, err := pkcePair()
	if err != nil {
		return oauthToken{}, err
	}
	authURL := codexBuildAuthURL(challenge, state)

	ln, lerr := net.Listen("tcp", codexRedirectAddr)
	if lerr != nil {
		if promptFn == nil {
			return oauthToken{}, fmt.Errorf("listen %s: %w", codexRedirectAddr, lerr)
		}
		fmt.Fprintf(out, "Open this URL to sign in with ChatGPT Sub:\n  %s\n", authURL)
		_ = openBrowserFn(authURL)
		raw, ok := promptFn("paste the redirect URL (or code): ")
		if !ok {
			return oauthToken{}, context.Canceled
		}
		code, err := parseAuthCallback(raw, state)
		if err != nil {
			return oauthToken{}, err
		}
		return codexExchangeCode(ctx, code, verifier)
	}
	return codexOAuthWait(ctx, ln, out, verifier, state, authURL)
}

// grokDeviceLogin runs xAI's RFC 8628 device authorization flow for SuperGrok.
func grokDeviceLogin(ctx context.Context, out io.Writer) (oauthToken, error) {
	form := url.Values{
		"client_id": {grokClientID},
		"scope":     {grokScope},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, grokDeviceAuthURL, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthToken{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mini/"+version)
	resp, err := apiClient.Do(req)
	if err != nil {
		return oauthToken{}, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	if err != nil {
		return oauthToken{}, err
	}
	if resp.StatusCode != 200 {
		return oauthToken{}, fmt.Errorf("SuperGrok device auth failed (HTTP %d): %s", resp.StatusCode, clip(strings.TrimSpace(string(body)), 200))
	}
	var dc struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	if err := json.Unmarshal(body, &dc); err != nil {
		return oauthToken{}, err
	}
	if dc.DeviceCode == "" || dc.UserCode == "" {
		return oauthToken{}, errors.New("SuperGrok device auth returned an incomplete response")
	}
	openURL := dc.VerificationURIComplete
	if openURL == "" {
		openURL = dc.VerificationURI
	}
	fmt.Fprintf(out, "Sign in to SuperGrok:\n  open: %s\n  code: %s\n", dc.VerificationURI, dc.UserCode)
	if openURL != "" {
		_ = openBrowserFn(openURL)
	}
	uiWait("waiting for SuperGrok sign-in")
	defer uiWait("")

	interval := time.Duration(dc.Interval) * time.Second
	if interval <= 0 {
		interval = grokDefaultInterval
	}
	deadline := time.Time{}
	if dc.ExpiresIn > 0 {
		deadline = oauthClock().Add(time.Duration(dc.ExpiresIn) * time.Second)
	}
	for {
		if !deadline.IsZero() && oauthClock().After(deadline) {
			return oauthToken{}, errors.New("SuperGrok sign-in timed out")
		}
		select {
		case <-ctx.Done():
			return oauthToken{}, ctx.Err()
		case <-time.After(interval):
		}
		pollForm := url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"client_id":   {grokClientID},
			"device_code": {dc.DeviceCode},
		}
		tr, status, err := oauthPostToken(ctx, grokTokenURL, pollForm)
		if err != nil {
			return oauthToken{}, err
		}
		if status == 200 && tr.AccessToken != "" {
			tok := oauthToken{
				AccessToken:  tr.AccessToken,
				RefreshToken: tr.RefreshToken,
				IDToken:      tr.IDToken,
			}
			if tr.ExpiresIn > 0 {
				tok.ExpiresAt = oauthClock().Unix() + tr.ExpiresIn
			} else {
				tok.ExpiresAt = jwtExpiry(tok.AccessToken)
			}
			return tok, nil
		}
		switch tr.Error {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 5 * time.Second
			continue
		case "expired_token":
			return oauthToken{}, errors.New("SuperGrok sign-in code expired")
		case "access_denied":
			return oauthToken{}, errors.New("SuperGrok sign-in was denied")
		default:
			msg := tr.Error
			if tr.ErrorDesc != "" {
				msg += ": " + tr.ErrorDesc
			}
			return oauthToken{}, fmt.Errorf("SuperGrok sign-in failed: %s", msg)
		}
	}
}

// openBrowser opens rawURL in the user's default browser without blocking.
func openBrowser(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}
