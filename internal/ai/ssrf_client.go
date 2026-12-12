package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

var (
	// Never-allow cloud metadata prefixes — unconditionally blocked even if whitelisted (D06 §7.1).
	neverAllowMetadataPrefixes = mustParsePrefixes(
		"169.254.0.0/16",     // AWS IMDS (169.254.169.254), AWS ECS (169.254.170.2), Azure/GCP
		"100.100.100.200/32", // Aliyun ECS Metadata
		"fd00:ec2::254/128",  // AWS IPv6 IMDS
	)

	// Explicitly blocked non-public / tunnel / NAT64 / benchmarking / reserved prefixes.
	nonPublicDenyPrefixes = mustParsePrefixes(
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24",
		"192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "255.255.255.255/32",
		"::/128", "::1/128", "::/96", "::ffff:0:0/96",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64",
		"2001::/32", "2001:db8::/32", "2002::/16",
		"fc00::/7", "fe80::/10", "ff00::/8",
	)

	ipv6GlobalUnicastRange = netip.MustParsePrefix("2000::/3")

	forbiddenExtraHeaders = map[string]struct{}{
		"host":                {},
		"authorization":       {},
		"x-api-key":           {},
		"cookie":              {},
		"proxy-authorization": {},
		"content-length":      {},
		"transfer-encoding":   {},
		"connection":          {},
		"upgrade":             {},
		"te":                  {},
		"trailer":             {},
	}

	validProviderTypes = map[string]bool{
		"openai": true, "deepseek": true, "qwen": true,
		"anthropic": true, "ollama": true, "openai_compat": true, "openai_responses": true,
	}
	modelNameRe = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,128}$`)
)

func mustParsePrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

func matchesAnyPrefix(ip netip.Addr, prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// isStrictPublicIP implements Default-Deny public unicast classification (D06 §7.1).
func isStrictPublicIP(raw netip.Addr) bool {
	if !raw.IsValid() || raw.Zone() != "" {
		return false
	}
	ip := raw.Unmap()
	if !ip.IsGlobalUnicast() {
		return false
	}
	if matchesAnyPrefix(ip, neverAllowMetadataPrefixes) || matchesAnyPrefix(ip, nonPublicDenyPrefixes) {
		return false
	}
	if ip.Is4() {
		return true
	}
	return ipv6GlobalUnicastRange.Contains(ip)
}

// isNonStandardNumericIPv4 detects octal (0177.0.0.1), hex (0x7f000001 / 0x7f.0.0.1),
// integer (2130706433), and shorthand (127.1) IPv4 obfuscation formats.
func isNonStandardNumericIPv4(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" || strings.Contains(h, ":") {
		return false // IPv6 handled separately
	}
	parts := strings.Split(h, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return false
	}
	allNumericLike := true
	hasObfuscation := false
	for _, p := range parts {
		if p == "" {
			return false
		}
		lp := strings.ToLower(p)
		if strings.HasPrefix(lp, "0x") {
			if _, err := strconv.ParseUint(lp[2:], 16, 64); err == nil {
				hasObfuscation = true
				continue
			}
			allNumericLike = false
			break
		}
		// Pure digits?
		isDigits := true
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				isDigits = false
				break
			}
		}
		if !isDigits {
			allNumericLike = false
			break
		}
		if len(p) > 1 && p[0] == '0' {
			// Leading zero in numeric octet (e.g. 0177) -> octal obfuscation
			hasObfuscation = true
		}
	}
	if !allNumericLike {
		return false
	}
	// Pure integer (len==1), shorthand (len<4), octal, or hex
	if len(parts) < 4 || hasObfuscation {
		return true
	}
	return false
}

// ParseAllowPrivateEndpoints strictly parses DFG_AI_ALLOW_PRIVATE_ENDPOINTS.
// Only exact IP:Port literals are allowed; hostnames, CIDRs, zones, and cloud metadata IPs are rejected.
func ParseAllowPrivateEndpoints(raw string) (map[netip.AddrPort]struct{}, error) {
	out := make(map[netip.AddrPort]struct{})
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out, nil
	}
	for _, entry := range strings.Split(trimmed, ",") {
		item := strings.TrimSpace(entry)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") || strings.Contains(item, "%") {
			return nil, ErrProviderConfigInvalid("invalid_private_allowlist", "DFG_AI_ALLOW_PRIVATE_ENDPOINTS forbids CIDRs and IPv6 zones: "+item)
		}
		ap, err := netip.ParseAddrPort(item)
		if err != nil || !ap.IsValid() || ap.Port() == 0 {
			return nil, ErrProviderConfigInvalid("invalid_private_allowlist", "DFG_AI_ALLOW_PRIVATE_ENDPOINTS requires exact IP:Port literals (no hostnames): "+item)
		}
		ip := ap.Addr().Unmap()
		if matchesAnyPrefix(ip, neverAllowMetadataPrefixes) {
			return nil, ErrSSRFBlocked("metadata_ip_hard_denied")
		}
		out[netip.AddrPortFrom(ip, ap.Port())] = struct{}{}
	}
	return out, nil
}

// ValidateTargetAddrPort enforces metadata hard-deny, exact private allowlist (non-SaaS), and public https:443 default-deny.
func ValidateTargetAddrPort(ap netip.AddrPort, allowPrivateExact map[netip.AddrPort]struct{}, saasMode bool) error {
	ip := ap.Addr()
	if !ip.IsValid() || ip.Zone() != "" {
		return ErrSSRFBlocked("invalid_or_zoned_ip")
	}
	ip = ip.Unmap()
	normAP := netip.AddrPortFrom(ip, ap.Port())

	// 1. Cloud metadata is NEVER exempted under any configuration
	if matchesAnyPrefix(ip, neverAllowMetadataPrefixes) {
		return ErrSSRFBlocked("metadata_ip_hard_denied")
	}
	// 2. Exact IP:Port private allowlist (globally disabled when SaaSMode == true)
	if !saasMode && len(allowPrivateExact) > 0 {
		if _, ok := allowPrivateExact[normAP]; ok {
			return nil
		}
	}
	// 3. Default-Deny public unicast: strictly public IP AND port 443
	if !isStrictPublicIP(ip) {
		return ErrSSRFBlocked("non_public_ip_denied")
	}
	if ap.Port() != 443 {
		return ErrSSRFBlocked("public_port_must_be_443")
	}
	return nil
}

// ValidateProviderURL validates an outbound BYOK/Ollama baseUrl at input/config stage and pre-request stage.
func ValidateProviderURL(rawURL string, allowPrivateExact map[netip.AddrPort]struct{}, saasMode bool) (*url.URL, error) {
	s := strings.TrimSpace(rawURL)
	if s == "" || len(s) > 256 {
		return nil, ErrProviderConfigInvalid("invalid_url", "baseUrl must be 1..256 chars")
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return nil, ErrProviderConfigInvalid("invalid_url", "baseUrl contains control characters")
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, ErrProviderConfigInvalid("invalid_url", "malformed baseUrl: "+err.Error())
	}
	if u.User != nil {
		return nil, ErrProviderConfigInvalid("userinfo_forbidden", "baseUrl must not include user:pass credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, ErrProviderConfigInvalid("invalid_scheme", "baseUrl scheme must be https (or http for whitelisted private IP:Port)")
	}
	// Reject scoped IPv6 zone (% or %25) in raw host
	if strings.Contains(u.Host, "%") || strings.Contains(strings.ToLower(s), "%25") {
		return nil, ErrSSRFBlocked("ipv6_zone_denied")
	}
	host := u.Hostname()
	if host == "" {
		return nil, ErrProviderConfigInvalid("empty_host", "baseUrl host is empty")
	}
	if isNonStandardNumericIPv4(host) {
		return nil, ErrSSRFBlocked("invalid_or_obfuscated_host")
	}

	portStr := u.Port()
	var portNum uint16
	if portStr == "" {
		if scheme == "https" {
			portNum = 443
		} else {
			portNum = 80
		}
	} else {
		p, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || p == 0 {
			return nil, ErrSSRFBlocked("invalid_port")
		}
		portNum = uint16(p)
	}

	if ip, err := netip.ParseAddr(host); err == nil {
		ap := netip.AddrPortFrom(ip.Unmap(), portNum)
		if err := ValidateTargetAddrPort(ap, allowPrivateExact, saasMode); err != nil {
			return nil, err
		}
		// If it's a public IP (not explicitly in private allowlist), require HTTPS
		_, inPrivate := allowPrivateExact[ap]
		if (saasMode || !inPrivate) && scheme != "https" {
			return nil, ErrSSRFBlocked("public_https_required")
		}
		return u, nil
	}

	// Hostname: private allowlist forbids hostnames, so hostnames MUST be https:443
	if scheme != "https" {
		return nil, ErrSSRFBlocked("public_https_required")
	}
	if portNum != 443 {
		return nil, ErrSSRFBlocked("public_port_must_be_443")
	}
	return u, nil
}

// IPResolver allows injecting deterministic DNS resolution in tests (e.g. DNS Rebinding simulation).
type IPResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

type trustedDialCtxKey struct{}

// TrustedEndpointSet holds server-admin / SSO-provisioned gateway origins (scheme://host:port)
// that are permitted for Managed AI credentials while preserving full SSRF protection for untrusted BYOK URLs.
type TrustedEndpointSet struct {
	mu      sync.RWMutex
	origins map[string]struct{}
}

func NewTrustedEndpointSet() *TrustedEndpointSet {
	return &TrustedEndpointSet{origins: make(map[string]struct{})}
}

// ValidateTrustedGatewayURL validates an admin/SSO-configured gateway baseUrl while unconditionally
// blocking cloud metadata IPs, userinfo, control chars, IPv6 zones, and obfuscated numeric hosts.
func ValidateTrustedGatewayURL(rawURL string) (*url.URL, uint16, error) {
	s := strings.TrimSpace(rawURL)
	if s == "" || len(s) > 256 {
		return nil, 0, ErrProviderConfigInvalid("invalid_url", "gateway baseUrl must be 1..256 chars")
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return nil, 0, ErrProviderConfigInvalid("invalid_url", "gateway baseUrl contains control characters")
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, 0, ErrProviderConfigInvalid("invalid_url", "malformed gateway baseUrl: "+err.Error())
	}
	if u.User != nil {
		return nil, 0, ErrProviderConfigInvalid("userinfo_forbidden", "gateway baseUrl must not include user:pass credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, 0, ErrProviderConfigInvalid("invalid_scheme", "gateway baseUrl scheme must be http or https")
	}
	if strings.Contains(u.Host, "%") || strings.Contains(strings.ToLower(s), "%25") {
		return nil, 0, ErrSSRFBlocked("ipv6_zone_denied")
	}
	host := u.Hostname()
	if host == "" {
		return nil, 0, ErrProviderConfigInvalid("empty_host", "gateway baseUrl host is empty")
	}
	if isNonStandardNumericIPv4(host) {
		return nil, 0, ErrSSRFBlocked("invalid_or_obfuscated_host")
	}
	var portNum uint16
	if portStr := u.Port(); portStr == "" {
		if scheme == "https" {
			portNum = 443
		} else {
			portNum = 80
		}
	} else {
		p, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || p == 0 {
			return nil, 0, ErrSSRFBlocked("invalid_port")
		}
		portNum = uint16(p)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if matchesAnyPrefix(ip.Unmap(), neverAllowMetadataPrefixes) {
			return nil, 0, ErrSSRFBlocked("metadata_ip_hard_denied")
		}
	}
	return u, portNum, nil
}

func canonicalOriginKey(u *url.URL, portNum uint16) string {
	return fmt.Sprintf("%s://%s:%d", strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), portNum)
}

func (ts *TrustedEndpointSet) Add(rawURL string) error {
	if ts == nil {
		return nil
	}
	u, portNum, err := ValidateTrustedGatewayURL(rawURL)
	if err != nil {
		return err
	}
	key := canonicalOriginKey(u, portNum)
	ts.mu.Lock()
	ts.origins[key] = struct{}{}
	ts.mu.Unlock()
	return nil
}

func (ts *TrustedEndpointSet) AllowsURL(rawURL string) (*url.URL, uint16, bool) {
	if ts == nil {
		return nil, 0, false
	}
	u, portNum, err := ValidateTrustedGatewayURL(rawURL)
	if err != nil {
		return nil, 0, false
	}
	key := canonicalOriginKey(u, portNum)
	ts.mu.RLock()
	_, ok := ts.origins[key]
	ts.mu.RUnlock()
	return u, portNum, ok
}

func withTrustedDialTarget(ctx context.Context, host string, portNum uint16) context.Context {
	target := net.JoinHostPort(strings.ToLower(strings.TrimSpace(host)), strconv.Itoa(int(portNum)))
	return context.WithValue(ctx, trustedDialCtxKey{}, target)
}

func matchesTrustedDialTarget(ctx context.Context, host string, portNum uint16) bool {
	want, ok := ctx.Value(trustedDialCtxKey{}).(string)
	if !ok || want == "" {
		return false
	}
	got := net.JoinHostPort(strings.ToLower(strings.TrimSpace(host)), strconv.Itoa(int(portNum)))
	return want == got
}

func dialTrustedPinnedAddrPort(ctx context.Context, network string, target netip.AddrPort) (net.Conn, error) {
	ip := target.Addr()
	if !ip.IsValid() || ip.Zone() != "" {
		return nil, ErrSSRFBlocked("invalid_or_zoned_ip")
	}
	normTarget := netip.AddrPortFrom(ip.Unmap(), target.Port())
	if matchesAnyPrefix(normTarget.Addr(), neverAllowMetadataPrefixes) {
		return nil, ErrSSRFBlocked("metadata_ip_hard_denied")
	}
	d := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return ErrSSRFBlocked("socket_addr_invalid")
			}
			uip := ap.Addr().Unmap()
			if matchesAnyPrefix(uip, neverAllowMetadataPrefixes) {
				return ErrSSRFBlocked("metadata_ip_hard_denied")
			}
			if netip.AddrPortFrom(uip, ap.Port()) != normTarget {
				return ErrSSRFBlocked("socket_addr_mismatch")
			}
			return nil
		},
	}
	return d.DialContext(ctx, network, normTarget.String())
}

// NewSSRFSafeHTTPClient creates a Default-Deny SSRF-hardened http.Client with DialContext + net.Dialer.Control double checks.
func NewSSRFSafeHTTPClient(allowPrivateExact map[netip.AddrPort]struct{}, saasMode bool, timeout time.Duration) *http.Client {
	return NewSSRFSafeHTTPClientWithResolver(allowPrivateExact, saasMode, timeout, net.DefaultResolver)
}

// NewSSRFSafeHTTPClientWithResolver builds the SSRF-safe client with a custom IPResolver for deterministic testing.
func NewSSRFSafeHTTPClientWithResolver(allowPrivateExact map[netip.AddrPort]struct{}, saasMode bool, timeout time.Duration, resolver IPResolver) *http.Client {
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	baseDialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		// P0 Second Gate: OS socket-level connect() verification of exact kernel target IP:Port
		Control: func(network, address string, c syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return ErrSSRFBlocked("socket_addr_invalid")
			}
			return ValidateTargetAddrPort(ap, allowPrivateExact, saasMode)
		},
	}

	transport := &http.Transport{
		Proxy:                 nil, // P0: NEVER use ProxyFromEnvironment
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, portStr, err := net.SplitHostPort(addr)
			if err != nil || strings.Contains(host, "%") || isNonStandardNumericIPv4(host) {
				return nil, ErrSSRFBlocked("invalid_or_obfuscated_host")
			}
			portNum, err := strconv.ParseUint(portStr, 10, 16)
			if err != nil || portNum == 0 {
				return nil, ErrSSRFBlocked("invalid_port")
			}

			isTrustedManaged := matchesTrustedDialTarget(ctx, host, uint16(portNum))

			// Fast path if host is already an IP literal
			if ip, err := netip.ParseAddr(host); err == nil {
				ap := netip.AddrPortFrom(ip.Unmap(), uint16(portNum))
				if isTrustedManaged {
					return dialTrustedPinnedAddrPort(ctx, network, ap)
				}
				if err := ValidateTargetAddrPort(ap, allowPrivateExact, saasMode); err != nil {
					return nil, err
				}
				return baseDialer.DialContext(ctx, network, ap.String())
			}

			// Resolve DNS and validate ALL returned IPs before dialing the pinned IP (prevents DNS rebinding)
			ips, err := resolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, ErrSSRFBlocked("dns_resolve_failed")
			}
			var chosen netip.AddrPort
			for _, ipAddr := range ips {
				if ipAddr.Zone != "" {
					return nil, ErrSSRFBlocked("ipv6_zone_denied")
				}
				parsed, ok := netip.AddrFromSlice(ipAddr.IP)
				if !ok {
					return nil, ErrSSRFBlocked("invalid_ip_slice")
				}
				ap := netip.AddrPortFrom(parsed.Unmap(), uint16(portNum))
				if isTrustedManaged {
					if matchesAnyPrefix(ap.Addr(), neverAllowMetadataPrefixes) {
						return nil, ErrSSRFBlocked("metadata_ip_hard_denied")
					}
				} else if err := ValidateTargetAddrPort(ap, allowPrivateExact, saasMode); err != nil {
					return nil, err
				}
				if !chosen.IsValid() {
					chosen = ap
				}
			}
			if isTrustedManaged {
				return dialTrustedPinnedAddrPort(ctx, network, chosen)
			}
			// Dial pinned validated IP:Port (which also triggers baseDialer.Control)
			return baseDialer.DialContext(ctx, network, chosen.String())
		},
	}

	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return ErrSSRFRedirectBlocked()
		},
	}
}

// ValidateExtraHeaders enforces header count/size bounds, CRLF/NUL blocking, and forbidden header blacklist.
func ValidateExtraHeaders(headers map[string]string) error {
	if len(headers) > 4 {
		return ErrProviderConfigInvalid("too_many_extra_headers", "extraHeaders allows at most 4 entries")
	}
	for k, v := range headers {
		if strings.TrimSpace(k) == "" || len(k) > 64 || len(v) > 256 {
			return ErrProviderConfigInvalid("invalid_header_size", "extraHeaders key must be 1..64B and value <= 256B")
		}
		if strings.ContainsAny(k, "\r\n\x00") || strings.ContainsAny(v, "\r\n\x00") {
			return ErrProviderConfigInvalid("header_crlf_forbidden", "extraHeaders must not contain CR/LF/NUL characters")
		}
		lk := strings.ToLower(strings.TrimSpace(k))
		if _, banned := forbiddenExtraHeaders[lk]; banned {
			return ErrProviderConfigInvalid("forbidden_header", "header "+k+" is forbidden in extraHeaders")
		}
		if strings.HasPrefix(lk, "x-forwarded-") {
			return ErrProviderConfigInvalid("forbidden_header", "X-Forwarded-* headers are forbidden in extraHeaders")
		}
	}
	return nil
}

// EndpointOrProviderChanged detects any canonical Scheme/Host/Port/Path or providerType change (D06 §4.1 P0 anti-key-theft).
func EndpointOrProviderChanged(oldProviderType, oldBaseURL, newProviderType, newBaseURL string) bool {
	if strings.ToLower(strings.TrimSpace(oldProviderType)) != strings.ToLower(strings.TrimSpace(newProviderType)) {
		return true
	}
	return canonicalBaseURL(oldBaseURL) != canonicalBaseURL(newBaseURL)
}

func canonicalBaseURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return strings.TrimSpace(raw)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else if scheme == "http" {
			port = "80"
		}
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	return fmt.Sprintf("%s://%s:%s%s", scheme, host, port, path)
}

// ValidateProviderUpsert enforces all BYOK configuration rules including P0 key re-entry on baseUrl/providerType change.
func ValidateProviderUpsert(in ProviderUpsertInput, existing *ProviderSecret, allowPrivate map[netip.AddrPort]struct{}, saasMode bool) error {
	pt := strings.ToLower(strings.TrimSpace(in.ProviderType))
	if !validProviderTypes[pt] {
		return ErrProviderConfigInvalid("invalid_provider_type", "unsupported providerType: "+in.ProviderType)
	}
	if !modelNameRe.MatchString(strings.TrimSpace(in.Model)) {
		return ErrProviderConfigInvalid("invalid_model", "invalid model identifier")
	}
	if len(in.APIKey) > 256 {
		return ErrProviderConfigInvalid("api_key_too_long", "apiKey exceeds 256 bytes")
	}
	if _, err := ValidateProviderURL(in.BaseURL, allowPrivate, saasMode); err != nil {
		return err
	}
	if err := ValidateExtraHeaders(in.ExtraHeaders); err != nil {
		return err
	}
	// P0 Anti-Key-Theft Rule: any baseUrl or providerType change MUST supply apiKey explicitly
	if existing != nil && EndpointOrProviderChanged(existing.ProviderType, existing.BaseURL, in.ProviderType, in.BaseURL) {
		if strings.TrimSpace(in.APIKey) == "" {
			return ErrKeyReentryRequired()
		}
	}
	return nil
}

// ============================================================================
// BYOK / Ollama Unified LLM Gateway Adapters (D06 §6.4)
// ============================================================================

// ChatMessage represents a single role/content prompt turn.
type ChatMessage struct {
	Role    string `json:"role"` // system | user | assistant
	Content string `json:"content"`
}

// ChatRequest carries normalized LLM inference parameters.
type ChatRequest struct {
	Messages         []ChatMessage
	JSONMode         bool
	MaxTokens        int
	Temperature      float64
}

// ChatResponse carries full text and token usage stats.
type ChatResponse struct {
	Content          string
	PromptTokens     int64
	CompletionTokens int64
}

// LLMProviderAdapter abstracts OpenAI-compatible, Anthropic, and Ollama protocols.
type LLMProviderAdapter interface {
	Protocol() string
	StreamChat(ctx context.Context, cfg *ProviderSecret, req ChatRequest, onDelta func(text string)) (*ChatResponse, error)
	HealthCheck(ctx context.Context, cfg *ProviderSecret) error
}

// LLMGateway dispatches requests to the appropriate adapter with SSRF, header, 2MB cap, and circuit-breaker guards.
type LLMGateway struct {
	client       *http.Client
	allowPrivate map[netip.AddrPort]struct{}
	trusted      *TrustedEndpointSet
	saasMode     bool
	breaker      *CircuitBreaker
	openai       LLMProviderAdapter
	anthropic    LLMProviderAdapter
	ollama       LLMProviderAdapter
}

// SetTrustedEndpoints attaches an admin/SSO trusted gateway allowlist to the LLMGateway.
func (g *LLMGateway) SetTrustedEndpoints(ts *TrustedEndpointSet) {
	if g != nil {
		g.trusted = ts
	}
}

// NewLLMGateway constructs a unified BYOK/Ollama LLM gateway.
func NewLLMGateway(client *http.Client, allowPrivate map[netip.AddrPort]struct{}, saasMode bool, breaker *CircuitBreaker) *LLMGateway {
	if client == nil {
		client = NewSSRFSafeHTTPClient(allowPrivate, saasMode, 150*time.Second)
	}
	if breaker == nil {
		breaker = NewCircuitBreaker(5, 30*time.Second)
	}
	return &LLMGateway{
		client:       client,
		allowPrivate: allowPrivate,
		saasMode:     saasMode,
		breaker:      breaker,
		openai:       &openAICompatAdapter{client: client},
		anthropic:    &anthropicAdapter{client: client},
		ollama:       &ollamaAdapter{client: client},
	}
}

func (g *LLMGateway) adapterFor(providerType string) LLMProviderAdapter {
	switch strings.ToLower(strings.TrimSpace(providerType)) {
	case "anthropic":
		return g.anthropic
	case "ollama":
		return g.ollama
	default: // openai | deepseek | qwen | openai_compat
		return g.openai
	}
}

// StreamChat validates URL/headers/circuit-breaker and executes streaming JSON-mode completion.
func (g *LLMGateway) StreamChat(ctx context.Context, cfg *ProviderSecret, req ChatRequest, onDelta func(text string)) (*ChatResponse, error) {
	if cfg == nil {
		return nil, ErrProviderNotConfigured()
	}
	var (
		trustedU    *url.URL
		trustedPort uint16
		useTrusted  bool
	)
	if cfg.Managed && g.trusted != nil {
		trustedU, trustedPort, useTrusted = g.trusted.AllowsURL(cfg.BaseURL)
	}
	if !useTrusted {
		if _, err := ValidateProviderURL(cfg.BaseURL, g.allowPrivate, g.saasMode); err != nil {
			return nil, err
		}
	}
	if err := ValidateExtraHeaders(cfg.ExtraHeaders); err != nil {
		return nil, err
	}
	cbKey := cfg.TenantID + ":" + cfg.KeyID
	if !g.breaker.Allow(cbKey) {
		return nil, ErrProviderCircuitOpen()
	}
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 || timeout > 180*time.Second {
		timeout = 120 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if useTrusted && trustedU != nil {
		callCtx = withTrustedDialTarget(callCtx, trustedU.Hostname(), trustedPort)
	}

	adapter := g.adapterFor(cfg.ProviderType)
	resp, err := adapter.StreamChat(callCtx, cfg, req, onDelta)
	if err != nil {
		// A caller that aborts (client disconnect / user stop) says nothing about provider health.
		if !errors.Is(ctx.Err(), context.Canceled) && shouldTripBreaker(err) {
			g.breaker.RecordFailure(cbKey)
		}
		return nil, err
	}
	g.breaker.RecordSuccess(cbKey)
	return resp, nil
}

// HealthCheck probes provider connectivity safely.
func (g *LLMGateway) HealthCheck(ctx context.Context, cfg *ProviderSecret) error {
	if cfg == nil {
		return ErrProviderNotConfigured()
	}
	var (
		trustedU    *url.URL
		trustedPort uint16
		useTrusted  bool
	)
	if cfg.Managed && g.trusted != nil {
		trustedU, trustedPort, useTrusted = g.trusted.AllowsURL(cfg.BaseURL)
	}
	if !useTrusted {
		if _, err := ValidateProviderURL(cfg.BaseURL, g.allowPrivate, g.saasMode); err != nil {
			return err
		}
	}
	if err := ValidateExtraHeaders(cfg.ExtraHeaders); err != nil {
		return err
	}
	if useTrusted && trustedU != nil {
		ctx = withTrustedDialTarget(ctx, trustedU.Hostname(), trustedPort)
	}
	return g.adapterFor(cfg.ProviderType).HealthCheck(ctx, cfg)
}

func shouldTripBreaker(err error) bool {
	var ae *platform.AppError
	if errors.As(err, &ae) {
		return ae.HTTPStatus >= 500 || ae.Code == ErrCodeProviderTimeout
	}
	return true
}

var (
	reUpstreamBearer  = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{6,}`)
	reUpstreamAPIKeys = regexp.MustCompile(`\b(?:sk-(?:proj-|ant-)?[A-Za-z0-9_-]{8,}|tk_[A-Za-z0-9_-]{6,}|dfg_key_[A-Za-z0-9_-]{8,}|dfg_cfm_[A-Za-z0-9_-]{8,}|dfg_apr_[A-Za-z0-9_-]{8,}|AIza[0-9A-Za-z_-]{16,}|gh[pousr]_[A-Za-z0-9]{16,}|xox[baprs]-[A-Za-z0-9-]{10,})`)
)

