package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/auth"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

const (
	DevSessionCookieName = "dfg_session"

	MaxBodyREST   int64 = 2 << 20  // 2 MiB
	MaxBodyImport int64 = 10 << 20 // 10 MiB
	MaxBodyBYOI   int64 = 20 << 20 // 20 MiB
)

// =============================================================================
// 1. Unified REST Envelopes (《03》§4.3 & §4.4)
// =============================================================================

type okEnvelope struct {
	OK        bool   `json:"ok"`
	RequestID string `json:"requestId"`
	Data      any    `json:"data"`
}

type errBody struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details,omitempty"`
}

type errEnvelope struct {
	OK        bool    `json:"ok"`
	RequestID string  `json:"requestId"`
	Error     errBody `json:"error"`
}

func requestIDOf(r *http.Request) string {
	if rc, ok := platform.FromContext(r.Context()); ok && rc.RequestID != "" {
		return rc.RequestID
	}
	if id := strings.TrimSpace(r.Header.Get("X-DFG-Request-ID")); id != "" {
		return id
	}
	return platform.NewID("req")
}

func writeOK(w http.ResponseWriter, r *http.Request, status int, data any) {
	reqID := requestIDOf(r)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-DFG-Request-ID", reqID)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(okEnvelope{
		OK:        true,
		RequestID: reqID,
		Data:      data,
	})
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	reqID := requestIDOf(r)
	status := http.StatusInternalServerError
	body := errBody{
		Code:      "DFG_CORE_INTERNAL",
		Message:   "internal server error",
		Retryable: false,
	}

	var maxBytesErr *http.MaxBytesError
	var ae *platform.AppError
	switch {
	case errors.As(err, &maxBytesErr):
		status = http.StatusRequestEntityTooLarge
		body = errBody{
			Code:      "DFG_OPS_REQUEST_TOO_LARGE",
			Message:   "request body exceeds limit",
			Retryable: false,
			Details:   map[string]any{"reason": "body_limit_exceeded", "limitBytes": maxBytesErr.Limit},
		}
	case errors.As(err, &ae):
		status = ae.HTTPStatus
		if status <= 0 {
			status = http.StatusInternalServerError
		}
		body = errBody{
			Code:      ae.Code,
			Message:   RedactLogString(ae.Message),
			Retryable: ae.Retryable,
			Details:   ae.Details,
		}
		if retrySec, ok := ae.Details["retryAfterSec"].(int); ok && retrySec > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(retrySec))
		}
	case err != nil:
		// Never echo raw internal errors (driver/SQL text, file paths) to clients; keep them server-side.
		slog.Default().Error("unhandled internal error", "request_id", reqID, "error", RedactLogString(err.Error()))
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-DFG-Request-ID", reqID)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errEnvelope{
		OK:        false,
		RequestID: reqID,
		Error:     body,
	})
}

func isJSONContentType(ct string) bool {
	ct = strings.TrimSpace(ct)
	if ct == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.EqualFold(mediaType, "application/json") || strings.HasSuffix(strings.ToLower(mediaType), "+json")
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) ([]byte, error) {
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct != "" && !isJSONContentType(ct) && r.ContentLength > 0 {
		return nil, platform.NewError(http.StatusUnsupportedMediaType, "DFG_CORE_INVALID_PARAM",
			"Content-Type must be application/json", false, map[string]any{"reason": "unsupported_content_type"})
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return raw, nil
	}
	if ct != "" && !isJSONContentType(ct) {
		return raw, platform.NewError(http.StatusUnsupportedMediaType, "DFG_CORE_INVALID_PARAM",
			"Content-Type must be application/json", false, map[string]any{"reason": "unsupported_content_type"})
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return raw, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid json payload: "+err.Error(), map[string]any{"reason": "invalid_json"})
	}
	return raw, nil
}

// =============================================================================
// 2. Trusted Proxy, Loopback & Proxy Header Detection (D08 §6.1.3 & §6.2)
// =============================================================================

func parseTrustedProxies(csv string) []*net.IPNet {
	var nets []*net.IPNet
	for _, part := range strings.Split(csv, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if !strings.Contains(p, "/") {
			ip := net.ParseIP(p)
			if ip != nil {
				maskLen := 32
				if ip.To4() == nil {
					maskLen = 128
				}
				nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(maskLen, maskLen)})
			}
			continue
		}
		if _, ipNet, err := net.ParseCIDR(p); err == nil {
			nets = append(nets, ipNet)
		}
	}
	return nets
}

