package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestDiagramForgeOAuth21AndMCPFullFlow(t *testing.T) {
	_, ts := newTestServer(t, func(cfg *Config) {
		cfg.ApprovalBaseURL = ""
	})
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// 1. Discovery RFC 9728 + RFC 8414
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration"} {
		resp, err := http.Get(ts.URL + p)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("GET %s failed: %v %v", p, resp, err)
		}
		resp.Body.Close()
	}

	// 2. Unauth /mcp returns 401 with WWW-Authenticate resource_metadata
	req401, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	resp401, err := noRedir.Do(req401)
	if err != nil {
		t.Fatal(err)
	}
	resp401.Body.Close()
	if resp401.StatusCode != 401 || !strings.Contains(resp401.Header.Get("WWW-Authenticate"), "oauth-protected-resource") {
		t.Fatalf("expected 401 + WWW-Authenticate, got %d %q", resp401.StatusCode, resp401.Header.Get("WWW-Authenticate"))
	}

	// 3. DCR
	regResp, err := http.Post(ts.URL+"/oauth/register", "application/json", strings.NewReader(`{
		"client_name": "Tokeny Desktop",
		"redirect_uris": ["http://127.0.0.1:49501/callback"]
	}`))
	if err != nil || regResp.StatusCode != 201 {
		t.Fatalf("DCR failed: %v %v", regResp, err)
	}
	var dcr struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(regResp.Body).Decode(&dcr)
	regResp.Body.Close()

	// 4. Authorize GET + POST (AutoLoginUnsafe loopback demo admin)
	verifier := "diagramforge_pkce_verifier_0123456789_ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {dcr.ClientID},
		"redirect_uri":          {"http://127.0.0.1:49501/callback"},
		"scope":                 {"mcp:invoke doc:read doc:write ai:invoke"},
		"state":                 {"dfg_st_1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	getAuth, err := noRedir.Get(ts.URL + "/oauth/authorize?" + q.Encode())
	if err != nil || getAuth.StatusCode != 200 {
		t.Fatalf("GET authorize expected 200, got %v %v", getAuth, err)
	}
	hb, _ := io.ReadAll(getAuth.Body)
	getAuth.Body.Close()
	csrf := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(string(hb))[1]
	wsID := regexp.MustCompile(`<option value="([^"]+)"`).FindStringSubmatch(string(hb))[1]

	form := url.Values{
		"csrf_token":            {csrf},
		"client_id":             {dcr.ClientID},
		"redirect_uri":          {"http://127.0.0.1:49501/callback"},
		"state":                 {"dfg_st_1"},
		"scope":                 {"mcp:invoke doc:read doc:write ai:invoke"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"workspace_id":          {wsID},
		"decision":              {"approve"},
	}
	postAuth, _ := http.NewRequest("POST", ts.URL+"/oauth/authorize", strings.NewReader(form.Encode()))
	postAuth.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Simulate real Chromium form POST from Referrer-Policy: no-referrer consent page
	postAuth.Header.Set("Origin", "null")
	for _, c := range getAuth.Cookies() {
		postAuth.AddCookie(c)
	}
	appResp, _ := noRedir.Do(postAuth)
	appResp.Body.Close()
	if appResp.StatusCode != 302 {
		t.Fatalf("POST authorize expected 302, got %d", appResp.StatusCode)
	}
	loc, _ := url.Parse(appResp.Header.Get("Location"))
	code := loc.Query().Get("code")

	// 5. Exchange code for OAuth tokens
	tokResp, _ := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {dcr.ClientID},
		"redirect_uri":  {"http://127.0.0.1:49501/callback"},
		"code":          {code},
		"code_verifier": {verifier},
	})
	if tokResp.StatusCode != 200 {
		t.Fatalf("token exchange expected 200, got %d", tokResp.StatusCode)
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&tok)
	tokResp.Body.Close()
	if !strings.HasPrefix(tok.AccessToken, "dfg_oa_") {
		t.Fatalf("unexpected access_token: %s", tok.AccessToken)
	}

	// 6. Invoke /mcp with OAuth access token (initialize + notifications/initialized + tools/list + list_documents)
	callMCP := func(payload, sessionID string) (*http.Response, string) {
		req, _ := http.NewRequest("POST", ts.URL+"/mcp", bytes.NewBufferString(payload))
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		r, err := noRedir.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return r, string(b)
	}
	rInit, initBody := callMCP(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"Tokeny","version":"1.0"}}}`, "")
	if rInit.StatusCode != 200 || !strings.Contains(initBody, "protocolVersion") {
		t.Fatalf("mcp init failed: %d %s", rInit.StatusCode, initBody)
	}
	sessID := rInit.Header.Get("Mcp-Session-Id")
	rList, listBody := callMCP(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_documents","arguments":{"workspaceId":"`+wsID+`"}}}`, sessID)
	if rList.StatusCode != 200 || strings.Contains(listBody, `"isError":true`) {
		t.Fatalf("mcp list_documents failed: %d %s", rList.StatusCode, listBody)
	}

	// 7. REST API /api/v1/workspaces with OAuth Bearer token
	wsReq, _ := http.NewRequest("GET", ts.URL+"/api/v1/workspaces", nil)
	wsReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	wsResp, _ := noRedir.Do(wsReq)
	wsResp.Body.Close()
	if wsResp.StatusCode != 200 {
		t.Fatalf("REST /api/v1/workspaces with OAuth Bearer expected 200, got %d", wsResp.StatusCode)
	}

	// 8. Refresh rotation + revoke
	rotResp, _ := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {dcr.ClientID},
		"refresh_token": {tok.RefreshToken},
	})
	if rotResp.StatusCode != 200 {
		t.Fatalf("refresh expected 200, got %d", rotResp.StatusCode)
	}
	var tok2 struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(rotResp.Body).Decode(&tok2)
	rotResp.Body.Close()

	revResp, _ := http.PostForm(ts.URL+"/oauth/revoke", url.Values{
		"client_id": {dcr.ClientID},
		"token":     {tok2.AccessToken},
	})
	revResp.Body.Close()
	reqAfter, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"ping"}`))
	reqAfter.Header.Set("Authorization", "Bearer "+tok2.AccessToken)
	rAfter, _ := noRedir.Do(reqAfter)
	rAfter.Body.Close()
	if rAfter.StatusCode != 401 {
		t.Fatalf("revoked token expected 401, got %d", rAfter.StatusCode)
	}
}
