package oauth21

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Executor abstracts *sql.DB / *sql.Tx / custom queriers across all Tokeny apps.
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// DBAdapter bridges an application's dual-engine (SQLite/MySQL/Postgres) database handle.
type DBAdapter struct {
	Read  func(ctx context.Context) Executor
	Write func(ctx context.Context) Executor
	Tx    func(ctx context.Context, fn func(ctx context.Context, exec Executor) error) error
	// Rebind optionally rewrites `?` placeholders (needed only for Postgres).
	Rebind func(query string) string
}

func (a DBAdapter) q(query string) string {
	if a.Rebind != nil {
		return a.Rebind(query)
	}
	return query
}

// ScopeInfo defines a single OAuth scope and its Chinese user-facing description.
type ScopeInfo struct {
	Name        string
	Description string
}

// WorkspaceOption represents a workspace selectable by the user on the consent page.
type WorkspaceOption struct {
	ID   string
	Name string
	Kind string // "personal" | "team"
	Role string
}

// UserSession describes the logged-in browser user visiting /oauth/authorize.
type UserSession struct {
	TenantID    string
	UserID      string
	DisplayName string
	Email       string
	Workspaces  []WorkspaceOption
}

// TokenRecord is returned when validating an OAuth 2.1 Bearer access token.
type TokenRecord struct {
	TokenID     string
	FamilyID    string
	ClientID    string
	TenantID    string
	UserID      string
	WorkspaceID string
	Scopes      []string
	Resource    string
	ExpiresAtMs int64
}

// Config configures an application's OAuth 2.1 Authorization Server.
type Config struct {
	Prefix           string // e.g. "dfg", "ig", "phg", "lg", "tkg"
	AppName          string // e.g. "事格 TaskGrid"
	AccentColor      string // e.g. "#6366f1"
	SupportedScopes  []ScopeInfo
	DefaultScopes    []string
	DB               DBAdapter
	OriginFunc       func(r *http.Request) string
	UseHostCookies   func(r *http.Request) bool
	SSOEnabled       func() bool
	SSOLoginPath     string // optional external SSO login path
	LocalLoginPath   string // default "/"
	ResolveUser      func(r *http.Request) (*UserSession, error)
	VerifyWorkspace  func(ctx context.Context, user *UserSession, workspaceID string) (bool, error)
	AccessTokenTTL   time.Duration // default 1h
	RefreshTokenTTL  time.Duration // default 30d
	AuthCodeTTL      time.Duration // default 60s
}

// Server implements RFC 9728, RFC 8414, RFC 7591 (DCR), OAuth 2.1 + PKCE S256,
// Refresh Token Rotation with replay family revocation, and RFC 7009 Revocation.
type Server struct {
	cfg             Config
	clientsTable    string
	codesTable      string
	tokensTable     string
	scopeMap        map[string]ScopeInfo
	scopeNames      []string
	defaultScopeStr string
	accessTTL       time.Duration
	refreshTTL      time.Duration
	codeTTL         time.Duration
}