func extractRemoteIP(remoteAddr string) string {
	host := strings.TrimSpace(remoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.Trim(host, "[]")
}

func isIPInNets(ipStr string, nets []*net.IPNet) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func resolveTrustedClientIP(remoteAddr, xff string, trusted []*net.IPNet) string {
	remoteIP := extractRemoteIP(remoteAddr)
	if len(trusted) == 0 || !isIPInNets(remoteIP, trusted) || strings.TrimSpace(xff) == "" {
		return remoteIP
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		cand := strings.TrimSpace(parts[i])
		if cand == "" {
			continue
		}
		if !isIPInNets(cand, trusted) {
			return cand
		}
	}
	return remoteIP
}

func isLoopbackIPString(ipStr string) bool {
	s := strings.Trim(strings.TrimSpace(ipStr), "[]")
	if strings.EqualFold(s, "localhost") {
		return true
	}
	ip := net.ParseIP(s)
	return ip != nil && ip.IsLoopback()
}

// isLoopbackHostHeader strictly validates the HTTP Host header (without port) against
// loopback hostnames ("127.0.0.1", "::1", "localhost") to prevent DNS rebinding attacks.
func isLoopbackHostHeader(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if strings.HasPrefix(h, "[") {
		if parsedHost, _, err := net.SplitHostPort(h); err == nil {
			h = parsedHost
		} else {
			h = strings.Trim(h, "[]")
		}
	} else if strings.Count(h, ":") == 1 {
		if parsedHost, _, err := net.SplitHostPort(h); err == nil {
			h = parsedHost
		}
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	return h == "127.0.0.1" || h == "::1" || h == "localhost"
}

func hasAnyProxyHeader(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") != "" ||
		r.Header.Get("X-Forwarded-Host") != "" ||
		r.Header.Get("X-Forwarded-Proto") != "" ||
		r.Header.Get("Forwarded") != "" ||
		r.Header.Get("X-Real-IP") != "" ||
		r.Header.Get("Via") != "" ||
		r.Header.Get("CF-Connecting-IP") != "" ||
		r.Header.Get("True-Client-IP") != "" {
		return true
	}
	return false
}

func (s *Server) requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	remoteIP := extractRemoteIP(r.RemoteAddr)
	if len(s.trustedProxies) > 0 && isIPInNets(remoteIP, s.trustedProxies) {
		if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
			if idx := strings.IndexByte(xfp, ','); idx >= 0 {
				xfp = strings.TrimSpace(xfp[:idx])
			}
			if strings.EqualFold(xfp, "https") {
				return "https"
			}
			if strings.EqualFold(xfp, "http") {
				return "http"
			}
		}
	}
	return "http"
}

func (s *Server) originMatchesRequestHost(origin string, r *http.Request) bool {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, s.requestScheme(r)) {
		return false
	}
	return strings.EqualFold(u.Host, strings.TrimSpace(r.Host))
}

func (s *Server) refererMatchesRequestHost(referer string, r *http.Request) bool {
	u, err := url.Parse(strings.TrimSpace(referer))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, s.requestScheme(r)) {
		return false
	}
	return strings.EqualFold(u.Host, strings.TrimSpace(r.Host))
}

func hasExplicitBearerOrKey(r *http.Request) bool {
	if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(authHdr, "Bearer ") &&
		strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer ")) != "" {
		return true
	}
	if strings.TrimSpace(r.Header.Get("X-DFG-API-Key")) != "" {
		return true
	}
	if strings.TrimSpace(r.Header.Get("X-DFG-Share-Token")) != "" {
		return true
	}
	return false
}

func isNoAutoLoginPath(p string) bool {
	return p == "/api/v1/api-keys" ||
		strings.HasPrefix(p, "/api/v1/api-keys/") ||
		strings.HasPrefix(p, "/api/v1/ai/approvals/")
}