func redactUpstreamSecrets(s string) string {
	s = reUpstreamBearer.ReplaceAllString(s, "Bearer [REDACTED]")
	s = reUpstreamAPIKeys.ReplaceAllString(s, "[REDACTED]")
	return s
}

func extractInsufficientBalanceError(status int, body []byte, cfg *ProviderSecret) *platform.AppError {
	var parsed struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   *struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)

	errCode := strings.ToUpper(strings.TrimSpace(parsed.Code))
	errMsg := strings.TrimSpace(parsed.Message)
	if parsed.Error != nil {
		if c := strings.ToUpper(strings.TrimSpace(parsed.Error.Code)); c != "" {
			errCode = c
		} else if t := strings.ToUpper(strings.TrimSpace(parsed.Error.Type)); t != "" {
			errCode = t
		}
		if m := strings.TrimSpace(parsed.Error.Message); m != "" {
			errMsg = m
		}
	}

	isInsufficient := status == http.StatusPaymentRequired ||
		errCode == "INSUFFICIENT_BALANCE" ||
		errCode == "INSUFFICIENT_QUOTA" ||
		strings.Contains(strings.ToUpper(string(body)), "INSUFFICIENT_BALANCE")
	if !isInsufficient {
		return nil
	}

	msg := "Tokeny 积分余额不足，请前往充值或领取积分后继续使用 AI 大模型生成"
	if errMsg != "" {
		clean := redactUpstreamSecrets(errMsg)
		if len(clean) > 200 {
			clean = clean[:200]
		}
		msg = clean
	}

	details := map[string]any{
		"reason":       "ai_credits_exceeded",
		"upstreamCode": "INSUFFICIENT_BALANCE",
		"status":       status,
	}
	rechargeURL := ""
	if cfg != nil && strings.TrimSpace(cfg.RechargeURL) != "" {
		rechargeURL = strings.TrimSpace(cfg.RechargeURL)
	} else if cfg != nil && cfg.Managed {
		rechargeURL = "https://tokeny-ai.com/membership"
	}
	if rechargeURL != "" {
		details["rechargeUrl"] = rechargeURL
	}
	return platform.NewError(http.StatusPaymentRequired, ErrCodeQuotaExceeded, msg, false, details)
}