var (
	reCustomScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]{1,31}$`)
	forbiddenURISchemes = map[string]bool{
		"javascript": true,
		"data":       true,
		"vbscript":   true,
		"file":       true,
		"blob":       true,
		"about":      true,
	}
)

// NewServer creates a configured OAuth 2.1 Server instance.
func NewServer(cfg Config) *Server {
	if cfg.LocalLoginPath == "" {
		cfg.LocalLoginPath = "/"
	}
	if cfg.AccentColor == "" {
		cfg.AccentColor = "#4f46e5"
	}
	if cfg.AccessTokenTTL <= 0 {
		cfg.AccessTokenTTL = time.Hour
	}
	if cfg.RefreshTokenTTL <= 0 {
		cfg.RefreshTokenTTL = 30 * 24 * time.Hour
	}
	if cfg.AuthCodeTTL <= 0 {
		cfg.AuthCodeTTL = 60 * time.Second
	}
	scopeMap := make(map[string]ScopeInfo, len(cfg.SupportedScopes))
	scopeNames := make([]string, 0, len(cfg.SupportedScopes))
	for _, sc := range cfg.SupportedScopes {
		scopeMap[sc.Name] = sc
		scopeNames = append(scopeNames, sc.Name)
	}
	if len(cfg.DefaultScopes) == 0 {
		cfg.DefaultScopes = scopeNames
	}
	p := cfg.Prefix
	return &Server{
		cfg:             cfg,
		clientsTable:    p + "_oauth_clients",
		codesTable:      p + "_oauth_codes",
		tokensTable:     p + "_oauth_tokens",
		scopeMap:        scopeMap,
		scopeNames:      scopeNames,
		defaultScopeStr: strings.Join(cfg.DefaultScopes, " "),
		accessTTL:       cfg.AccessTokenTTL,
		refreshTTL:      cfg.RefreshTokenTTL,
		codeTTL:         cfg.AuthCodeTTL,
	}
}

// AccessTokenPrefix returns `<prefix>_oa_`.
func (s *Server) AccessTokenPrefix() string {
	return s.cfg.Prefix + "_oa_"
}

// Origin resolves canonical public origin (scheme://host) without trailing slash.
func (s *Server) Origin(r *http.Request) string {
	if s.cfg.OriginFunc != nil {
		if orig := strings.TrimRight(strings.TrimSpace(s.cfg.OriginFunc(r)), "/"); orig != "" {
			return orig
		}
	}
	scheme := "http"
	if r != nil {
		if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
			scheme = "https"
		}
		if r.Host != "" {
			return scheme + "://" + r.Host
		}
	}
	return "http://127.0.0.1"
}

// SetMCPCORSHeaders applies standard CORS headers for MCP & OAuth machine endpoints.
func SetMCPCORSHeaders(w http.ResponseWriter, r *http.Request) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Add("Vary", "Origin")
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, MCP-Protocol-Version, Mcp-Session-Id, Last-Event-ID, X-Request-Id")
	w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id")
}

// WriteMCPChallengeHeader sets the RFC 9728 WWW-Authenticate Bearer header on 401 responses.
func (s *Server) WriteMCPChallengeHeader(w http.ResponseWriter, r *http.Request) {
	SetMCPCORSHeaders(w, r)
	origin := s.Origin(r)
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(
		`Bearer realm="%s/mcp", resource_metadata="%s/.well-known/oauth-protected-resource", scope="%s"`,
		origin, origin, s.defaultScopeStr,
	))
}

// HandleProtectedResourceMetadata serves RFC 9728 /.well-known/oauth-protected-resource[/mcp].
func (s *Server) HandleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	SetMCPCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	origin := s.Origin(r)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"resource":                 origin + "/mcp",
		"authorization_servers":    []string{origin},
		"scopes_supported":         s.scopeNames,
		"bearer_methods_supported": []string{"header"},
		"resource_documentation":   origin,
	})
}

// HandleAuthorizationServerMetadata serves RFC 8414 /.well-known/oauth-authorization-server and OIDC compat.
func (s *Server) HandleAuthorizationServerMetadata(w http.ResponseWriter, r *http.Request) {
	SetMCPCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	origin := s.Origin(r)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                origin,
		"authorization_endpoint":                origin + "/oauth/authorize",
		"token_endpoint":                        origin + "/oauth/token",
		"registration_endpoint":                 origin + "/oauth/register",
		"revocation_endpoint":                   origin + "/oauth/revoke",
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"query"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"},
		"scopes_supported":                      s.scopeNames,
	})
}

// HandleRegister implements RFC 7591 Dynamic Client Registration (POST /oauth/register).
func (s *Server) HandleRegister(w http.ResponseWriter, r *http.Request) {
	SetMCPCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST required")
		return
	}
	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		Scope                   string   `json:"scope"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "malformed JSON body")
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 20 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris must contain 1 to 20 entries")
		return
	}
	cleanRedirects := make([]string, 0, len(req.RedirectURIs))
	for _, rawURI := range req.RedirectURIs {
		u := strings.TrimSpace(rawURI)
		if err := validateRedirectURI(u); err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return
		}
		cleanRedirects = append(cleanRedirects, u)
	}

	clientName := strings.TrimSpace(req.ClientName)
	if clientName == "" {
		clientName = "OAuth Client"
	}
	if len([]rune(clientName)) > 120 {
		clientName = string([]rune(clientName)[:120])
	}

	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	switch authMethod {
	case "none", "client_secret_post", "client_secret_basic":
	default:
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported token_endpoint_auth_method")
		return
	}

	grantTypes := req.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	}
	for _, gt := range grantTypes {
		if gt != "authorization_code" && gt != "refresh_token" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported grant_type: "+gt)
			return
		}
	}
	responseTypes := req.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}
	for _, rt := range responseTypes {
		if rt != "code" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "only response_type=code is supported")
			return
		}
	}

	reqScopes := s.normalizeScopes(req.Scope)
	scopeStr := strings.Join(reqScopes, " ")

	clientID := s.cfg.Prefix + "_cid_" + randomHex(12)
	clientSecret := ""
	clientSecretHash := ""
	if authMethod != "none" {
		clientSecret = s.cfg.Prefix + "_cs_" + randomHex(16)
		clientSecretHash = sha256Hex(clientSecret)
	}
	redirectsJSON, _ := json.Marshal(cleanRedirects)
	grantsJoined := strings.Join(grantTypes, " ")
	nowMs := time.Now().UnixMilli()

	_, err := s.cfg.DB.Write(r.Context()).ExecContext(r.Context(),
		s.cfg.DB.q(fmt.Sprintf(
			`INSERT INTO %s (client_id, client_secret_hash, client_name, redirect_uris, grant_types, token_endpoint_auth_method, scope, created_at_ms)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, s.clientsTable)),
		clientID, clientSecretHash, clientName, string(redirectsJSON), grantsJoined, authMethod, scopeStr, nowMs,
	)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to register oauth client")
		return
	}

	resp := map[string]any{
		"client_id":                  clientID,
		"client_id_issued_at":        nowMs / 1000,
		"client_name":                clientName,
		"redirect_uris":              cleanRedirects,
		"grant_types":                grantTypes,
		"response_types":             responseTypes,
		"token_endpoint_auth_method": authMethod,
		"scope":                      scopeStr,
	}
	if clientSecret != "" {
		resp["client_secret"] = clientSecret
		resp["client_secret_expires_at"] = 0
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(resp)
}

type clientRecord struct {
	ClientID     string
	SecretHash   string
	ClientName   string
	RedirectURIs []string
	GrantTypes   string
	AuthMethod   string
	Scope        string
}

func (s *Server) loadClient(ctx context.Context, clientID string) (*clientRecord, error) {
	if strings.TrimSpace(clientID) == "" {
		return nil, sql.ErrNoRows
	}
	var rec clientRecord
	var redirectsRaw string
	err := s.cfg.DB.Read(ctx).QueryRowContext(ctx,
		s.cfg.DB.q(fmt.Sprintf(
			`SELECT client_id, client_secret_hash, client_name, redirect_uris, grant_types, token_endpoint_auth_method, scope
			 FROM %s WHERE client_id = ?`, s.clientsTable)),
		clientID,
	).Scan(&rec.ClientID, &rec.SecretHash, &rec.ClientName, &redirectsRaw, &rec.GrantTypes, &rec.AuthMethod, &rec.Scope)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(redirectsRaw), &rec.RedirectURIs)
	return &rec, nil
}

// HandleAuthorize serves GET & POST /oauth/authorize (OAuth 2.1 + PKCE S256).
func (s *Server) HandleAuthorize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action *; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")

	switch r.Method {
	case http.MethodGet:
		s.handleAuthorizeGET(w, r)
	case http.MethodPost:
		s.handleAuthorizePOST(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAuthorizeGET(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))
	responseType := strings.TrimSpace(q.Get("response_type"))
	state := q.Get("state")
	scopeRaw := strings.TrimSpace(q.Get("scope"))
	codeChallenge := strings.TrimSpace(q.Get("code_challenge"))
	codeChallengeMethod := strings.TrimSpace(q.Get("code_challenge_method"))
	resource := strings.TrimSpace(q.Get("resource"))

	client, err := s.loadClient(r.Context(), clientID)
	if err != nil {
		s.renderErrorPage(w, http.StatusBadRequest, "无效的 OAuth 客户端", "未找到对应的 client_id，请重新发起客户端注册。")
		return
	}
	if redirectURI == "" && len(client.RedirectURIs) == 1 {
		redirectURI = client.RedirectURIs[0]
	}
	if !matchRegisteredRedirectURI(redirectURI, client.RedirectURIs) {
		s.renderErrorPage(w, http.StatusBadRequest, "无效的回调地址", "redirect_uri 与客户端注册信息不匹配，已拒绝本次授权请求。")
		return
	}
	if responseType != "code" {
		redirectOAuthError(w, r, redirectURI, "unsupported_response_type", "only response_type=code is supported", state)
		return
	}
	if codeChallengeMethod != "S256" || len(codeChallenge) < 43 || len(codeChallenge) > 128 {
		redirectOAuthError(w, r, redirectURI, "invalid_request", "PKCE S256 code_challenge is required", state)
		return
	}
	if resource != "" && !s.validResource(r, resource) {
		redirectOAuthError(w, r, redirectURI, "invalid_target", "resource indicator does not match this server", state)
		return
	}

	user, uerr := s.cfg.ResolveUser(r)
	if uerr != nil || user == nil || user.UserID == "" {
		nextURL := r.URL.RequestURI()
		if s.cfg.SSOEnabled != nil && s.cfg.SSOEnabled() && s.cfg.SSOLoginPath != "" {
			http.Redirect(w, r, s.cfg.SSOLoginPath+"?next="+url.QueryEscape(nextURL), http.StatusFound)
			return
		}
		sep := "?"
		if strings.Contains(s.cfg.LocalLoginPath, "?") {
			sep = "&"
		}
		http.Redirect(w, r, s.cfg.LocalLoginPath+sep+"next="+url.QueryEscape(nextURL), http.StatusFound)
		return
	}

	if len(user.Workspaces) == 0 {
		s.renderErrorPage(w, http.StatusForbidden, "没有可授权的工作空间", "当前账号下暂无可用工作空间，请先进入应用创建或加入空间后再试。")
		return
	}

	scopes := s.normalizeScopes(scopeRaw)
	csrfToken := randomHex(24)
	s.setCSRFCookie(w, r, csrfToken)
	s.renderConsentPage(w, client, user, scopes, redirectURI, state, codeChallenge, codeChallengeMethod, resource, csrfToken)
}

func (s *Server) handleAuthorizePOST(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderErrorPage(w, http.StatusBadRequest, "请求格式错误", "无法解析授权提交表单。")
		return
	}
	csrfCookie := s.readCSRFCookie(r)
	csrfForm := strings.TrimSpace(r.PostForm.Get("csrf_token"))
	s.clearCSRFCookie(w, r)
	if csrfCookie == "" || csrfForm == "" || subtle.ConstantTimeCompare([]byte(csrfCookie), []byte(csrfForm)) != 1 {
		s.renderErrorPage(w, http.StatusForbidden, "授权校验失败", "页面已过期或 CSRF 校验失败，请重新从客户端发起授权。")
		return
	}

	clientID := strings.TrimSpace(r.PostForm.Get("client_id"))
	redirectURI := strings.TrimSpace(r.PostForm.Get("redirect_uri"))
	state := r.PostForm.Get("state")
	scopeRaw := strings.TrimSpace(r.PostForm.Get("scope"))
	codeChallenge := strings.TrimSpace(r.PostForm.Get("code_challenge"))
	codeChallengeMethod := strings.TrimSpace(r.PostForm.Get("code_challenge_method"))
	resource := strings.TrimSpace(r.PostForm.Get("resource"))
	workspaceID := strings.TrimSpace(r.PostForm.Get("workspace_id"))
	decision := strings.TrimSpace(r.PostForm.Get("decision"))

	client, err := s.loadClient(r.Context(), clientID)
	if err != nil || !matchRegisteredRedirectURI(redirectURI, client.RedirectURIs) {
		s.renderErrorPage(w, http.StatusBadRequest, "无效的授权请求", "客户端标识或回调地址不匹配。")
		return
	}
	if codeChallengeMethod != "S256" || len(codeChallenge) < 43 || len(codeChallenge) > 128 {
		redirectOAuthError(w, r, redirectURI, "invalid_request", "PKCE S256 required", state)
		return
	}
	if resource != "" && !s.validResource(r, resource) {
		redirectOAuthError(w, r, redirectURI, "invalid_target", "invalid resource", state)
		return
	}
	if decision != "approve" {
		redirectOAuthError(w, r, redirectURI, "access_denied", "user denied authorization", state)
		return
	}

	user, uerr := s.cfg.ResolveUser(r)
	if uerr != nil || user == nil || user.UserID == "" {
		s.renderErrorPage(w, http.StatusUnauthorized, "登录态已失效", "请重新登录后再次确认授权。")
		return
	}

	if workspaceID == "" && len(user.Workspaces) > 0 {
		workspaceID = user.Workspaces[0].ID
	}
	allowed := false
	if s.cfg.VerifyWorkspace != nil {
		allowed, err = s.cfg.VerifyWorkspace(r.Context(), user, workspaceID)
		if err != nil {
			s.renderErrorPage(w, http.StatusInternalServerError, "权限核验失败", "暂时无法校验工作空间成员权限，请稍后重试。")
			return
		}
	} else {
		for _, ws := range user.Workspaces {
			if ws.ID == workspaceID {
				allowed = true
				break
			}
		}
	}
	if !allowed {
		s.renderErrorPage(w, http.StatusForbidden, "无权授权该工作空间", "您不是所选工作空间的活跃成员。")
		return
	}

	scopes := s.normalizeScopes(scopeRaw)
	rawCode := s.cfg.Prefix + "_oc_" + randomHex(20)
	codeHash := sha256Hex(rawCode)
	nowMs := time.Now().UnixMilli()
	expMs := nowMs + s.codeTTL.Milliseconds()

	_, err = s.cfg.DB.Write(r.Context()).ExecContext(r.Context(),
		s.cfg.DB.q(fmt.Sprintf(
			`INSERT INTO %s (code_hash, client_id, tenant_id, user_id, workspace_id, redirect_uri, scopes, code_challenge, code_challenge_method, resource, expires_at_ms, used_at_ms, created_at_ms)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)`, s.codesTable)),
		codeHash, client.ClientID, user.TenantID, user.UserID, workspaceID, redirectURI,
		strings.Join(scopes, " "), codeChallenge, codeChallengeMethod, resource, expMs, nowMs,
	)
	if err != nil {
		redirectOAuthError(w, r, redirectURI, "server_error", "failed to issue authorization code", state)
		return
	}

	u, err := url.Parse(redirectURI)
	if err != nil {
		s.renderErrorPage(w, http.StatusBadRequest, "回调地址无效", "无法跳转回客户端。")
		return
	}
	q := u.Query()
	q.Set("code", rawCode)
	if state != "" {
		q.Set("state", state)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// HandleToken implements POST /oauth/token (authorization_code + refresh_token with rotation).
func (s *Server) HandleToken(w http.ResponseWriter, r *http.Request) {
	SetMCPCORSHeaders(w, r)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST required")
		return
	}

	params, err := parseTokenParams(r)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	clientID := strings.TrimSpace(params["client_id"])
	clientSecret := params["client_secret"]
	usedBasic := false
	if bUser, bPass, ok := r.BasicAuth(); ok {
		usedBasic = true
		if uDec, err := url.QueryUnescape(bUser); err == nil {
			clientID = strings.TrimSpace(uDec)
		} else {
			clientID = strings.TrimSpace(bUser)
		}
		if pDec, err := url.QueryUnescape(bPass); err == nil {
			clientSecret = pDec
		} else {
			clientSecret = bPass
		}
	}

	client, err := s.loadClient(r.Context(), clientID)
	if err != nil {
		status := http.StatusBadRequest
		if usedBasic {
			status = http.StatusUnauthorized
			w.Header().Set("WWW-Authenticate", `Basic realm="oauth"`)
		}
		writeOAuthError(w, status, "invalid_client", "unknown client_id")
		return
	}
	if client.AuthMethod != "none" {
		if clientSecret == "" || subtle.ConstantTimeCompare([]byte(sha256Hex(clientSecret)), []byte(client.SecretHash)) != 1 {
			status := http.StatusBadRequest
			if usedBasic {
				status = http.StatusUnauthorized
				w.Header().Set("WWW-Authenticate", `Basic realm="oauth"`)
			}
			writeOAuthError(w, status, "invalid_client", "invalid client_secret")
			return
		}
	}

	switch strings.TrimSpace(params["grant_type"]) {
	case "authorization_code":
		s.handleGrantAuthCode(w, r, client, params)
	case "refresh_token":
		s.handleGrantRefreshToken(w, r, client, params)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "supported grant_types: authorization_code, refresh_token")
	}
}

func (s *Server) handleGrantAuthCode(w http.ResponseWriter, r *http.Request, client *clientRecord, params map[string]string) {
	rawCode := strings.TrimSpace(params["code"])
	redirectURI := strings.TrimSpace(params["redirect_uri"])
	codeVerifier := strings.TrimSpace(params["code_verifier"])
	if rawCode == "" || codeVerifier == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code and code_verifier are required")
		return
	}
	if len(codeVerifier) < 43 || len(codeVerifier) > 128 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid code_verifier length")
		return
	}

	codeHash := sha256Hex(rawCode)
	nowMs := time.Now().UnixMilli()

	var rec struct {
		ClientID     string
		TenantID     string
		UserID       string
		WorkspaceID  string
		RedirectURI  string
		Scopes       string
		Challenge    string
		Method       string
		Resource     string
		ExpiresAtMs  int64
		UsedAtMs     sql.NullInt64
	}
	var accessToken, refreshToken string
	var issuedScope string

	err := s.cfg.DB.Tx(r.Context(), func(txCtx context.Context, exec Executor) error {
		qSel := s.cfg.DB.q(fmt.Sprintf(
			`SELECT client_id, tenant_id, user_id, workspace_id, redirect_uri, scopes, code_challenge, code_challenge_method, resource, expires_at_ms, used_at_ms
			 FROM %s WHERE code_hash = ?`, s.codesTable))
		if err := exec.QueryRowContext(txCtx, qSel, codeHash).Scan(
			&rec.ClientID, &rec.TenantID, &rec.UserID, &rec.WorkspaceID, &rec.RedirectURI,
			&rec.Scopes, &rec.Challenge, &rec.Method, &rec.Resource, &rec.ExpiresAtMs, &rec.UsedAtMs,
		); err != nil {
			return errInvalidGrant("authorization code not found")
		}
		if rec.UsedAtMs.Valid || rec.ExpiresAtMs <= nowMs {
			return errInvalidGrant("authorization code expired or already used")
		}
		if rec.ClientID != client.ClientID {
			return errInvalidGrant("client_id mismatch")
		}
		if redirectURI != "" && rec.RedirectURI != redirectURI {
			return errInvalidGrant("redirect_uri mismatch")
		}
		if rec.Method != "S256" || !verifyPKCES256(codeVerifier, rec.Challenge) {
			return errInvalidGrant("PKCE verification failed")
		}
		// Atomic single-use consumption guard
		res, err := exec.ExecContext(txCtx,
			s.cfg.DB.q(fmt.Sprintf(`UPDATE %s SET used_at_ms = ? WHERE code_hash = ? AND used_at_ms IS NULL`, s.codesTable)),
			nowMs, codeHash,
		)
		if err != nil {
			return err
		}
		if aff, _ := res.RowsAffected(); aff != 1 {
			return errInvalidGrant("authorization code already consumed")
		}

		tokenID := s.cfg.Prefix + "_ot_" + randomHex(12)
		familyID := s.cfg.Prefix + "_of_" + randomHex(12)
		accessToken = s.cfg.Prefix + "_oa_" + randomHex(20)
		refreshToken = s.cfg.Prefix + "_or_" + randomHex(24)
		issuedScope = rec.Scopes

		_, err = exec.ExecContext(txCtx,
			s.cfg.DB.q(fmt.Sprintf(
				`INSERT INTO %s (id, family_id, client_id, tenant_id, user_id, workspace_id, scopes, resource, access_token_hash, refresh_token_hash, access_expires_at_ms, refresh_expires_at_ms, revoked_at_ms, created_at_ms)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)`, s.tokensTable)),
			tokenID, familyID, client.ClientID, rec.TenantID, rec.UserID, rec.WorkspaceID,
			rec.Scopes, rec.Resource, sha256Hex(accessToken), sha256Hex(refreshToken),
			nowMs+s.accessTTL.Milliseconds(), nowMs+s.refreshTTL.Milliseconds(), nowMs,
		)
		return err
	})
	if err != nil {
		var ig invalidGrantError
		if errors.As(err, &ig) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", ig.msg)
			return
		}
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to issue tokens")
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  accessToken,
		"token_type":    "Bearer",
		"expires_in":    int(s.accessTTL.Seconds()),
		"refresh_token": refreshToken,
		"scope":         issuedScope,
	})
}

func (s *Server) handleGrantRefreshToken(w http.ResponseWriter, r *http.Request, client *clientRecord, params map[string]string) {
	rawRefresh := strings.TrimSpace(params["refresh_token"])
	if rawRefresh == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
		return
	}
	refreshHash := sha256Hex(rawRefresh)
	nowMs := time.Now().UnixMilli()

	var newAccess, newRefresh, issuedScope string
	var replayFamilyID string

	err := s.cfg.DB.Tx(r.Context(), func(txCtx context.Context, exec Executor) error {
		var rec struct {
			ID               string
			FamilyID         string
			ClientID         string
			TenantID         string
			UserID           string
			WorkspaceID      string
			Scopes           string
			Resource         string
			RefreshExpiresMs int64
			RevokedAtMs      sql.NullInt64
		}
		qSel := s.cfg.DB.q(fmt.Sprintf(
			`SELECT id, family_id, client_id, tenant_id, user_id, workspace_id, scopes, resource, refresh_expires_at_ms, revoked_at_ms
			 FROM %s WHERE refresh_token_hash = ?`, s.tokensTable))
		if err := exec.QueryRowContext(txCtx, qSel, refreshHash).Scan(
			&rec.ID, &rec.FamilyID, &rec.ClientID, &rec.TenantID, &rec.UserID,
			&rec.WorkspaceID, &rec.Scopes, &rec.Resource, &rec.RefreshExpiresMs, &rec.RevokedAtMs,
		); err != nil {
			return errInvalidGrant("refresh_token not found")
		}
		if rec.ClientID != client.ClientID {
			return errInvalidGrant("client_id mismatch")
		}
		if rec.RevokedAtMs.Valid {
			// Replay of rotated/revoked refresh token -> revoke entire token family outside rolled-back tx!
			replayFamilyID = rec.FamilyID
			return errInvalidGrant("refresh_token replay detected; token family revoked")
		}
		if rec.RefreshExpiresMs <= nowMs {
			return errInvalidGrant("refresh_token expired")
		}
		// Atomically revoke current row before issuing rotated pair
		res, err := exec.ExecContext(txCtx,
			s.cfg.DB.q(fmt.Sprintf(`UPDATE %s SET revoked_at_ms = ? WHERE id = ? AND revoked_at_ms IS NULL`, s.tokensTable)),
			nowMs, rec.ID,
		)
		if err != nil {
			return err
		}
		if aff, _ := res.RowsAffected(); aff != 1 {
			replayFamilyID = rec.FamilyID
			return errInvalidGrant("refresh_token already rotated")
		}

		newID := s.cfg.Prefix + "_ot_" + randomHex(12)
		newAccess = s.cfg.Prefix + "_oa_" + randomHex(20)
		newRefresh = s.cfg.Prefix + "_or_" + randomHex(24)
		issuedScope = rec.Scopes

		_, err = exec.ExecContext(txCtx,
			s.cfg.DB.q(fmt.Sprintf(
				`INSERT INTO %s (id, family_id, client_id, tenant_id, user_id, workspace_id, scopes, resource, access_token_hash, refresh_token_hash, access_expires_at_ms, refresh_expires_at_ms, revoked_at_ms, created_at_ms)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)`, s.tokensTable)),
			newID, rec.FamilyID, client.ClientID, rec.TenantID, rec.UserID, rec.WorkspaceID,
			rec.Scopes, rec.Resource, sha256Hex(newAccess), sha256Hex(newRefresh),
			nowMs+s.accessTTL.Milliseconds(), nowMs+s.refreshTTL.Milliseconds(), nowMs,
		)
		return err
	})
	if replayFamilyID != "" {
		_, _ = s.cfg.DB.Write(r.Context()).ExecContext(r.Context(),
			s.cfg.DB.q(fmt.Sprintf(`UPDATE %s SET revoked_at_ms = ? WHERE family_id = ? AND revoked_at_ms IS NULL`, s.tokensTable)),
			nowMs, replayFamilyID,
		)
	}
	if err != nil {
		var ig invalidGrantError
		if errors.As(err, &ig) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", ig.msg)
			return
		}
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to rotate tokens")
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  newAccess,
		"token_type":    "Bearer",
		"expires_in":    int(s.accessTTL.Seconds()),
		"refresh_token": newRefresh,
		"scope":         issuedScope,
	})
}

// HandleRevoke implements RFC 7009 POST /oauth/revoke.
func (s *Server) HandleRevoke(w http.ResponseWriter, r *http.Request) {
	SetMCPCORSHeaders(w, r)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST required")
		return
	}
	params, err := parseTokenParams(r)
	if err == nil {
		rawTok := strings.TrimSpace(params["token"])
		if rawTok != "" {
			tokHash := sha256Hex(rawTok)
			nowMs := time.Now().UnixMilli()
			clientID := strings.TrimSpace(params["client_id"])
			if bUser, _, ok := r.BasicAuth(); ok && clientID == "" {
				clientID = strings.TrimSpace(bUser)
			}
			if clientID != "" {
				_, _ = s.cfg.DB.Write(r.Context()).ExecContext(r.Context(),
					s.cfg.DB.q(fmt.Sprintf(
						`UPDATE %s SET revoked_at_ms = ? WHERE (access_token_hash = ? OR refresh_token_hash = ?) AND client_id = ? AND revoked_at_ms IS NULL`,
						s.tokensTable)),
					nowMs, tokHash, tokHash, clientID,
				)
			} else {
				_, _ = s.cfg.DB.Write(r.Context()).ExecContext(r.Context(),
					s.cfg.DB.q(fmt.Sprintf(
						`UPDATE %s SET revoked_at_ms = ? WHERE (access_token_hash = ? OR refresh_token_hash = ?) AND revoked_at_ms IS NULL`,
						s.tokensTable)),
					nowMs, tokHash, tokHash,
				)
			}
		}
	}
	w.WriteHeader(http.StatusOK)
}

// ResolveAccessToken verifies an OAuth 2.1 Bearer access token and returns its active grant metadata.
func (s *Server) ResolveAccessToken(ctx context.Context, rawToken string) (*TokenRecord, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, s.AccessTokenPrefix()) {
		return nil, sql.ErrNoRows
	}
	tokHash := sha256Hex(rawToken)
	nowMs := time.Now().UnixMilli()
	var rec TokenRecord
	var scopesRaw string
	err := s.cfg.DB.Read(ctx).QueryRowContext(ctx,
		s.cfg.DB.q(fmt.Sprintf(
			`SELECT id, family_id, client_id, tenant_id, user_id, workspace_id, scopes, resource, access_expires_at_ms
			 FROM %s WHERE access_token_hash = ? AND revoked_at_ms IS NULL AND access_expires_at_ms > ?`,
			s.tokensTable)),
		tokHash, nowMs,
	).Scan(&rec.TokenID, &rec.FamilyID, &rec.ClientID, &rec.TenantID, &rec.UserID, &rec.WorkspaceID, &scopesRaw, &rec.Resource, &rec.ExpiresAtMs)
	if err != nil {
		return nil, err
	}
	rec.Scopes = strings.Fields(scopesRaw)
	return &rec, nil
}

// ExtractBearerToken parses a case-insensitive "Bearer <token>" header value.
func ExtractBearerToken(authHeader string) (string, bool) {
	authHeader = strings.TrimSpace(authHeader)
	if len(authHeader) < 8 || !strings.EqualFold(authHeader[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(authHeader[7:])
	return tok, tok != ""
}

// ---------- helpers ----------

type invalidGrantError struct{ msg string }

func (e invalidGrantError) Error() string { return e.msg }
func errInvalidGrant(msg string) error    { return invalidGrantError{msg: msg} }

func writeOAuthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             code,
		"error_description": desc,
	})
}

func redirectOAuthError(w http.ResponseWriter, r *http.Request, redirectURI, code, desc, state string) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, code+": "+desc, http.StatusBadRequest)
		return
	}
	q := u.Query()
	q.Set("error", code)
	if desc != "" {
		q.Set("error_description", desc)
	}
	if state != "" {
		q.Set("state", state)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func parseTokenParams(r *http.Request) (map[string]string, error) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	out := map[string]string{}
	if strings.HasPrefix(ct, "application/json") {
		var raw map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&raw); err != nil {
			return nil, errors.New("malformed JSON body")
		}
		for k, v := range raw {
			if str, ok := v.(string); ok {
				out[k] = str
			}
		}
		return out, nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		return nil, errors.New("malformed form body")
	}
	for k, vals := range r.PostForm {
		if len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out, nil
}

func validateRedirectURI(raw string) error {
	if raw == "" || len(raw) > 1024 || strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("redirect_uri is empty, too long, or contains whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return errors.New("redirect_uri must be a valid absolute URI")
	}
	if u.Fragment != "" {
		return errors.New("redirect_uri must not contain a fragment")
	}
	scheme := strings.ToLower(u.Scheme)
	if forbiddenURISchemes[scheme] {
		return errors.New("forbidden redirect_uri scheme")
	}
	switch scheme {
	case "https":
		if u.Hostname() == "" {
			return errors.New("https redirect_uri requires a host")
		}
		return nil
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return errors.New("http redirect_uri is only allowed for loopback addresses")
		}
		return nil
	default:
		if !reCustomScheme.MatchString(scheme) {
			return errors.New("invalid redirect_uri scheme")
		}
		return nil
	}
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func matchRegisteredRedirectURI(candidate string, registered []string) bool {
	if candidate == "" {
		return false
	}
	candURL, err := url.Parse(candidate)
	if err != nil || candURL.Fragment != "" {
		return false
	}
	for _, reg := range registered {
		if candidate == reg {
			return true
		}
		// RFC 8252 §7.3: loopback redirect URIs allow dynamic port matching
		regURL, rerr := url.Parse(reg)
		if rerr != nil {
			continue
		}
		if strings.EqualFold(candURL.Scheme, "http") && strings.EqualFold(regURL.Scheme, "http") &&
			isLoopbackHost(candURL.Hostname()) && isLoopbackHost(regURL.Hostname()) &&
			strings.EqualFold(candURL.Hostname(), regURL.Hostname()) &&
			candURL.Path == regURL.Path && candURL.RawQuery == regURL.RawQuery {
			return true
		}
	}
	return false
}

func (s *Server) validResource(r *http.Request, resource string) bool {
	res := strings.TrimRight(strings.TrimSpace(resource), "/")
	orig := strings.TrimRight(s.Origin(r), "/")
	return res == orig || res == orig+"/mcp"
}

func (s *Server) normalizeScopes(raw string) []string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		out := make([]string, len(s.cfg.DefaultScopes))
		copy(out, s.cfg.DefaultScopes)
		return out
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if _, ok := s.scopeMap[f]; ok && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		out = append(out, s.cfg.DefaultScopes...)
	}
	return out
}

func verifyPKCES256(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sha256Hex(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

func (s *Server) csrfCookieName(r *http.Request) (string, bool) {
	secure := false
	if s.cfg.UseHostCookies != nil {
		secure = s.cfg.UseHostCookies(r)
	} else if r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		secure = true
	}
	if secure {
		return "__Host-" + s.cfg.Prefix + "_oauth_csrf", true
	}
	return s.cfg.Prefix + "_oauth_csrf", false
}

func (s *Server) setCSRFCookie(w http.ResponseWriter, r *http.Request, token string) {
	name, secure := s.csrfCookieName(r)
	path := "/oauth/authorize"
	if secure {
		// __Host- cookies require Path=/
		path = "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    token,
		Path:     path,
		MaxAge:   600,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) readCSRFCookie(r *http.Request) string {
	name, _ := s.csrfCookieName(r)
	if c, err := r.Cookie(name); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

func (s *Server) clearCSRFCookie(w http.ResponseWriter, r *http.Request) {
	name, secure := s.csrfCookieName(r)
	path := "/oauth/authorize"
	if secure {
		path = "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     path,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) renderConsentPage(
	w http.ResponseWriter,
	client *clientRecord,
	user *UserSession,
	scopes []string,
	redirectURI, state, codeChallenge, codeChallengeMethod, resource, csrfToken string,
) {
	var wsOptions strings.Builder
	for i, ws := range user.Workspaces {
		kindLabel := "团队空间"
		if ws.Kind == "personal" {
			kindLabel = "个人空间"
		}
		sel := ""
		if i == 0 {
			sel = " selected"
		}
		wsOptions.WriteString(fmt.Sprintf(
			`<option value="%s"%s>%s（%s · %s）</option>`,
			html.EscapeString(ws.ID), sel, html.EscapeString(ws.Name), kindLabel, html.EscapeString(ws.Role),
		))
	}

	var scopeItems strings.Builder
	for _, sc := range scopes {
		desc := sc
		if info, ok := s.scopeMap[sc]; ok && info.Description != "" {
			desc = info.Description
		}
		scopeItems.WriteString(fmt.Sprintf(
			`<li><span class="scope-code">%s</span><span class="scope-desc">%s</span></li>`,
			html.EscapeString(sc), html.EscapeString(desc),
		))
	}

	userLabel := strings.TrimSpace(user.DisplayName)
	if userLabel == "" {
		userLabel = user.Email
	}
	if userLabel == "" {
		userLabel = "Tokeny 账号"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>授权访问 · %s</title>
<style>
:root{--bg:#f8fafc;--card:#ffffff;--border:#e2e8f0;--fg:#0f172a;--muted:#64748b;--surface:#f1f5f9;--accent:%s}
@media (prefers-color-scheme:dark){:root{--bg:#0b0f19;--card:#111827;--border:#1f2937;--fg:#f1f5f9;--muted:#94a3b8;--surface:#1e293b}}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;padding:20px;background:var(--bg);color:var(--fg);font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei",sans-serif;line-height:1.5}
.card{width:100%%;max-width:460px;background:var(--card);border:1px solid var(--border);border-radius:16px;padding:28px;box-shadow:0 16px 40px rgba(15,23,42,.08)}
.brand{display:flex;align-items:center;gap:10px;margin-bottom:18px}
.badge{width:34px;height:34px;border-radius:10px;background:var(--accent);color:#fff;display:flex;align-items:center;justify-content:center;font-weight:700;font-size:15px}
.brand-title{font-weight:600;font-size:15px}
.brand-sub{font-size:12px;color:var(--muted)}
h1{margin:0 0 8px;font-size:19px;font-weight:700}
.lead{margin:0 0 18px;font-size:13.5px;color:var(--muted)}
.lead strong{color:var(--fg)}
.box{background:var(--surface);border:1px solid var(--border);border-radius:12px;padding:14px;margin-bottom:16px}
.label{display:block;font-size:12px;font-weight:600;color:var(--muted);margin-bottom:6px}
select{width:100%%;padding:9px 12px;border-radius:8px;border:1px solid var(--border);background:var(--card);color:var(--fg);font-size:13.5px}
ul{list-style:none;margin:0;padding:0;display:flex;flex-direction:column;gap:8px}
li{display:flex;align-items:flex-start;gap:8px;font-size:13px}
.scope-code{flex-shrink:0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:11.5px;padding:2px 7px;border-radius:6px;background:var(--card);border:1px solid var(--border);color:var(--accent)}
.scope-desc{color:var(--fg)}
.meta{font-size:12px;color:var(--muted);margin-bottom:18px}
.actions{display:flex;gap:10px}
button{flex:1;padding:10px 16px;border-radius:10px;font-size:14px;font-weight:600;cursor:pointer;border:1px solid var(--border)}
.btn-deny{background:transparent;color:var(--muted)}
.btn-approve{background:var(--accent);color:#fff;border-color:transparent}
</style>
</head>
<body>
<div class="card">
  <div class="brand">
    <div class="badge">T</div>
    <div>
      <div class="brand-title">%s</div>
      <div class="brand-sub">OAuth 2.1 · MCP 安全授权</div>
    </div>
  </div>
  <h1>应用请求访问您的空间</h1>
  <p class="lead"><strong>%s</strong> 正在请求以 <strong>%s</strong> 的身份连接本应用。</p>
  <form method="POST" action="/oauth/authorize">
    <input type="hidden" name="csrf_token" value="%s">
    <input type="hidden" name="client_id" value="%s">
    <input type="hidden" name="redirect_uri" value="%s">
    <input type="hidden" name="state" value="%s">
    <input type="hidden" name="scope" value="%s">
    <input type="hidden" name="code_challenge" value="%s">
    <input type="hidden" name="code_challenge_method" value="%s">
    <input type="hidden" name="resource" value="%s">
    <div class="box">
      <label class="label" for="ws-select">授权工作空间（严格单空间隔离）</label>
      <select id="ws-select" name="workspace_id">%s</select>
    </div>
    <div class="box">
      <div class="label">申请的权限范围</div>
      <ul>%s</ul>
    </div>
    <div class="meta">授权后客户端将获得 1 小时访问令牌与可撤销刷新令牌，您可随时在应用中撤销访问权限。</div>
    <div class="actions">
      <button class="btn-deny" type="submit" name="decision" value="deny">拒绝</button>
      <button class="btn-approve" type="submit" name="decision" value="approve">允许授权</button>
    </div>
  </form>
</div>
</body>
</html>`,
		html.EscapeString(s.cfg.AppName),
		html.EscapeString(s.cfg.AccentColor),
		html.EscapeString(s.cfg.AppName),
		html.EscapeString(client.ClientName),
		html.EscapeString(userLabel),
		html.EscapeString(csrfToken),
		html.EscapeString(client.ClientID),
		html.EscapeString(redirectURI),
		html.EscapeString(state),
		html.EscapeString(strings.Join(scopes, " ")),
		html.EscapeString(codeChallenge),
		html.EscapeString(codeChallengeMethod),
		html.EscapeString(resource),
		wsOptions.String(),
		scopeItems.String(),
	)
}

func (s *Server) renderErrorPage(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html>
<html lang="zh-CN">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s · %s</title>
<style>body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;padding:20px;background:#f8fafc;color:#0f172a;font-family:-apple-system,BlinkMacSystemFont,"PingFang SC",sans-serif}.card{max-width:420px;width:100%%;background:#fff;border:1px solid #e2e8f0;border-radius:14px;padding:24px}h1{margin:0 0 8px;font-size:18px}p{margin:0;color:#475569;font-size:14px;line-height:1.6}</style>
</head><body><div class="card"><h1>%s</h1><p>%s</p></div></body></html>`,
		html.EscapeString(title), html.EscapeString(s.cfg.AppName), html.EscapeString(title), html.EscapeString(detail),
	)
}