func isGuestAllowedRoute(r *http.Request) bool {
	switch r.Pattern {
	case "GET /api/v1/documents/{docId}",
		"POST /api/v1/documents/{docId}/save",
		"GET /api/v1/documents/{docId}/snapshots",
		"POST /api/v1/documents/{docId}/snapshots",
		"POST /api/v1/documents/{docId}/snapshots/{verId}/rollback",
		"GET /api/v1/documents/{docId}/comments",
		"POST /api/v1/documents/{docId}/comments",
		"PATCH /api/v1/documents/{docId}/comments/{commentId}",
		"DELETE /api/v1/documents/{docId}/comments/{commentId}",
		"POST /api/v1/documents/{docId}/export/pdf",
		"GET /api/v1/documents/{docId}/export/code",
		"POST /api/v1/rooms/{docId}/ws-ticket":
		return true
	default:
		return false
	}
}

func isStateChangingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// =============================================================================
// 3. HTTP Credential Extraction -> Pure ext.AuthInput (Zero *http.Request in auth)
// =============================================================================

func extractAuthInputFromHTTP(r *http.Request, clientIP string) (ext.AuthInput, bool) {
	remoteIP := extractRemoteIP(r.RemoteAddr)
	isLoopback := isLoopbackIPString(remoteIP) && isLoopbackHostHeader(r.Host)
	hasProxy := hasAnyProxyHeader(r)

	var bearer string
	if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(authHdr, "Bearer ") {
		bearer = strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
	}
	apiKey := strings.TrimSpace(r.Header.Get("X-DFG-API-Key"))
	shareToken := strings.TrimSpace(r.Header.Get("X-DFG-Share-Token"))

	var sessionCookie string
	usedCookie := false
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		sessionCookie = strings.TrimSpace(c.Value)
	} else if isLoopback && !hasProxy {
		// Local HTTP loopback development compatibility cookie when TLS is not active
		if c, err := r.Cookie(DevSessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
			sessionCookie = strings.TrimSpace(c.Value)
		}
	}
	if bearer == "" && apiKey == "" && shareToken == "" && sessionCookie != "" {
		usedCookie = true
	}

	return ext.AuthInput{
		BearerToken:    bearer,
		SessionCookie:  sessionCookie,
		APIKey:         apiKey,
		ShareToken:     shareToken,
		Origin:         strings.TrimSpace(r.Header.Get("Origin")),
		Host:           strings.TrimSpace(r.Host),
		ClientIP:       clientIP,
		RoutePattern:   canonicalRoutePattern(r),
		HasProxyHeader: hasProxy,
		IsLoopbackConn: isLoopback,
	}, usedCookie
}

func canonicalRoutePattern(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	// Never return raw paths that might contain share tokens or secrets
	p := r.URL.Path
	switch {
	case p == "/healthz" || p == "/readyz" || p == "/metrics" || p == "/embed" || p == "/mcp" || p == "/mcp/sse" || p == "/mcp/messages":
		return r.Method + " " + p
	case strings.HasPrefix(p, "/embed/"):
		return r.Method + " /embed/{token}"
	case strings.HasPrefix(p, "/ws/v1/rooms/"):
		return r.Method + " /ws/v1/rooms/{docId}"
	case strings.HasPrefix(p, "/api/"):
		return "UNMATCHED"
	default:
		return r.Method + " /spa"
	}
}

func classifyRouteClass(r *http.Request) string {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/api/v1/auth/login"):
		return "auth_login"
	case strings.HasPrefix(p, "/api/v1/ai/") || strings.HasPrefix(p, "/mcp"):
		return "ai"
	case strings.Contains(p, "/export/"):
		return "export"
	case isStateChangingMethod(r.Method):
		return "write"
	default:
		return "read"
	}
}