func mapUpstreamHTTPError(status int, body []byte) error {
	return mapUpstreamHTTPErrorWithCfg(status, body, nil)
}

func mapUpstreamHTTPErrorWithCfg(status int, body []byte, cfg *ProviderSecret) error {
	if quotaErr := extractInsufficientBalanceError(status, body, cfg); quotaErr != nil {
		return quotaErr
	}
	snippet := redactUpstreamSecrets(strings.TrimSpace(string(body)))
	if len(snippet) > 256 {
		snippet = snippet[:256]
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return platform.NewError(http.StatusUnauthorized, ErrCodeProviderAuthFailed, "upstream LLM rejected credentials: "+snippet, false, map[string]any{"reason": "upstream_unauthorized", "status": status})
	case status == http.StatusTooManyRequests:
		return platform.NewError(http.StatusTooManyRequests, ErrCodeProviderRateLimited, "upstream LLM rate limited: "+snippet, true, map[string]any{"reason": "upstream_rate_limited", "status": status})
	case status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout:
		return platform.NewError(http.StatusGatewayTimeout, ErrCodeProviderTimeout, "upstream LLM timed out", true, map[string]any{"reason": "upstream_timeout", "status": status})
	default:
		return platform.NewError(http.StatusBadGateway, "DFG_AI_UPSTREAM_ERROR", fmt.Sprintf("upstream LLM HTTP %d: %s", status, snippet), status >= 500, map[string]any{"status": status})
	}
}