// =============================================================================
// 4. Core Middleware Chain (RequestID, Logging, Drain, AuthN + L1 IDOR, RateLimit)
// =============================================================================

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func (s *Server) wrapRootMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// 1. Ensure request ID
		reqID := strings.TrimSpace(r.Header.Get("X-DFG-Request-ID"))
		if reqID == "" || len(reqID) > 64 {
			reqID = platform.NewID("req")
		}
		r.Header.Set("X-DFG-Request-ID", reqID)
		w.Header().Set("X-DFG-Request-ID", reqID)

		// 2. Reject new state-changing HTTP requests during graceful drain
		if s.lifecycle.Load() >= StateDraining && isStateChangingMethod(r.Method) {
			writeErr(w, r, platform.NewError(http.StatusServiceUnavailable,
				"DFG_OPS_SERVER_DRAINING",
				"server is shutting down; retry shortly",
				true,
				map[string]any{"reason": "shutdown_in_progress", "retryAfterSec": 3}))
			return
		}

		// 3. Enforce base security headers
		w.Header().Set("X-Content-Type-Options", "nosniff")

		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sr, r)

		// 4. Metrics & redacted structured access logging (using canonical route pattern only)
		routeClass := classifyRouteClass(r)
		dur := time.Since(start)
		s.metrics.ObserveHTTP(routeClass, sr.status, dur)

		route := canonicalRoutePattern(r)
		tenantID := ""
		actorID := ""
		if rc, ok := platform.FromContext(r.Context()); ok {
			tenantID = rc.TenantID
			actorID = rc.ActorID
		}
		clientIP := resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
		s.logger.Info("http_request",
			"request_id", reqID,
			"tenant_id", tenantID,
			"actor_id", actorID,
			"route", route,
			"status", sr.status,
			"latency_ms", dur.Milliseconds(),
			"client_ip", clientIP,
		)
	})
}

// checkTenantHeaderForgery enforces Layer 1 IDOR guard for forged X-DFG-Tenant-ID headers.
func (s *Server) checkTenantHeaderForgery(w http.ResponseWriter, r *http.Request, rc platform.RequestContext, claimedTenant, clientIP, reqID string) bool {
	if claimedTenant == "" || claimedTenant == rc.TenantID {
		return false
	}
	if len(claimedTenant) > 64 {
		claimedTenant = claimedTenant[:64]
	}
	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "auth.idor.blocked",
			RiskLevel:    "L2",
			ResourceKind: "tenant",
			ResourceID:   claimedTenant,
			ClientIP:     clientIP,
			RequestID:    reqID,
			Payload: map[string]any{
				"reason":          "tenant_header_forged",
				"claimedTenantId": claimedTenant,
				"route":           canonicalRoutePattern(r),
			},
		})
	}
	s.metrics.IncIDORBlocked("tenant_header_forged")
	writeErr(w, r, platform.ErrForbidden("DFG_OPS_TENANT_MISMATCH",
		"claimed tenant header does not match authenticated credential",
		map[string]any{"reason": "tenant_header_forged"}))
	return true
}

// requireAuth enforces Layer 1 header sanitization, CSRF check (cookie & ambient auto-login),
// sensitive no-auto-login path guard, authSvc.Authenticate, X-DFG-Tenant-ID forgery detection,
// centralized guest route guard, and rate limiting.
//
//go:noinline
func (s *Server) requireAuth(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveAuthenticated(w, r, handler)
	}
}

func (s *Server) serveAuthenticated(w http.ResponseWriter, r *http.Request, handler http.HandlerFunc) {
	reqID := requestIDOf(r)
	clientIP := resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)

	// Capture & immediately strip untrusted X-DFG-Tenant-ID header (D08 §6.2)
	claimedTenant := strings.TrimSpace(r.Header.Get("X-DFG-Tenant-ID"))
	r.Header.Del("X-DFG-Tenant-ID")

	authIn, usedCookie := extractAuthInputFromHTTP(r, clientIP)
	explicitCred := hasExplicitBearerOrKey(r)

	// Never permit implicit auto-login fallback on key management or MCP approval routes.
	if isNoAutoLoginPath(r.URL.Path) && !explicitCred && authIn.SessionCookie == "" {
		authIn.IsLoopbackConn = false
	}

	// CSRF guard on state-changing requests using cookies or implicit auto-login (no explicit Bearer/APIKey/ShareToken).
	if isStateChangingMethod(r.Method) && (usedCookie || !explicitCred) {
		sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
		if sfs != "" && sfs != "same-origin" {
			writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"cross-site mutation rejected",
				map[string]any{"reason": "csrf_sec_fetch_site"}))
			return
		}
		if authIn.Origin != "" && !s.originMatchesRequestHost(authIn.Origin, r) {
			writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"cross-site origin rejected for mutation",
				map[string]any{"reason": "csrf_origin_mismatch"}))
			return
		}
		if usedCookie && authIn.Origin == "" && sfs == "" {
			ref := strings.TrimSpace(r.Header.Get("Referer"))
			refOK := ref != "" && s.refererMatchesRequestHost(ref, r)
			jsonOK := isJSONContentType(r.Header.Get("Content-Type"))
			if !refOK && !jsonOK {
				writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
					"cookie mutation requires same-origin header or application/json content type",
					map[string]any{"reason": "csrf_missing_origin_and_json_ct"}))
				return
			}
		}
	}

	rc, err := s.authenticator.Authenticate(r.Context(), authIn)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if !s.cfg.SaaSMode {
		rc.TenantID = storage.TenantDefaultID
	}
	rc.RequestID = reqID
	rc.ClientIP = clientIP
	rc.IdempotencyKey = strings.TrimSpace(r.Header.Get("X-DFG-Idempotency-Key"))

	// Layer 1 IDOR guard: forged X-DFG-Tenant-ID header -> 403 DFG_OPS_TENANT_MISMATCH + sync L2 audit
	if s.checkTenantHeaderForgery(w, r, rc, claimedTenant, clientIP, reqID) {
		return
	}

	// Centralized Guest Guard: guests may only access single-document share routes.
	if rc.ActorKind == "guest" && !isGuestAllowedRoute(r) {
		writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"guest sessions are restricted to single-document share routes",
			map[string]any{"reason": "guest_route_forbidden"}))
		return
	}

	// Rate limit check (actor + tenant two-phase bucket)
	routeClass := classifyRouteClass(r)
	mult := 1.0
	if s.cfg.SaaSMode {
		if pol, perr := s.quota.GetPolicy(r.Context(), rc.TenantID); perr == nil && pol.quota.RateLimitMultiplier > 0 {
			mult = pol.quota.RateLimitMultiplier
		}
	}
	allowed, limit, rem, retryAfter, scope := s.rateLimiter.Allow(rc.TenantID, rc.ActorID, routeClass, mult, 1.0)
	w.Header().Set("X-DFG-RateLimit-Limit", strconv.Itoa(limit))
	w.Header().Set("X-DFG-RateLimit-Remaining", strconv.Itoa(rem))
	w.Header().Set("X-DFG-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Second).Unix(), 10))
	if !allowed {
		s.metrics.IncRateLimitRejected(routeClass, scope)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		reason := "actor_rate_exceeded"
		if scope == "tenant" {
			reason = "tenant_rate_exceeded"
		}
		writeErr(w, r, platform.NewError(http.StatusTooManyRequests, "DFG_OPS_RATE_LIMITED",
			"rate limit exceeded", true, map[string]any{"reason": reason, "retryAfterSec": retryAfter}))
		return
	}

	handler(w, r.WithContext(platform.WithRequestContext(r.Context(), rc)))
}

// =============================================================================
// 5. Centralized RBAC & Tenant-Admin Policy Helpers
// =============================================================================

func (s *Server) requireNonGuest(rc platform.RequestContext) error {
	if rc.ActorKind == "guest" {
		return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"guest sessions cannot access this resource",
			map[string]any{"reason": "guest_route_forbidden"})
	}
	return nil
}

func (s *Server) isTenantAdmin(ctx context.Context, rc platform.RequestContext) bool {
	if rc.ActorKind == "system" {
		return true
	}
	if rc.ActorKind == "guest" || rc.ActorID == "" {
		return false
	}
	me, err := s.authSvc.GetMe(ctx, rc)
	if err != nil || me == nil {
		return false
	}
	return me.User.IsTenantAdmin
}

func (s *Server) requireTenantAdmin(ctx context.Context, rc platform.RequestContext) error {
	if err := s.requireNonGuest(rc); err != nil {
		return err
	}
	if rc.ActorKind != "user" && rc.ActorKind != "system" {
		return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"tenant administrator user session required",
			map[string]any{"reason": "tenant_admin_required"})
	}
	if !s.isTenantAdmin(ctx, rc) {
		return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"tenant administrator privileges required",
			map[string]any{"reason": "tenant_admin_required"})
	}
	return nil
}