func unwrapNetErr(err error) error {
	var ae *platform.AppError
	if errors.As(err, &ae) {
		return ae
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return platform.NewError(http.StatusGatewayTimeout, ErrCodeProviderTimeout, "upstream LLM request timed out", true, map[string]any{"reason": "upstream_timeout"})
	}
	return err
}

func applySafeExtraHeaders(req *http.Request, extra map[string]string) {
	for k, v := range extra {
		req.Header.Set(k, v)
	}
}

// ---- 1. OpenAI / DeepSeek / Qwen / OpenAI-Compatible Adapter ----

type openAICompatAdapter struct {
	client *http.Client
}

func (a *openAICompatAdapter) Protocol() string { return "openai_compat" }

func (a *openAICompatAdapter) StreamChat(ctx context.Context, cfg *ProviderSecret, req ChatRequest, onDelta func(string)) (*ChatResponse, error) {
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = cfg.MaxTokens
	}
	if maxTok <= 0 {
		maxTok = 4096
	}
	temp := req.Temperature
	if temp <= 0 {
		temp = cfg.Temperature
	}
	if temp <= 0 {
		temp = 0.2
	}

	doRequest := func(minimal bool) (*http.Response, error) {
		body := map[string]any{
			"model":      cfg.Model,
			"messages":   req.Messages,
			"stream":     true,
			"max_tokens": maxTok,
		}
		if !minimal {
			body["stream_options"] = map[string]any{"include_usage": true}
			body["temperature"] = temp
			if req.JSONMode && cfg.SupportsJSONMode {
				body["response_format"] = map[string]string{"type": "json_object"}
			}
		}
		payload, merr := json.Marshal(body)
		if merr != nil {
			return nil, merr
		}
		httpReq, rerr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if rerr != nil {
			return nil, rerr
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if cfg.APIKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
		}
		applySafeExtraHeaders(httpReq, cfg.ExtraHeaders)
		return a.client.Do(httpReq)
	}

	resp, err := doRequest(false)
	if err != nil {
		return nil, unwrapNetErr(err)
	}
	// Reasoning / compat models (e.g. o1/o3/deepseek-reasoner/Anthropic-compat) may reject
	// response_format, temperature, or stream_options with HTTP 400; retry once cleanly without them.
	if resp.StatusCode == http.StatusBadRequest {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		retryResp, retryErr := doRequest(true)
		if retryErr != nil {
			return nil, mapUpstreamHTTPErrorWithCfg(http.StatusBadRequest, errBody, cfg)
		}
		resp = retryResp
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, mapUpstreamHTTPErrorWithCfg(resp.StatusCode, errBody, cfg)
	}

	limited := &countingLimitReader{r: resp.Body, max: MaxUpstreamBodyBytes}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))

	// Handle non-SSE plain JSON fallback gracefully
	if strings.Contains(ct, "application/json") {
		raw, err := io.ReadAll(limited)
		if err != nil {
			return nil, err
		}
		var parsed struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, err
		}
		txt := ""
		if len(parsed.Choices) > 0 {
			txt = parsed.Choices[0].Message.Content
		}
		if onDelta != nil && txt != "" {
			onDelta(txt)
		}
		return &ChatResponse{Content: txt, PromptTokens: parsed.Usage.PromptTokens, CompletionTokens: parsed.Usage.CompletionTokens}, nil
	}

	// Parse standard OpenAI SSE stream
	var content strings.Builder
	var promptTok, compTok int64
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err == nil {
			if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != "" {
				delta := chunk.Choices[0].Delta.Content
				content.WriteString(delta)
				if onDelta != nil {
					onDelta(delta)
				}
			}
			if chunk.Usage != nil {
				promptTok = chunk.Usage.PromptTokens
				compTok = chunk.Usage.CompletionTokens
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, unwrapNetErr(err)
	}
	return &ChatResponse{Content: content.String(), PromptTokens: promptTok, CompletionTokens: compTok}, nil
}

func (a *openAICompatAdapter) HealthCheck(ctx context.Context, cfg *ProviderSecret) error {
	_, err := a.StreamChat(ctx, cfg, ChatRequest{
		Messages:  []ChatMessage{{Role: "user", Content: `Reply {"ok":true}`}},
		MaxTokens: 8,
		JSONMode:  false,
	}, nil)
	return err
}

// ---- 2. Anthropic Claude Adapter ----

type anthropicAdapter struct {
	client *http.Client
}

func (a *anthropicAdapter) Protocol() string { return "anthropic" }

// normalizeBaseURLStripV1 trims trailing slashes and an optional trailing "/v1"
// (case-insensitive) so Ollama (/api/chat, /api/tags) and Anthropic (/v1/messages)
// work regardless of whether the user configured a bare host URL or a /v1 suffix.
func normalizeBaseURLStripV1(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if len(base) >= 3 && strings.EqualFold(base[len(base)-3:], "/v1") {
		base = strings.TrimRight(base[:len(base)-3], "/")
	}
	return base
}

func (a *anthropicAdapter) StreamChat(ctx context.Context, cfg *ProviderSecret, req ChatRequest, onDelta func(string)) (*ChatResponse, error) {
	endpoint := normalizeBaseURLStripV1(cfg.BaseURL) + "/v1/messages"
	var sysParts []string
	var msgs []map[string]string
	for _, m := range req.Messages {
		if m.Role == "system" {
			sysParts = append(sysParts, m.Content)
		} else {
			msgs = append(msgs, map[string]string{"role": m.Role, "content": m.Content})
		}
	}
	prefilledBrace := false
	if req.JSONMode {
		msgs = append(msgs, map[string]string{"role": "assistant", "content": "{"})
		prefilledBrace = true
	}
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = cfg.MaxTokens
	}
	if maxTok <= 0 {
		maxTok = 4096
	}
	body := map[string]any{
		"model":      cfg.Model,
		"max_tokens": maxTok,
		"stream":     true,
		"messages":   msgs,
	}
	if len(sysParts) > 0 {
		body["system"] = strings.Join(sysParts, "\n")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", cfg.APIKey)
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	applySafeExtraHeaders(httpReq, cfg.ExtraHeaders)

	resp, err := a.client.Do(httpReq)
	if err != nil {
		return nil, unwrapNetErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, mapUpstreamHTTPErrorWithCfg(resp.StatusCode, errBody, cfg)
	}

	limited := &countingLimitReader{r: resp.Body, max: MaxUpstreamBodyBytes}
	var content strings.Builder
	if prefilledBrace {
		content.WriteByte('{')
	}
	var promptTok, compTok int64
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var ev struct {
			Type  string `json:"type"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
			Message struct {
				Usage struct {
					InputTokens int64 `json:"input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Usage struct {
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err == nil {
			switch ev.Type {
			case "message_start":
				promptTok = ev.Message.Usage.InputTokens
			case "content_block_delta":
				if ev.Delta.Text != "" {
					content.WriteString(ev.Delta.Text)
					if onDelta != nil {
						onDelta(ev.Delta.Text)
					}
				}
			case "message_delta":
				compTok = ev.Usage.OutputTokens
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, unwrapNetErr(err)
	}
	return &ChatResponse{Content: content.String(), PromptTokens: promptTok, CompletionTokens: compTok}, nil
}

func (a *anthropicAdapter) HealthCheck(ctx context.Context, cfg *ProviderSecret) error {
	_, err := a.StreamChat(ctx, cfg, ChatRequest{
		Messages:  []ChatMessage{{Role: "user", Content: "ping"}},
		MaxTokens: 8,
	}, nil)
	return err
}

// ---- 3. Ollama NDJSON Adapter ----

type ollamaAdapter struct {
	client *http.Client
}

func (a *ollamaAdapter) Protocol() string { return "ollama" }

func (a *ollamaAdapter) StreamChat(ctx context.Context, cfg *ProviderSecret, req ChatRequest, onDelta func(string)) (*ChatResponse, error) {
	endpoint := normalizeBaseURLStripV1(cfg.BaseURL) + "/api/chat"
	body := map[string]any{
		"model":    cfg.Model,
		"messages": req.Messages,
		"stream":   true,
	}
	if req.JSONMode {
		body["format"] = "json"
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	applySafeExtraHeaders(httpReq, cfg.ExtraHeaders)

	resp, err := a.client.Do(httpReq)
	if err != nil {
		return nil, unwrapNetErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, mapUpstreamHTTPErrorWithCfg(resp.StatusCode, errBody, cfg)
	}

	limited := &countingLimitReader{r: resp.Body, max: MaxUpstreamBodyBytes}
	var content strings.Builder
	var promptTok, compTok int64
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var chunk struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			Done            bool  `json:"done"`
			PromptEvalCount int64 `json:"prompt_eval_count"`
			EvalCount       int64 `json:"eval_count"`
		}
		if err := json.Unmarshal([]byte(line), &chunk); err == nil {
			if chunk.Message.Content != "" {
				content.WriteString(chunk.Message.Content)
				if onDelta != nil {
					onDelta(chunk.Message.Content)
				}
			}
			if chunk.Done {
				promptTok = chunk.PromptEvalCount
				compTok = chunk.EvalCount
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, unwrapNetErr(err)
	}
	return &ChatResponse{Content: content.String(), PromptTokens: promptTok, CompletionTokens: compTok}, nil
}

func (a *ollamaAdapter) HealthCheck(ctx context.Context, cfg *ProviderSecret) error {
	endpoint := normalizeBaseURLStripV1(cfg.BaseURL) + "/api/tags"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := a.client.Do(httpReq)
	if err != nil {
		return unwrapNetErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return mapUpstreamHTTPError(resp.StatusCode, errBody)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return err
	}
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &tags); err != nil {
		return err
	}
	for _, m := range tags.Models {
		if m.Name == cfg.Model || strings.HasPrefix(m.Name, cfg.Model+":") {
			return nil
		}
	}
	return ErrProviderConfigInvalid("ollama_model_missing", fmt.Sprintf("Ollama model %q not found; run: ollama pull %s", cfg.Model, cfg.Model))
}

// countingLimitReader returns ErrUpstreamTooLarge() as soon as total bytes exceed max.
type countingLimitReader struct {
	r    io.Reader
	read int64
	max  int64
}

func (c *countingLimitReader) Read(p []byte) (int, error) {
	if c.read > c.max {
		return 0, ErrUpstreamTooLarge()
	}
	rem := c.max - c.read + 1
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := c.r.Read(p)
	c.read += int64(n)
	if c.read > c.max {
		return 0, ErrUpstreamTooLarge()
	}
	return n, err
}