// accessibleWorkspaceIDs returns the set of workspace IDs readable by a non-admin caller.
func (s *Server) accessibleWorkspaceIDs(ctx context.Context, rc platform.RequestContext) (map[string]bool, error) {
	const pageSize = 100
	allowed := make(map[string]bool)
	for offset := 0; offset < 1000; offset += pageSize {
		wsList, err := s.authSvc.ListWorkspaces(ctx, rc, pageSize, offset)
		if err != nil {
			// If caller is an API/MCP key with doc:read (but without workspace:read), fall back to owner's memberships.
			if offset == 0 && (rc.ActorKind == "api_key" || rc.ActorKind == "mcp") {
				me, merr := s.authSvc.GetMe(ctx, rc)
				if merr == nil && me != nil {
					for _, m := range me.Workspaces {
						allowed[m.WorkspaceID] = true
					}
					return allowed, nil
				}
			}
			return nil, err
		}
		for _, ws := range wsList {
			allowed[ws.ID] = true
		}
		if len(wsList) < pageSize {
			break
		}
	}
	return allowed, nil
}

// requireWorkspaceWriteOrAdmin enforces that the caller is a tenant admin or holds an editor/owner
// role in at least one workspace (and doc:write scope for API/MCP keys).
func (s *Server) requireWorkspaceWriteOrAdmin(ctx context.Context, rc platform.RequestContext) error {
	if err := s.requireNonGuest(rc); err != nil {
		return err
	}
	if rc.ActorKind == "system" {
		return nil
	}
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		hasDocWrite := false
		for _, sc := range rc.KeyScopes {
			if sc == auth.ActionDocWrite {
				hasDocWrite = true
				break
			}
		}
		if !hasDocWrite {
			return platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT",
				"api key lacks doc:write scope",
				map[string]any{"reason": "key_scope_denied"})
		}
	}
	me, err := s.authSvc.GetMe(ctx, rc)
	if err != nil || me == nil {
		return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"write privileges required",
			map[string]any{"reason": "role_insufficient"})
	}
	if me.User.IsTenantAdmin {
		return nil
	}
	for _, m := range me.Workspaces {
		if m.Role == "owner" || m.Role == "editor" {
			return nil
		}
	}
	return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
		"editor or tenant admin role required",
		map[string]any{"reason": "role_insufficient"})
}

// rateLimitAnon protects unauthenticated public endpoints (login/register/share-sessions) by ClientIP.
func (s *Server) rateLimitAnon(routeClass string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		clientIP := resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
		allowed, limit, rem, retryAfter, scope := s.rateLimiter.Allow("anon", "anon:"+clientIP, routeClass, 1.0, 1.0)
		w.Header().Set("X-DFG-RateLimit-Limit", strconv.Itoa(limit))
		w.Header().Set("X-DFG-RateLimit-Remaining", strconv.Itoa(rem))
		w.Header().Set("X-DFG-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Second).Unix(), 10))
		if !allowed {
			s.metrics.IncRateLimitRejected(routeClass, scope)
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			writeErr(w, r, platform.NewError(http.StatusTooManyRequests, "DFG_OPS_RATE_LIMITED",
				"rate limit exceeded", true, map[string]any{"reason": "anon_ip_rate_exceeded", "retryAfterSec": retryAfter}))
			return
		}
		handler(w, r)
	}
}

func (s *Server) checkMetricsAuth(r *http.Request) bool {
	if s.cfg.MetricsToken != "" {
		tok := ""
		if h := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(h, "Bearer ") {
			tok = strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		}
		return len(tok) > 0 && subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.MetricsToken)) == 1
	}
	// A same-host reverse proxy makes every external request arrive from loopback; only trust
	// direct loopback connections that carry no forwarding headers.
	return isLoopbackIPString(extractRemoteIP(r.RemoteAddr)) && !hasAnyProxyHeader(r)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, accessToken string, maxAgeSec int) {
	isHTTPS := s.requestScheme(r) == "https"
	name := auth.SessionCookieName
	secure := true
	if !isHTTPS && isLoopbackIPString(extractRemoteIP(r.RemoteAddr)) && isLoopbackHostHeader(r.Host) {
		name = DevSessionCookieName
		secure = false
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    accessToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAgeSec,
	})
}

func clearSessionCookies(w http.ResponseWriter) {
	for _, name := range []string{auth.SessionCookieName, DevSessionCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			// Browsers reject any Set-Cookie for a __Host- prefixed name without Secure,
			// which would silently leave the session cookie in place after logout.
			Secure:   name == auth.SessionCookieName,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   -1,
		})
	}
}
