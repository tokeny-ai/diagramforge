package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// testEnv encapsulates an isolated SQLite DB, KeyRing, DBHashChainSink, controllable clock, and auth.Service.
type testEnv struct {
	db      *storage.SQLiteStore
	keyRing *KeyRing
	audit   *DBHashChainSink
	svc     *Service
	clockMu sync.Mutex
	now     time.Time
}

func newTestEnv(t *testing.T, opts ...func(*Config)) *testEnv {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "auth_test.db")
	db, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenAndInitSQLite: %v", err)
	}

	masterKey := bytes.Repeat([]byte{0x42}, 32)
	kr, err := NewKeyRing(1, masterKey, nil)
	if err != nil {
		t.Fatalf("NewKeyRing: %v", err)
	}

	env := &testEnv{
		db:      db,
		keyRing: kr,
		now:     time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	}
	clockFn := func() time.Time {
		env.clockMu.Lock()
		defer env.clockMu.Unlock()
		return env.now
	}

	auditSink, err := NewDBHashChainSink(AuditSinkConfig{
		DB:            db,
		KeyRing:       kr,
		Clock:         clockFn,
		FlushInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewDBHashChainSink: %v", err)
	}
	env.audit = auditSink

	cfg := Config{
		DB:      db,
		KeyRing: kr,
		Audit:   auditSink,
		Clock:   clockFn,
	}
	for _, fn := range opts {
		fn(&cfg)
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	env.svc = svc

	t.Cleanup(func() {
		_ = env.audit.Close(context.Background())
		_ = env.db.Close()
	})
	return env
}

func (e *testEnv) advance(d time.Duration) {
	e.clockMu.Lock()
	e.now = e.now.Add(d)
	e.clockMu.Unlock()
}

func (e *testEnv) seedTenant(t *testing.T, tenantID, slug, name string) {
	t.Helper()
	nowMs := e.now.UnixMilli()
	err := e.db.WriteTx(context.Background(), func(ctx context.Context, tx storage.Querier) error {
		q := e.db.Rebind(`
			INSERT INTO dfg_tenants (id, slug, name, plan, status, quota_json, watermark_json, branding_json, created_at, updated_at, deleted_at)
			VALUES (?, ?, ?, 'team', 'active', '{}', '{}', '{}', ?, ?, 0)
		`)
		_, err := tx.ExecContext(ctx, q, tenantID, slug, name, nowMs, nowMs)
		return err
	})
	if err != nil {
		t.Fatalf("seedTenant %s: %v", tenantID, err)
	}
}

func (e *testEnv) seedSharedDoc(t *testing.T, tenantID, workspaceID, docID, shareMode, rawShareToken string, expiresAt int64) {
	t.Helper()
	nowMs := e.now.UnixMilli()
	shareHash := ""
	if rawShareToken != "" {
		shareHash = SHA256Hex([]byte(rawShareToken))
	}
	err := e.db.WriteTx(context.Background(), func(ctx context.Context, tx storage.Querier) error {
		q := e.db.Rebind(`
			INSERT INTO dfg_documents (
				id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
				share_mode, share_token_hash, share_expires_at, created_by, updated_by, created_at, updated_at, deleted_at
			) VALUES (?, ?, ?, 'Shared Arch Doc', '', 'formal', 'light', 'active', ?, ?, ?, 'usr_seed', 'usr_seed', ?, ?, 0)
		`)
		_, err := tx.ExecContext(ctx, q, docID, tenantID, workspaceID, shareMode, shareHash, expiresAt, nowMs, nowMs)
		return err
	})
	if err != nil {
		t.Fatalf("seedSharedDoc %s: %v", docID, err)
	}
}

func assertAppError(t *testing.T, err error, wantStatus int, wantCode string) *platform.AppError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected AppError(%d, %s), got nil", wantStatus, wantCode)
	}
	var ae *platform.AppError
	if !errors.As(err, &ae) {
		t.Fatalf("expected *platform.AppError, got %T: %v", err, err)
	}
	if wantStatus > 0 && ae.HTTPStatus != wantStatus {
		t.Fatalf("expected HTTP status %d, got %d (code=%s, msg=%s)", wantStatus, ae.HTTPStatus, ae.Code, ae.Message)
	}
	if wantCode != "" && ae.Code != wantCode {
		t.Fatalf("expected error code %s, got %s (status=%d, msg=%s)", wantCode, ae.Code, ae.HTTPStatus, ae.Message)
	}
	return ae
}

// =============================================================================
// T-01: HKDF Subkey Physical Isolation & Master Key Loading Guard
// =============================================================================
func TestT01_HKDFSubkeyIsolationAndMasterKeyGuard(t *testing.T) {
	master := bytes.Repeat([]byte{0x7a}, 32)
	kr, err := NewKeyRing(1, master, nil)
	if err != nil {
		t.Fatalf("NewKeyRing: %v", err)
	}
	subkeys := map[string][]byte{
		"byok":  kr.BYOKKey(),
		"audit": kr.AuditKey(),
		"jwt":   kr.JWTKey(),
		"l3":    kr.L3Key(),
	}
	for name, k := range subkeys {
		if len(k) != 32 {
			t.Fatalf("subkey %s len = %d, want 32", name, len(k))
		}
		if bytes.Equal(k, master) {
			t.Fatalf("subkey %s must not equal raw master key", name)
		}
	}
	names := []string{"byok", "audit", "jwt", "l3"}
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if bytes.Equal(subkeys[names[i]], subkeys[names[j]]) {
				t.Fatalf("subkeys %s and %s must be physically isolated", names[i], names[j])
			}
		}
	}

	// SaaS mode missing DFG_MASTER_KEY MUST Fail-Fast
	_, _, err = LoadOrGenerateMasterKey(filepath.Join(t.TempDir(), ".master.key"), true, "")
	assertAppError(t, err, 500, "DFG_CORE_CRYPTO_ERROR")

	// CE mode auto-generates and reloads identically
	keyFile := filepath.Join(t.TempDir(), ".master.key")
	k1, created, err := LoadOrGenerateMasterKey(keyFile, false, "")
	if err != nil || !created || len(k1) != 32 {
		t.Fatalf("CE auto-generate master key failed: created=%v len=%d err=%v", created, len(k1), err)
	}
	k2, created2, err := LoadOrGenerateMasterKey(keyFile, false, "")
	if err != nil || created2 || !bytes.Equal(k1, k2) {
		t.Fatalf("CE reload master key mismatch: created=%v err=%v", created2, err)
	}
}

// =============================================================================
// T-02: Argon2id Register, Login, Atomic Refresh, GetMe, ChangePassword & Callback
// =============================================================================
func TestT02_RegisterLoginRefreshChangePassword(t *testing.T) {
	ctx := context.Background()
	var (
		bumpedTenant string
		bumpedUser   string
		bumpedVer    int
		bumpCalls    int
	)
	env := newTestEnv(t, func(cfg *Config) {
		cfg.OnTokenVersionBumped = func(_ context.Context, tid, uid string, newVer int) {
			bumpedTenant = tid
			bumpedUser = uid
			bumpedVer = newVer
			bumpCalls++
		}
	})

	// 1. Register
	sess, err := env.svc.Register(ctx, RegisterInput{
		Email:       "Architect@Example.COM ",
		DisplayName: "张架构",
		Password:    "Correct-Horse-Battery-Staple!",
		ClientIP:    "10.0.0.1",
	})
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if sess.CookieName != "__Host-dfg_session" || sess.ExpiresInSec != 900 {
		t.Fatalf("unexpected session metadata: %+v", sess)
	}
	if sess.User.Email != "architect@example.com" || !sess.User.IsTenantAdmin {
		t.Fatalf("expected normalized email & first-user tenant admin, got %+v", sess.User)
	}

	// Verify Argon2id PHC string in DB matches RFC 9106 m=65536,t=3,p=1
	var storedHash string
	if err := env.db.Read().QueryRowContext(ctx, `SELECT password_hash FROM dfg_users WHERE id = ?`, sess.User.ID).Scan(&storedHash); err != nil {
		t.Fatalf("query password_hash: %v", err)
	}
	if !strings.HasPrefix(storedHash, "$argon2id$v=19$m=65536,t=3,p=1$") {
		t.Fatalf("unexpected Argon2id PHC format: %s", storedHash)
	}

	// 2. Login
	loginSess, err := env.svc.Login(ctx, LoginInput{
		Email:    "architect@example.com",
		Password: "Correct-Horse-Battery-Staple!",
		ClientIP: "10.0.0.1",
	})
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	// 3. Atomic Refresh rotation
	refreshed, err := env.svc.Refresh(ctx, RefreshInput{
		RefreshToken: loginSess.RefreshToken,
		ClientIP:     "10.0.0.1",
	})
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if refreshed.RefreshToken == loginSess.RefreshToken {
		t.Fatalf("refresh must rotate token")
	}

	// Verify old refresh token is revoked=1 in DB
	var oldRevoked int
	if err := env.db.Read().QueryRowContext(ctx,
		`SELECT revoked FROM dfg_refresh_tokens WHERE token_hash = ?`,
		SHA256Hex([]byte(loginSess.RefreshToken)),
	).Scan(&oldRevoked); err != nil || oldRevoked != 1 {
		t.Fatalf("expected old refresh token revoked=1, got %d err=%v", oldRevoked, err)
	}

	// 4. Authenticate & GetMe
	rc, err := env.svc.Authenticate(ctx, ext.AuthInput{
		BearerToken: refreshed.AccessToken,
		ClientIP:    "10.0.0.1",
	})
	if err != nil {
		t.Fatalf("Authenticate JWT failed: %v", err)
	}
	me, err := env.svc.GetMe(ctx, rc)
	if err != nil {
		t.Fatalf("GetMe failed: %v", err)
	}
	if me.User.ID != sess.User.ID || me.TenantID != storage.TenantDefaultID {
		t.Fatalf("GetMe mismatch: %+v", me)
	}

	// 5. ChangePassword bumps token_version, invokes callback, invalidates old JWT
	if err := env.svc.ChangePassword(ctx, rc, ChangePasswordInput{
		OldPassword: "Correct-Horse-Battery-Staple!",
		NewPassword: "Brand-New-Strong-Password-2026!",
	}); err != nil {
		t.Fatalf("ChangePassword failed: %v", err)
	}
	if bumpCalls != 1 || bumpedTenant != storage.TenantDefaultID || bumpedUser != sess.User.ID || bumpedVer != 2 {
		t.Fatalf("OnTokenVersionBumped not invoked correctly: calls=%d tid=%s uid=%s ver=%d", bumpCalls, bumpedTenant, bumpedUser, bumpedVer)
	}
	_, err = env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: refreshed.AccessToken})
	assertAppError(t, err, 401, "DFG_AUTH_TOKEN_REVOKED")

	// Login with new password succeeds
	newSess, err := env.svc.Login(ctx, LoginInput{
		Email:    "architect@example.com",
		Password: "Brand-New-Strong-Password-2026!",
		ClientIP: "10.0.0.1",
	})
	if err != nil {
		t.Fatalf("Login with new password failed: %v", err)
	}
	// Logout(allSessions=true) bumps token_version again
	newRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: newSess.AccessToken})
	if err := env.svc.Logout(ctx, newRC, LogoutInput{RefreshToken: newSess.RefreshToken, AllSessions: true}); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}
	if bumpedVer != 3 {
		t.Fatalf("expected token_version 3 after Logout(AllSessions), got %d", bumpedVer)
	}
	_, err = env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: newSess.AccessToken})
	assertAppError(t, err, 401, "DFG_AUTH_TOKEN_REVOKED")
}

// =============================================================================
// T-03: Workspace CRUD & 3-Role (owner/editor/viewer) Permission Matrix
// =============================================================================
func TestT03_WorkspaceAndThreeRolesMatrix(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	ownerSess, _ := env.svc.Register(ctx, RegisterInput{Email: "owner@t3.dev", Password: "Password123!"})
	editorSess, _ := env.svc.Register(ctx, RegisterInput{Email: "editor@t3.dev", Password: "Password123!"})
	viewerSess, _ := env.svc.Register(ctx, RegisterInput{Email: "viewer@t3.dev", Password: "Password123!"})

	ownerRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: ownerSess.AccessToken})
	editorRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: editorSess.AccessToken})
	viewerRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: viewerSess.AccessToken})

	wks, err := env.svc.CreateWorkspace(ctx, ownerRC, CreateWorkspaceInput{
		Slug:         "core-arch",
		Name:         "核心架构部",
		DefaultStyle: "formal",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.svc.AddWorkspaceMember(ctx, ownerRC, wks.ID, editorSess.User.ID, "editor"); err != nil {
		t.Fatalf("AddWorkspaceMember editor: %v", err)
	}
	if _, err := env.svc.AddWorkspaceMember(ctx, ownerRC, wks.ID, viewerSess.User.ID, "viewer"); err != nil {
		t.Fatalf("AddWorkspaceMember viewer: %v", err)
	}

	docRef := ext.ResourceRef{Kind: "document", TenantID: storage.TenantDefaultID, WorkspaceID: wks.ID, ResourceID: "doc_01aaaaaaaaaaaaaaaaaaaaaaaa"}
	wksRef := ext.ResourceRef{Kind: "workspace", TenantID: storage.TenantDefaultID, WorkspaceID: wks.ID, ResourceID: wks.ID}

	// Owner can admin workspace & write doc
	if dec, err := env.svc.Evaluate(ctx, ownerRC, ActionWorkspaceAdmin, wksRef); err != nil || !dec.Allowed {
		t.Fatalf("owner should have workspace:admin: dec=%+v err=%v", dec, err)
	}
	// Editor can read workspace & write doc, but NOT workspace:admin
	if dec, err := env.svc.Evaluate(ctx, editorRC, ActionDocWrite, docRef); err != nil || !dec.Allowed {
		t.Fatalf("editor should have doc:write: dec=%+v err=%v", dec, err)
	}
	_, err = env.svc.AddWorkspaceMember(ctx, editorRC, wks.ID, viewerSess.User.ID, "owner")
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// Viewer can read & layout:compute, but NOT doc:write
	if dec, err := env.svc.Evaluate(ctx, viewerRC, ActionDocRead, docRef); err != nil || !dec.Allowed {
		t.Fatalf("viewer should have doc:read: dec=%+v err=%v", dec, err)
	}
	if dec, err := env.svc.Evaluate(ctx, viewerRC, ActionLayoutCompute, docRef); err != nil || !dec.Allowed {
		t.Fatalf("viewer should have layout:compute: dec=%+v err=%v", dec, err)
	}
	dec, err := env.svc.Evaluate(ctx, viewerRC, ActionDocWrite, docRef)
	if dec.Allowed {
		t.Fatalf("viewer must not have doc:write")
	}
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// Archiving workspace blocks member mutations
	archived := "archived"
	if _, err := env.svc.UpdateWorkspace(ctx, ownerRC, wks.ID, UpdateWorkspaceInput{Status: &archived}); err != nil {
		t.Fatalf("archive workspace: %v", err)
	}
	_, err = env.svc.UpdateWorkspaceMemberRole(ctx, ownerRC, wks.ID, viewerSess.User.ID, "editor")
	assertAppError(t, err, 409, "DFG_CORE_WORKSPACE_ARCHIVED")
}

// =============================================================================
// T-04: API/MCP Key Issuance & WorkspaceRole ∩ KeyScopes Strict Intersection
// =============================================================================
func TestT04_APIKeyIssuanceAndRoleScopeIntersection(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	ownerSess, _ := env.svc.Register(ctx, RegisterInput{Email: "owner@t4.dev", Password: "Password123!"})
	viewerSess, _ := env.svc.Register(ctx, RegisterInput{Email: "viewer@t4.dev", Password: "Password123!"})
	ownerRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: ownerSess.AccessToken})
	viewerRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: viewerSess.AccessToken})

	wksA, _ := env.svc.CreateWorkspace(ctx, ownerRC, CreateWorkspaceInput{Slug: "wks-a", Name: "Space A"})
	wksB, _ := env.svc.CreateWorkspace(ctx, ownerRC, CreateWorkspaceInput{Slug: "wks-b", Name: "Space B"})
	_, _ = env.svc.AddWorkspaceMember(ctx, ownerRC, wksA.ID, viewerSess.User.ID, "viewer")

	// 1. Owner issues read-only MCP token bound to wksA
	ownerMCP, err := env.svc.CreateAPIKey(ctx, ownerRC, CreateAPIKeyInput{
		WorkspaceID: wksA.ID,
		Kind:        "mcp_token",
		Name:        "Cursor ReadOnly MCP",
		Scopes:      []string{ActionDocRead},
	})
	if err != nil {
		t.Fatalf("CreateAPIKey owner mcp_token: %v", err)
	}
	if !strings.HasPrefix(ownerMCP.PlainSecret, "dfg_key_") {
		t.Fatalf("expected dfg_key_ prefix, got %s", ownerMCP.PlainSecret)
	}
	// Verify DB stores ONLY SHA-256 hash and empty encrypted_secret
	var dbHash, dbEnc string
	if err := env.db.Read().QueryRowContext(ctx,
		`SELECT secret_hash, encrypted_secret FROM dfg_api_keys WHERE id = ?`, ownerMCP.ID,
	).Scan(&dbHash, &dbEnc); err != nil {
		t.Fatalf("query db api_key: %v", err)
	}
	if dbHash != SHA256Hex([]byte(ownerMCP.PlainSecret)) || dbEnc != "" {
		t.Fatalf("DB must store SHA-256 hash only and empty encrypted_secret: hash=%s enc=%q", dbHash, dbEnc)
	}

	// ListAPIKeys never returns plainSecret
	keys, err := env.svc.ListAPIKeys(ctx, ownerRC, "mcp_token", 20, 0)
	if err != nil || len(keys) != 1 || keys[0].KeyPrefix != ownerMCP.PlainSecret[:14] {
		t.Fatalf("ListAPIKeys mismatch: len=%d err=%v", len(keys), err)
	}

	// Authenticate ownerMCP: doc:read allowed in wksA, doc:write denied (key_scope_denied), wksB denied (api_key_workspace_mismatch)
	mcpRC, err := env.svc.Authenticate(ctx, ext.AuthInput{APIKey: ownerMCP.PlainSecret})
	if err != nil {
		t.Fatalf("Authenticate mcp_token: %v", err)
	}
	docA := ext.ResourceRef{Kind: "document", TenantID: storage.TenantDefaultID, WorkspaceID: wksA.ID, ResourceID: "doc_01aaaaaaaaaaaaaaaaaaaaaaaa"}
	docB := ext.ResourceRef{Kind: "document", TenantID: storage.TenantDefaultID, WorkspaceID: wksB.ID, ResourceID: "doc_01bbbbbbbbbbbbbbbbbbbbbbbb"}
	if dec, err := env.svc.Evaluate(ctx, mcpRC, ActionDocRead, docA); err != nil || !dec.Allowed {
		t.Fatalf("owner mcp_token should allow doc:read in wksA: %+v %v", dec, err)
	}
	_, err = env.svc.Evaluate(ctx, mcpRC, ActionDocWrite, docA)
	assertAppError(t, err, 403, "DFG_AUTH_SCOPE_INSUFFICIENT")

	_, err = env.svc.Evaluate(ctx, mcpRC, ActionDocRead, docB)
	assertAppError(t, err, 403, "DFG_AUTH_SCOPE_INSUFFICIENT")

	// 2. Viewer issues api_token with [doc:read, doc:write]: intersection with viewer role STILL blocks doc:write!
	viewerKey, err := env.svc.CreateAPIKey(ctx, viewerRC, CreateAPIKeyInput{
		WorkspaceID: wksA.ID,
		Kind:        "api_token",
		Name:        "Viewer Wide Token",
		Scopes:      []string{ActionDocRead, ActionDocWrite},
	})
	if err != nil {
		t.Fatalf("CreateAPIKey viewer: %v", err)
	}
	vkRC, err := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: viewerKey.PlainSecret})
	if err != nil {
		t.Fatalf("Authenticate viewer key: %v", err)
	}
	if dec, err := env.svc.Evaluate(ctx, vkRC, ActionDocRead, docA); err != nil || !dec.Allowed {
		t.Fatalf("viewer key should allow doc:read: %+v %v", dec, err)
	}
	_, err = env.svc.Evaluate(ctx, vkRC, ActionDocWrite, docA)
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")
}

// =============================================================================
// T-05: Anonymous Guest ShareToken Single-Doc Strong Binding & Minimal Privilege
// =============================================================================
func TestT05_GuestShareTokenSingleDocBinding(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	ownerSess, _ := env.svc.Register(ctx, RegisterInput{Email: "owner@t5.dev", Password: "Password123!"})
	ownerRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: ownerSess.AccessToken})
	wks, _ := env.svc.CreateWorkspace(ctx, ownerRC, CreateWorkspaceInput{Slug: "share-wks", Name: "Share Space"})

	docA := "doc_01aaaaaaaaaaaaaaaaaaaaaaaa"
	docB := "doc_01bbbbbbbbbbbbbbbbbbbbbbbb"
	env.seedSharedDoc(t, storage.TenantDefaultID, wks.ID, docA, "readonly", "sh_readonly_secret_A", 0)
	env.seedSharedDoc(t, storage.TenantDefaultID, wks.ID, docB, "collab", "sh_collab_secret_B", 0)

	// 1. Readonly share session for docA
	sessA, err := env.svc.CreateShareSession(ctx, ShareSessionInput{ShareToken: "sh_readonly_secret_A", ClientIP: "192.0.2.10"})
	if err != nil {
		t.Fatalf("CreateShareSession readonly: %v", err)
	}
	if !strings.HasPrefix(sessA.GuestToken, "gst_") || sessA.BoundDocID != docA || sessA.ShareTokenHash == "" {
		t.Fatalf("unexpected share session: %+v", sessA)
	}
	guestARC, err := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: sessA.GuestToken, ClientIP: "192.0.2.10"})
	if err != nil {
		t.Fatalf("Authenticate gst_*: %v", err)
	}
	if guestARC.ActorKind != "guest" || guestARC.BoundDocID != docA || guestARC.ShareTokenHash != sessA.ShareTokenHash {
		t.Fatalf("unexpected guest RequestContext: %+v", guestARC)
	}

	refDocA := ext.ResourceRef{Kind: "document", TenantID: storage.TenantDefaultID, WorkspaceID: wks.ID, ResourceID: docA}
	refDocB := ext.ResourceRef{Kind: "document", TenantID: storage.TenantDefaultID, WorkspaceID: wks.ID, ResourceID: docB}

	// Allowed: doc:read on docA
	if dec, err := env.svc.Evaluate(ctx, guestARC, ActionDocRead, refDocA); err != nil || !dec.Allowed {
		t.Fatalf("guest readonly should read docA: %+v %v", dec, err)
	}
	// Denied: doc:write on docA (readonly)
	_, err = env.svc.Evaluate(ctx, guestARC, ActionDocWrite, refDocA)
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// 2. Collab share session for docB allows doc:read & doc:write on docB, FORBIDS doc:share & doc:admin
	sessB, err := env.svc.CreateShareSession(ctx, ShareSessionInput{ShareToken: "sh_collab_secret_B"})
	if err != nil {
		t.Fatalf("CreateShareSession collab: %v", err)
	}
	guestBRC, err := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: sessB.GuestToken})
	if err != nil {
		t.Fatalf("Authenticate gst_* collab: %v", err)
	}
	if dec, err := env.svc.Evaluate(ctx, guestBRC, ActionDocWrite, refDocB); err != nil || !dec.Allowed {
		t.Fatalf("guest collab should write docB: %+v %v", dec, err)
	}
	for _, forbiddenAction := range []string{ActionDocShare, ActionDocAdmin, ActionWorkspaceAdmin} {
		_, err = env.svc.Evaluate(ctx, guestBRC, forbiddenAction, refDocB)
		assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")
	}

	// Cross-doc IDOR: guestA accessing docB -> 404 DFG_CORE_NOT_FOUND + sync auth.idor.blocked
	_, err = env.svc.Evaluate(ctx, guestARC, ActionDocRead, refDocB)
	assertAppError(t, err, 404, "DFG_CORE_NOT_FOUND")
	logs, _ := env.audit.Query(ctx, AuditQuery{TenantID: storage.TenantDefaultID, EventType: "auth.idor.blocked"})
	if len(logs) == 0 {
		t.Fatalf("expected sync auth.idor.blocked audit record for guest cross-doc IDOR")
	}
}

// =============================================================================
// T-06: BYOK AES-256-GCM Escrow, Internal Decrypt, & baseUrl/providerType Re-entry Rule
// =============================================================================
func TestT06_BYOKEscrowAndReentryAntiTheft(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	ownerSess, _ := env.svc.Register(ctx, RegisterInput{Email: "owner@t6.dev", Password: "Password123!"})
	ownerRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: ownerSess.AccessToken})

	plainBYOK := "sk-test-secret-1234567890abcdef"
	issued, err := env.svc.CreateAPIKey(ctx, ownerRC, CreateAPIKeyInput{
		Kind:        "byok_llm",
		Provider:    "qwen",
		Name:        "Qwen Prod",
		Secret:      plainBYOK,
		EndpointURL: "https://dashscope.aliyuncs.com/compatible-mode/v1",
		MetaJSON:    `{"model":"qwen-max"}`,
		IsDefault:   true,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey byok_llm: %v", err)
	}
	// NEVER echo BYOK plaintext
	if issued.PlainSecret != "" {
		t.Fatalf("byok_llm MUST NEVER return plainSecret, got %q", issued.PlainSecret)
	}
	rawJSON, _ := json.Marshal(issued)
	if strings.Contains(string(rawJSON), plainBYOK) {
		t.Fatalf("BYOK JSON response leaked plaintext secret")
	}
	if !strings.Contains(issued.KeyPrefix, "****") {
		t.Fatalf("expected masked keyPrefix, got %s", issued.KeyPrefix)
	}

	// Verify DB envelope format v1:<nonce>:<ct> and no plaintext
	var dbEnc string
	if err := env.db.Read().QueryRowContext(ctx, `SELECT encrypted_secret FROM dfg_api_keys WHERE id = ?`, issued.ID).Scan(&dbEnc); err != nil {
		t.Fatalf("query encrypted_secret: %v", err)
	}
	if !regexp.MustCompile(`^v1:[A-Za-z0-9_-]+:[A-Za-z0-9_-]+$`).MatchString(dbEnc) || strings.Contains(dbEnc, plainBYOK) {
		t.Fatalf("unexpected encrypted_secret format: %s", dbEnc)
	}

	// Internal SecretResolver decrypts accurately
	ctxWithRC := platform.WithRequestContext(ctx, ownerRC)
	prov, ep, gotPlain, err := env.svc.ResolveBYOKSecret(ctxWithRC, issued.ID)
	if err != nil || prov != "qwen" || ep != "https://dashscope.aliyuncs.com/compatible-mode/v1" || gotPlain != plainBYOK {
		t.Fatalf("ResolveBYOKSecret mismatch: prov=%s ep=%s plain=%s err=%v", prov, ep, gotPlain, err)
	}

	// Update ONLY metadata/name without changing baseUrl or providerType -> succeeds without re-entering apiKey
	newName := "Qwen Prod Renamed"
	newMeta := `{"model":"qwen-plus"}`
	if _, err := env.svc.UpdateAPIKey(ctx, ownerRC, issued.ID, UpdateAPIKeyInput{
		Name:     &newName,
		MetaJSON: &newMeta,
	}); err != nil {
		t.Fatalf("UpdateAPIKey metadata-only should succeed: %v", err)
	}

	// P0 Anti-Theft: changing baseUrl (host/port/path) WITHOUT re-entering apiKey -> 400 DFG_AI_KEY_REENTRY_REQUIRED
	evilURL := "https://attacker.evil.example/v1"
	_, err = env.svc.UpdateAPIKey(ctx, ownerRC, issued.ID, UpdateAPIKeyInput{EndpointURL: &evilURL})
	assertAppError(t, err, 400, "DFG_AI_KEY_REENTRY_REQUIRED")

	// Changing providerType WITHOUT re-entering apiKey -> 400 DFG_AI_KEY_REENTRY_REQUIRED
	newProv := "openai_compat"
	_, err = env.svc.UpdateAPIKey(ctx, ownerRC, issued.ID, UpdateAPIKeyInput{Provider: &newProv})
	assertAppError(t, err, 400, "DFG_AI_KEY_REENTRY_REQUIRED")

	// Changing baseUrl + providerType WITH fresh apiKey -> succeeds and re-encrypts
	rotatedSecret := "sk-new-rotated-secret-99887766"
	if _, err := env.svc.UpdateAPIKey(ctx, ownerRC, issued.ID, UpdateAPIKeyInput{
		Provider:    &newProv,
		EndpointURL: &evilURL,
		Secret:      rotatedSecret,
	}); err != nil {
		t.Fatalf("UpdateAPIKey with re-entered secret should succeed: %v", err)
	}
	_, _, gotRotated, err := env.svc.ResolveBYOKSecret(ctxWithRC, issued.ID)
	if err != nil || gotRotated != rotatedSecret {
		t.Fatalf("expected rotated secret, got %q err=%v", gotRotated, err)
	}
}

// =============================================================================
// T-07: L3 High-Risk Confirmation Token Full Closed Loop
// =============================================================================
func TestT07_L3ConfirmTokenClosedLoop(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	ownerSess, _ := env.svc.Register(ctx, RegisterInput{Email: "owner@t7.dev", Password: "Password123!"})
	ownerRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: ownerSess.AccessToken})
	wks, _ := env.svc.CreateWorkspace(ctx, ownerRC, CreateWorkspaceInput{Slug: "del-wks", Name: "待删核心空间"})

	body := []byte(`{"purgeDocuments":true}`)

	// 1. Without confirm token -> 428 DFG_AUTH_CONFIRM_REQUIRED
	err := env.svc.DeleteWorkspace(ctx, ownerRC, wks.ID, "", "", body)
	assertAppError(t, err, 428, "DFG_AUTH_CONFIRM_REQUIRED")

	// 2. Issue confirm token with structured params
	cfm, err := env.svc.IssueConfirmToken(ctx, ownerRC, IssueConfirmTokenInput{
		Action:   ConfirmActionWorkspaceDelete,
		TargetID: wks.ID,
		Params:   body,
		Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("IssueConfirmToken: %v", err)
	}
	if !strings.Contains(cfm.ConfirmSummary, "待删核心空间") || !strings.HasPrefix(cfm.ConfirmToken, "dfc_v1.") {
		t.Fatalf("unexpected confirm token result: %+v", cfm)
	}

	// 3. Execute DeleteWorkspace with whitespace-variant equivalent JSON body (canonicalJSON matches!)
	equivBody := []byte(`{ "purgeDocuments" : true }`)
	if err := env.svc.DeleteWorkspace(ctx, ownerRC, wks.ID, cfm.ConfirmToken, "", equivBody); err != nil {
		t.Fatalf("DeleteWorkspace with valid confirmToken failed: %v", err)
	}

	// Verify workspace deleted_at > 0
	var delAt int64
	if err := env.db.Read().QueryRowContext(ctx, `SELECT deleted_at FROM dfg_workspaces WHERE id = ?`, wks.ID).Scan(&delAt); err != nil || delAt <= 0 {
		t.Fatalf("expected deleted_at > 0, got %d err=%v", delAt, err)
	}
	// Verify l3cfm:<jti> sentinel row exists in dfg_idempotency_records with status_code=0, response_json='{}'
	var sentinelCount int
	if err := env.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM dfg_idempotency_records WHERE tenant_id = ? AND route_key = 'l3.confirm' AND idempotency_key LIKE 'l3cfm:%' AND status_code = 0 AND response_json = '{}'`,
		storage.TenantDefaultID,
	).Scan(&sentinelCount); err != nil || sentinelCount != 1 {
		t.Fatalf("expected 1 l3cfm sentinel row, got %d err=%v", sentinelCount, err)
	}
	// Verify L3 audit auth.workspace.deleted synchronously committed
	logs, _ := env.audit.Query(ctx, AuditQuery{TenantID: storage.TenantDefaultID, EventType: "auth.workspace.deleted", RiskLevel: "L3"})
	if len(logs) != 1 || logs[0].TargetID != wks.ID {
		t.Fatalf("expected 1 L3 auth.workspace.deleted audit row, got %+v", logs)
	}

	// 4. Also verify L3 RevokeAllAPIKeys + single RevokeAPIKey
	k1, err := env.svc.CreateAPIKey(ctx, ownerRC, CreateAPIKeyInput{Kind: "api_token", Name: "K1", Scopes: []string{ActionDocRead}})
	if err != nil {
		t.Fatalf("CreateAPIKey k1: %v", err)
	}
	k2, err := env.svc.CreateAPIKey(ctx, ownerRC, CreateAPIKeyInput{Kind: "mcp_token", Name: "K2", Scopes: []string{ActionDocRead}})
	if err != nil {
		t.Fatalf("CreateAPIKey k2: %v", err)
	}
	if err := env.svc.RevokeAPIKey(ctx, ownerRC, k1.ID); err != nil {
		t.Fatalf("RevokeAPIKey k1: %v", err)
	}
	_, err = env.svc.Authenticate(ctx, ext.AuthInput{APIKey: k1.PlainSecret})
	assertAppError(t, err, 401, "DFG_AUTH_API_KEY_REVOKED")

	revokeAllBody := []byte(`{}`)
	cfmAll, err := env.svc.IssueConfirmToken(ctx, ownerRC, IssueConfirmTokenInput{
		Action: ConfirmActionAPIKeyRevokeAll, TargetID: "", Params: revokeAllBody, Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("IssueConfirmToken revoke_all: %v", err)
	}
	revokedCnt, err := env.svc.RevokeAllAPIKeys(ctx, ownerRC, cfmAll.ConfirmToken, "", RevokeAllKeysInput{}, revokeAllBody)
	if err != nil || revokedCnt != 1 {
		t.Fatalf("RevokeAllAPIKeys expected 1 revoked, got %d err=%v", revokedCnt, err)
	}
	_, err = env.svc.Authenticate(ctx, ext.AuthInput{APIKey: k2.PlainSecret})
	assertAppError(t, err, 401, "DFG_AUTH_API_KEY_REVOKED")
}

// =============================================================================
// T-08: Tenant HMAC-SHA256 Audit Chain, Tiered Flush, Payload Redaction & VerifyChain
// =============================================================================
func TestT08_AuditChainTieredFlushRedactionAndVerify(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	// Mix 25 L2/L3 sync events and 25 L0 low-risk batched events (including sensitive fields to test redaction)
	for i := 0; i < 25; i++ {
		if err := env.audit.Append(ctx, ext.AuditEvent{
			TenantID:     storage.TenantDefaultID,
			ActorID:      "usr_01aaaaaaaaaaaaaaaaaaaaaaaa",
			ActorKind:    "user",
			EventType:    "auth.apikey.created",
			RiskLevel:    "L2",
			ResourceKind: "api_key",
			ResourceID:   fmt.Sprintf("key_%02d", i),
			Payload: map[string]any{
				"index":       i,
				"secret":      "sk-should-be-redacted-1234567890",
				"nested":      map[string]any{"authorization": "Bearer eyJabc.def.ghi", "note": "leaked dfg_key_abcdef123456"},
				"shareUrl":    "https://app.example.com/share/sh_secret123",
				"normalField": "ok",
			},
		}); err != nil {
			t.Fatalf("sync L2 Append %d: %v", i, err)
		}
		if err := env.audit.Append(ctx, ext.AuditEvent{
			TenantID:     storage.TenantDefaultID,
			ActorID:      "usr_01aaaaaaaaaaaaaaaaaaaaaaaa",
			ActorKind:    "user",
			EventType:    "doc.view.opened",
			RiskLevel:    "L0",
			ResourceKind: "document",
			ResourceID:   fmt.Sprintf("doc_%02d", i),
			Payload:      map[string]any{"index": i},
		}); err != nil {
			t.Fatalf("batch L0 Append %d: %v", i, err)
		}
	}

	// Flush guarantees all queued L0 events are durably committed
	if err := env.audit.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	vr, err := env.audit.VerifyChain(ctx, storage.TenantDefaultID, 1, 50)
	if err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
	if !vr.Intact || vr.VerifiedCount != 50 || vr.ToSeq != 50 || vr.BrokenAtSeq != 0 {
		t.Fatalf("expected 50 intact audit records, got %+v", vr)
	}

	// Verify chain_seq=1 has 64-zero GenesisPrevHash and zero sensitive plaintext leaks
	var firstPrev, firstPayload string
	if err := env.db.Read().QueryRowContext(ctx,
		`SELECT prev_hash, payload_json FROM dfg_audit_logs WHERE tenant_id = ? AND chain_seq = 1`,
		storage.TenantDefaultID,
	).Scan(&firstPrev, &firstPayload); err != nil {
		t.Fatalf("query seq 1: %v", err)
	}
	if firstPrev != GenesisPrevHash {
		t.Fatalf("seq 1 prev_hash = %s, want %s", firstPrev, GenesisPrevHash)
	}
	for _, forbidden := range []string{"sk-should-be-redacted", "eyJabc", "dfg_key_abcdef", "sh_secret123"} {
		if strings.Contains(firstPayload, forbidden) {
			t.Fatalf("audit payload leaked sensitive token %q: %s", forbidden, firstPayload)
		}
	}
}

// =============================================================================
// T-09: Master Key Rotation Backward-Compatible Decryption & Audit Chain Verification
// =============================================================================
func TestT09_MasterKeyRotation(t *testing.T) {
	ctx := context.Background()
	keyV1 := bytes.Repeat([]byte{0x11}, 32)
	keyV2 := bytes.Repeat([]byte{0x22}, 32)

	dbPath := filepath.Join(t.TempDir(), "rot.db")
	db, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenAndInitSQLite: %v", err)
	}
	defer db.Close()

	// Phase 1: Boot with KEY_V1 (v1)
	kr1, _ := NewKeyRing(1, keyV1, nil)
	audit1, _ := NewDBHashChainSink(AuditSinkConfig{DB: db, KeyRing: kr1})
	svc1, _ := NewService(Config{DB: db, KeyRing: kr1, Audit: audit1})

	ownerSess, _ := svc1.Register(ctx, RegisterInput{Email: "rot@t9.dev", Password: "Password123!"})
	ownerRC, _ := svc1.Authenticate(ctx, ext.AuthInput{BearerToken: ownerSess.AccessToken})
	byokV1, err := svc1.CreateAPIKey(ctx, ownerRC, CreateAPIKeyInput{
		Kind:        "byok_llm",
		Provider:    "deepseek",
		Name:        "Old Key V1",
		Secret:      "sk-v1-secret-original",
		EndpointURL: "https://api.deepseek.com/v1",
	})
	if err != nil {
		t.Fatalf("CreateAPIKey v1: %v", err)
	}
	_ = audit1.Close(ctx)

	// Phase 2: Rotate to KEY_V2 with DFG_MASTER_KEY_PREV=KEY_V1
	kr2, err := NewKeyRingFromConfig(
		base64.StdEncoding.EncodeToString(keyV2),
		base64.StdEncoding.EncodeToString(keyV1),
		2,
	)
	if err != nil {
		t.Fatalf("NewKeyRingFromConfig rotated: %v", err)
	}
	audit2, _ := NewDBHashChainSink(AuditSinkConfig{DB: db, KeyRing: kr2})
	defer audit2.Close(ctx)
	svc2, _ := NewService(Config{DB: db, KeyRing: kr2, Audit: audit2})

	ctxRC := platform.WithRequestContext(ctx, ownerRC)
	// Old v1: ciphertext decrypts seamlessly
	_, _, plain1, err := svc2.ResolveBYOKSecret(ctxRC, byokV1.ID)
	if err != nil || plain1 != "sk-v1-secret-original" {
		t.Fatalf("rotated KeyRing failed to decrypt v1 BYOK: plain=%q err=%v", plain1, err)
	}

	// New BYOK encrypts with v2: prefix and decrypts cleanly
	byokV2, err := svc2.CreateAPIKey(ctx, ownerRC, CreateAPIKeyInput{
		Kind:        "byok_llm",
		Provider:    "openai",
		Name:        "New Key V2",
		Secret:      "sk-v2-secret-rotated",
		EndpointURL: "https://api.openai.com/v1",
	})
	if err != nil {
		t.Fatalf("CreateAPIKey v2: %v", err)
	}
	var encV2 string
	_ = db.Read().QueryRowContext(ctx, `SELECT encrypted_secret FROM dfg_api_keys WHERE id = ?`, byokV2.ID).Scan(&encV2)
	if !strings.HasPrefix(encV2, "v2:") {
		t.Fatalf("expected v2: envelope prefix after rotation, got %s", encV2)
	}
	_, _, plain2, err := svc2.ResolveBYOKSecret(ctxRC, byokV2.ID)
	if err != nil || plain2 != "sk-v2-secret-rotated" {
		t.Fatalf("failed to decrypt v2 BYOK: plain=%q err=%v", plain2, err)
	}

	// Audit chain spanning v1 and v2 verifies intact
	vr, err := audit2.VerifyChain(ctx, storage.TenantDefaultID, 1, 0)
	if err != nil || !vr.Intact || vr.VerifiedCount < 2 {
		t.Fatalf("audit chain across key rotation should verify intact: %+v err=%v", vr, err)
	}
}

// =============================================================================
// T-10: SPI Hot-Swap & Static Dependency Redline Check (Zero net/http/server/collab/ai/codec)
// =============================================================================
type mockAuditSink struct {
	mu     sync.Mutex
	events []ext.AuditEvent
}

func (m *mockAuditSink) Name() string { return "mock_siem" }
func (m *mockAuditSink) Append(_ context.Context, ev ext.AuditEvent) error {
	m.mu.Lock()
	m.events = append(m.events, ev)
	m.mu.Unlock()
	return nil
}
func (m *mockAuditSink) Flush(_ context.Context) error { return nil }

func TestT10_SPIHotSwapAndDependencyRedline(t *testing.T) {
	ctx := context.Background()
	mockSink := &mockAuditSink{}
	env := newTestEnv(t, func(cfg *Config) {
		cfg.AuditSink = mockSink
	})

	_, err := env.svc.Register(ctx, RegisterInput{Email: "spi@t10.dev", Password: "Password123!"})
	if err != nil {
		t.Fatalf("Register with custom SPI AuditSink: %v", err)
	}
	if len(mockSink.events) == 0 {
		t.Fatalf("expected custom ext.AuditSink SPI to receive events")
	}

	// Static AST import check on all non-test Go files in internal/auth
	forbiddenImports := []string{
		"net/http",
		"github.com/tokeny-ai/diagramforge/internal/server",
		"github.com/tokeny-ai/diagramforge/internal/collab",
		"github.com/tokeny-ai/diagramforge/internal/ai",
		"github.com/tokeny-ai/diagramforge/internal/codec",
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fileAST, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range fileAST.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbiddenImports {
				if path == bad || strings.HasPrefix(path, bad+"/") {
					t.Fatalf("dependency redline violation in %s: forbidden import %q", name, path)
				}
			}
		}
	}
}

// =============================================================================
// X-01: Cross-Tenant IDOR (404 Disguise) + Target-Side 1/min Anti-Flooding Aggregation
// =============================================================================
func TestX01_CrossTenantIDORAndTargetAggregation(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, func(cfg *Config) {
		cfg.SaaSMode = true
	})

	tenantA := "tnt_01aaaaaaaaaaaaaaaaaaaaaaaa"
	tenantB := "tnt_01bbbbbbbbbbbbbbbbbbbbbbbb"
	env.seedTenant(t, tenantA, "tenant-a", "Tenant A")
	env.seedTenant(t, tenantB, "tenant-b", "Tenant B")

	sessA, err := env.svc.Register(ctx, RegisterInput{TenantID: tenantA, Email: "a@a.dev", Password: "Password123!"})
	if err != nil {
		t.Fatalf("register tenantA: %v", err)
	}
	rcA, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: sessA.AccessToken, ClientIP: "203.0.113.5"})

	// Tenant A probes Tenant B resource 10 times within 60 seconds
	resB := ext.ResourceRef{Kind: "document", TenantID: tenantB, WorkspaceID: "wks_b", ResourceID: "doc_b_secret"}
	for i := 0; i < 10; i++ {
		dec, err := env.svc.Evaluate(ctx, rcA, ActionDocRead, resB)
		if dec.Allowed {
			t.Fatalf("cross-tenant probe #%d must be denied", i)
		}
		assertAppError(t, err, 404, "DFG_CORE_NOT_FOUND")
	}

	// Attacker tenant A chain records ALL 10 probes synchronously
	logsA, _ := env.audit.Query(ctx, AuditQuery{TenantID: tenantA, EventType: "auth.idor.blocked", Limit: 50})
	if len(logsA) != 10 {
		t.Fatalf("expected 10 attacker-side auth.idor.blocked logs, got %d", len(logsA))
	}
	// Victim tenant B chain records AT MOST 1 aggregated record in 60s window (anti-flooding!)
	logsB, _ := env.audit.Query(ctx, AuditQuery{TenantID: tenantB, EventType: "auth.idor.blocked", Limit: 50})
	if len(logsB) != 1 {
		t.Fatalf("expected exactly 1 target-side aggregated auth.idor.blocked in 60s window, got %d", len(logsB))
	}

	// Advance clock by 61s -> next probe emits 2nd target-side record carrying suppressedCount=9
	env.advance(61 * time.Second)
	_, err = env.svc.Evaluate(ctx, rcA, ActionDocRead, resB)
	assertAppError(t, err, 404, "DFG_CORE_NOT_FOUND")

	logsB2, _ := env.audit.Query(ctx, AuditQuery{TenantID: tenantB, EventType: "auth.idor.blocked", Limit: 50})
	if len(logsB2) != 2 {
		t.Fatalf("expected 2 target-side logs after 61s window rollover, got %d", len(logsB2))
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(logsB2[0].PayloadJSON), &payload)
	if payload["suppressedCount"] != float64(9) {
		t.Fatalf("expected suppressedCount=9 in rolled-over target log, got %v (json=%s)", payload["suppressedCount"], logsB2[0].PayloadJSON)
	}
}

// =============================================================================
// X-02: JWT alg:none Confusion, Cookie CSRF, & Disabled User API/MCP Key Immediate Block
// =============================================================================
func TestX02_JWTAlgConfusionCSRFAndDisabledUserAPIKey(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	adminSess, _ := env.svc.Register(ctx, RegisterInput{Email: "admin@x2.dev", Password: "Password123!"})
	empSess, _ := env.svc.Register(ctx, RegisterInput{Email: "emp@x2.dev", Password: "Password123!"})
	adminRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: adminSess.AccessToken})
	empRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: empSess.AccessToken})

	// 1. Forged alg:none JWT rejected with 401
	noneHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	nonePayload := base64.RawURLEncoding.EncodeToString([]byte(`{"tid":"tnt_default","sub":"` + adminSess.User.ID + `","tv":1,"typ":"access","exp":9999999999}`))
	forgedJWT := noneHdr + "." + nonePayload + ".fakesig"
	_, err := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: forgedJWT})
	assertAppError(t, err, 401, "DFG_AUTH_UNAUTHORIZED")

	// 2. Cookie cross-site CSRF Origin mismatch rejected with 403
	_, err = env.svc.Authenticate(ctx, ext.AuthInput{
		SessionCookie: adminSess.AccessToken,
		Origin:        "https://evil.attacker.example",
		Host:          "app.diagramforge.local",
	})
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// 3. Employee creates active API key and MCP key, then leaves company (admin disables account)
	empKey, err := env.svc.CreateAPIKey(ctx, empRC, CreateAPIKeyInput{
		Kind:   "api_token",
		Name:   "Employee CI Key",
		Scopes: []string{ActionDocRead},
	})
	if err != nil {
		t.Fatalf("CreateAPIKey emp: %v", err)
	}
	if _, err := env.svc.Authenticate(ctx, ext.AuthInput{APIKey: empKey.PlainSecret}); err != nil {
		t.Fatalf("active employee key should work before disable: %v", err)
	}

	if err := env.svc.DisableUser(ctx, adminRC, empSess.User.ID); err != nil {
		t.Fatalf("DisableUser: %v", err)
	}
	// Old JWT -> 401 DFG_AUTH_TOKEN_REVOKED
	_, err = env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: empSess.AccessToken})
	assertAppError(t, err, 401, "DFG_AUTH_TOKEN_REVOKED")
	// Owned API key -> IMMEDIATELY blocked via INNER JOIN dfg_users -> 403 DFG_AUTH_ACCOUNT_DISABLED
	_, err = env.svc.Authenticate(ctx, ext.AuthInput{APIKey: empKey.PlainSecret})
	assertAppError(t, err, 403, "DFG_AUTH_ACCOUNT_DISABLED")
}

// =============================================================================
// X-03: Refresh Token Replay Family Revocation & 10-Goroutine Concurrent Double-Spend
// =============================================================================
func TestX03_RefreshReplayAndConcurrentDoubleSpend(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	sess1, err := env.svc.Register(ctx, RegisterInput{Email: "rt@x3.dev", Password: "Password123!"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	rt1 := sess1.RefreshToken

	// Normal rotation RT1 -> RT2
	sess2, err := env.svc.Refresh(ctx, RefreshInput{RefreshToken: rt1})
	if err != nil {
		t.Fatalf("Refresh RT1->RT2: %v", err)
	}
	rt2 := sess2.RefreshToken

	// Replay RT1 -> 401 DFG_AUTH_REFRESH_REPLAYED + revokes entire family (including RT2!)
	_, err = env.svc.Refresh(ctx, RefreshInput{RefreshToken: rt1})
	assertAppError(t, err, 401, "DFG_AUTH_REFRESH_REPLAYED")

	// RT2 in same family is now also revoked!
	_, err = env.svc.Refresh(ctx, RefreshInput{RefreshToken: rt2})
	assertAppError(t, err, 401, "DFG_AUTH_REFRESH_REPLAYED")

	// Verify sync L2 auth.token.replay_detected audit log
	logs, _ := env.audit.Query(ctx, AuditQuery{TenantID: storage.TenantDefaultID, EventType: "auth.token.replay_detected"})
	if len(logs) == 0 {
		t.Fatalf("expected auth.token.replay_detected audit record")
	}

	// Concurrent 10-goroutine double-spend on a fresh RT
	freshSess, err := env.svc.Login(ctx, LoginInput{Email: "rt@x3.dev", Password: "Password123!"})
	if err != nil {
		t.Fatalf("Login fresh: %v", err)
	}
	var (
		wg       sync.WaitGroup
		wins     atomic.Int32
		replayed atomic.Int32
	)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, rerr := env.svc.Refresh(ctx, RefreshInput{RefreshToken: freshSess.RefreshToken})
			if rerr == nil {
				wins.Add(1)
				return
			}
			var ae *platform.AppError
			if errors.As(rerr, &ae) && ae.Code == "DFG_AUTH_REFRESH_REPLAYED" {
				replayed.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || replayed.Load() != 9 {
		t.Fatalf("expected strictly 1 win & 9 DFG_AUTH_REFRESH_REPLAYED, got wins=%d replayed=%d", wins.Load(), replayed.Load())
	}
}

// =============================================================================
// X-04: Cross-Tenant BYOK Ciphertext Transplant Blocked by AES-GCM AAD
// =============================================================================
func TestX04_BYOKCrossTenantCiphertextTransplant(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, func(cfg *Config) { cfg.SaaSMode = true })

	tenantA := "tnt_01aaaaaaaaaaaaaaaaaaaaaaaa"
	tenantB := "tnt_01bbbbbbbbbbbbbbbbbbbbbbbb"
	env.seedTenant(t, tenantA, "tnt-a", "Tenant A")
	env.seedTenant(t, tenantB, "tnt-b", "Tenant B")

	sessA, _ := env.svc.Register(ctx, RegisterInput{TenantID: tenantA, Email: "a@x4.dev", Password: "Password123!"})
	sessB, _ := env.svc.Register(ctx, RegisterInput{TenantID: tenantB, Email: "b@x4.dev", Password: "Password123!"})
	rcA, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: sessA.AccessToken})
	rcB, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: sessB.AccessToken})

	keyA, _ := env.svc.CreateAPIKey(ctx, rcA, CreateAPIKeyInput{
		Kind: "byok_llm", Provider: "openai", Name: "Tenant A Secret", Secret: "sk-tenant-a-confidential-key",
	})
	keyB, _ := env.svc.CreateAPIKey(ctx, rcB, CreateAPIKeyInput{
		Kind: "byok_llm", Provider: "openai", Name: "Tenant B Secret", Secret: "sk-tenant-b-dummy-key",
	})

	// Simulate DB-level attacker transplanting Tenant A's encrypted_secret into Tenant B's row
	var encA string
	_ = env.db.Read().QueryRowContext(ctx, `SELECT encrypted_secret FROM dfg_api_keys WHERE id = ?`, keyA.ID).Scan(&encA)
	if err := env.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, `UPDATE dfg_api_keys SET encrypted_secret = ? WHERE id = ?`, encA, keyB.ID)
		return err
	}); err != nil {
		t.Fatalf("transplant update: %v", err)
	}

	// Tenant B tries to decrypt -> AAD (tenantB|keyB|byok_llm != tenantA|keyA|byok_llm) fails!
	_, _, _, err := env.svc.ResolveBYOKSecret(platform.WithRequestContext(ctx, rcB), keyB.ID)
	assertAppError(t, err, 500, "DFG_CORE_CRYPTO_ERROR")
}

// =============================================================================
// X-05 & C-06: L3 7-Tuple TOCTOU Tampering, Query Rejection, Expiry & Concurrent Replay
// =============================================================================
func TestX05_L3TOCTOUQueryExpiryAndConcurrentReplay(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	ownerSess, _ := env.svc.Register(ctx, RegisterInput{Email: "owner@x5.dev", Password: "Password123!"})
	ownerRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: ownerSess.AccessToken})
	wksA, _ := env.svc.CreateWorkspace(ctx, ownerRC, CreateWorkspaceInput{Slug: "wks-x5-a", Name: "Wks A"})
	wksB, _ := env.svc.CreateWorkspace(ctx, ownerRC, CreateWorkspaceInput{Slug: "wks-x5-b", Name: "Wks B"})

	body := []byte(`{"purgeDocuments":true}`)
	cfm, err := env.svc.IssueConfirmToken(ctx, ownerRC, IssueConfirmTokenInput{
		Action: ConfirmActionWorkspaceDelete, TargetID: wksA.ID, Params: body, Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("IssueConfirmToken: %v", err)
	}

	// 1. Target ID tampering (wksA token used on wksB) -> 403 DFG_AUTH_CONFIRM_TOKEN_MISMATCH
	err = env.svc.DeleteWorkspace(ctx, ownerRC, wksB.ID, cfm.ConfirmToken, "", body)
	assertAppError(t, err, 403, "DFG_AUTH_CONFIRM_TOKEN_MISMATCH")

	// 2. Body parameter tampering -> 403 DFG_AUTH_CONFIRM_TOKEN_MISMATCH
	err = env.svc.DeleteWorkspace(ctx, ownerRC, wksA.ID, cfm.ConfirmToken, "", []byte(`{"purgeDocuments":false}`))
	assertAppError(t, err, 403, "DFG_AUTH_CONFIRM_TOKEN_MISMATCH")

	// 3. L3 URL query injection -> 400 DFG_CORE_INVALID_PARAM
	err = env.svc.DeleteWorkspace(ctx, ownerRC, wksA.ID, cfm.ConfirmToken, "force=true", body)
	assertAppError(t, err, 400, "DFG_CORE_INVALID_PARAM")

	// 4. Tampered signature -> 403 DFG_AUTH_CONFIRM_TOKEN_INVALID
	err = env.svc.DeleteWorkspace(ctx, ownerRC, wksA.ID, cfm.ConfirmToken+"00", "", body)
	assertAppError(t, err, 403, "DFG_AUTH_CONFIRM_TOKEN_INVALID")

	// 5. Concurrent 10-goroutine replay race (C-06): strictly 1 wins, 9 get 409 DFG_AUTH_CONFIRM_TOKEN_USED
	var (
		wg   sync.WaitGroup
		wins atomic.Int32
		used atomic.Int32
	)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			verr := env.svc.VerifyAndConsumeConfirmToken(ctx, ownerRC, cfm.ConfirmToken,
				"DELETE", "/api/v1/workspaces/{workspaceId}", "", wksA.ID, body)
			if verr == nil {
				wins.Add(1)
				return
			}
			var ae *platform.AppError
			if errors.As(verr, &ae) && ae.Code == "DFG_AUTH_CONFIRM_TOKEN_USED" {
				used.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || used.Load() != 9 {
		t.Fatalf("C-06 expected 1 win & 9 DFG_AUTH_CONFIRM_TOKEN_USED, got wins=%d used=%d", wins.Load(), used.Load())
	}

	// 6. Expiry after 61 seconds -> 403 DFG_AUTH_CONFIRM_TOKEN_EXPIRED
	cfmExp, _ := env.svc.IssueConfirmToken(ctx, ownerRC, IssueConfirmTokenInput{
		Action: ConfirmActionWorkspaceDelete, TargetID: wksB.ID, Params: body, Password: "Password123!",
	})
	env.advance(61 * time.Second)
	err = env.svc.DeleteWorkspace(ctx, ownerRC, wksB.ID, cfmExp.ConfirmToken, "", body)
	assertAppError(t, err, 403, "DFG_AUTH_CONFIRM_TOKEN_EXPIRED")
}

// =============================================================================
// X-06: Direct DB Audit Chain Tampering & Row Deletion Detection (HMAC-SHA256)
// =============================================================================
func TestX06_AuditChainTamperingAndDeletionDetection(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	for i := 1; i <= 20; i++ {
		if err := env.audit.Append(ctx, ext.AuditEvent{
			TenantID:     storage.TenantDefaultID,
			ActorID:      "usr_x6",
			ActorKind:    "user",
			EventType:    "auth.apikey.created",
			RiskLevel:    "L2",
			ResourceKind: "api_key",
			ResourceID:   fmt.Sprintf("key_%02d", i),
			Payload:      map[string]any{"seq": i},
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	// Case A: DBA tampers row 10 and recomputes rows 10..20 using plain SHA-256 (lacks auditKey)
	if err := env.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		fakeKey := bytes.Repeat([]byte{0xff}, 32)
		var prev string
		_ = tx.QueryRowContext(ctx, `SELECT event_hash FROM dfg_audit_logs WHERE tenant_id = ? AND chain_seq = 9`, storage.TenantDefaultID).Scan(&prev)
		for seq := int64(10); seq <= 20; seq++ {
			var r AuditRecord
			if err := tx.QueryRowContext(ctx, `
				SELECT id, tenant_id, chain_seq, event_type, risk_level, actor_id, actor_kind,
				       target_type, target_id, request_id, client_ip, payload_json, created_at
				FROM dfg_audit_logs WHERE tenant_id = ? AND chain_seq = ?
			`, storage.TenantDefaultID, seq).Scan(
				&r.ID, &r.TenantID, &r.ChainSeq, &r.EventType, &r.RiskLevel, &r.ActorID, &r.ActorKind,
				&r.TargetType, &r.TargetID, &r.RequestID, &r.ClientIP, &r.PayloadJSON, &r.CreatedAt,
			); err != nil {
				return err
			}
			if seq == 10 {
				r.PayloadJSON = `{"seq":10,"tampered":true}`
			}
			r.PrevHash = prev
			r.EventHash = ComputeAuditHMAC(fakeKey, r)
			if _, err := tx.ExecContext(ctx,
				`UPDATE dfg_audit_logs SET payload_json = ?, prev_hash = ?, event_hash = ? WHERE tenant_id = ? AND chain_seq = ?`,
				r.PayloadJSON, r.PrevHash, r.EventHash, storage.TenantDefaultID, seq,
			); err != nil {
				return err
			}
			prev = r.EventHash
		}
		return nil
	}); err != nil {
		t.Fatalf("tamper DB: %v", err)
	}

	vrA, err := env.audit.VerifyChain(ctx, storage.TenantDefaultID, 1, 20)
	if err != nil {
		t.Fatalf("VerifyChain Case A: %v", err)
	}
	if vrA.Intact || vrA.BrokenAtSeq != 10 || vrA.Reason != "event_hash_tampered" {
		t.Fatalf("Case A expected BrokenAtSeq=10 event_hash_tampered, got %+v", vrA)
	}

	// Case B: Fresh chain on second tenant, delete row 12 -> sequence_gap_detected at 12
	tenantGap := "tnt_01gggggggggggggggggggggggg"
	env.seedTenant(t, tenantGap, "gap-tenant", "Gap Tenant")
	for i := 1; i <= 15; i++ {
		_ = env.audit.Append(ctx, ext.AuditEvent{
			TenantID: tenantGap, ActorID: "usr_gap", ActorKind: "user",
			EventType: "auth.apikey.revoked", RiskLevel: "L2",
		})
	}
	_ = env.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM dfg_audit_logs WHERE tenant_id = ? AND chain_seq = 12`, tenantGap)
		return err
	})
	vrB, err := env.audit.VerifyChain(ctx, tenantGap, 1, 15)
	if err != nil {
		t.Fatalf("VerifyChain Case B: %v", err)
	}
	if vrB.Intact || vrB.BrokenAtSeq != 12 || vrB.Reason != "sequence_gap_detected" {
		t.Fatalf("Case B expected BrokenAtSeq=12 sequence_gap_detected, got %+v", vrB)
	}
}

// =============================================================================
// X-07: Anti-Global-Lockout DoS (tenant+email+ip Backoff) & --auto-login-unsafe Guards
// =============================================================================
func TestX07_AntiGlobalLockoutDoSAndAutoLoginUnsafeGuard(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, func(cfg *Config) {
		cfg.AutoLoginUnsafe = true
		cfg.ListenAddr = "0.0.0.0:8088"
	})

	// 1. Non-loopback --auto-login-unsafe MUST fail startup validation
	err := env.svc.ValidateStartupConfig()
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// Register legitimate user
	_, err = env.svc.Register(ctx, RegisterInput{Email: "victim@x7.dev", Password: "Legit-Password-2026!"})
	if err != nil {
		t.Fatalf("Register victim: %v", err)
	}

	// 2. Attacker from IP1 fails 5 times -> 6th attempt from IP1 returns 429 DFG_AUTH_ACCOUNT_LOCKED (60s backoff)
	for i := 0; i < 5; i++ {
		_, lerr := env.svc.Login(ctx, LoginInput{Email: "victim@x7.dev", Password: "wrong-password-123", ClientIP: "198.51.100.1"})
		assertAppError(t, lerr, 401, "DFG_AUTH_INVALID_CREDENTIALS")
	}
	_, lerr := env.svc.Login(ctx, LoginInput{Email: "victim@x7.dev", Password: "Legit-Password-2026!", ClientIP: "198.51.100.1"})
	ae := assertAppError(t, lerr, 429, "DFG_AUTH_ACCOUNT_LOCKED")
	if ae.Details["retryAfterSec"] != int64(60) {
		t.Fatalf("expected 60s backoff on first lock tier, got %v", ae.Details["retryAfterSec"])
	}

	// 3. CRITICAL: Legitimate user from IP2 STILL logs in cleanly (zero global account lockout DoS!)
	okSess, err := env.svc.Login(ctx, LoginInput{Email: "victim@x7.dev", Password: "Legit-Password-2026!", ClientIP: "203.0.113.99"})
	if err != nil || okSess.AccessToken == "" {
		t.Fatalf("legitimate user from IP2 must NOT be locked out by IP1 failures: %v", err)
	}

	// 4. Non-existent email takes constant Argon2id path and returns identical 401 DFG_AUTH_INVALID_CREDENTIALS
	tStart := time.Now()
	_, ghostErr := env.svc.Login(ctx, LoginInput{Email: "ghost@x7.dev", Password: "wrong-password-123", ClientIP: "203.0.113.88"})
	ghostDur := time.Since(tStart)
	assertAppError(t, ghostErr, 401, "DFG_AUTH_INVALID_CREDENTIALS")
	if ghostDur < 5*time.Millisecond {
		t.Fatalf("non-existent email returned suspiciously fast (%v); dummy Argon2id may have been skipped", ghostDur)
	}

	// 5. --auto-login-unsafe with loopback + proxy header MUST be rejected
	_, err = env.svc.Authenticate(ctx, ext.AuthInput{
		IsLoopbackConn: true,
		HasProxyHeader: true,
		ClientIP:       "127.0.0.1",
	})
	assertAppError(t, err, 401, "DFG_AUTH_UNAUTHORIZED")

	// Loopback + zero proxy header succeeds when AutoLoginUnsafe=true
	rcAuto, err := env.svc.Authenticate(ctx, ext.AuthInput{
		IsLoopbackConn: true,
		HasProxyHeader: false,
		ClientIP:       "127.0.0.1",
	})
	if err != nil || rcAuto.ActorKind != "user" {
		t.Fatalf("loopback auto-login without proxy header should succeed: rc=%+v err=%v", rcAuto, err)
	}
}

// =============================================================================
// X-08 + C-02 + C-05: Last-Owner Protection, Concurrent Audit Chain & Argon2id 4-Slot Backpressure
// =============================================================================
func TestX08_LastOwnerProtectionAndConcurrencyBounds(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	owner1Sess, _ := env.svc.Register(ctx, RegisterInput{Email: "o1@x8.dev", Password: "Password123!"})
	owner2Sess, _ := env.svc.Register(ctx, RegisterInput{Email: "o2@x8.dev", Password: "Password123!"})
	o1RC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: owner1Sess.AccessToken})
	wks, _ := env.svc.CreateWorkspace(ctx, o1RC, CreateWorkspaceInput{Slug: "owner-guard", Name: "Owner Guard"})

	// Sole owner cannot demote or remove self -> 409 DFG_AUTH_LAST_OWNER_PROTECTED
	_, err := env.svc.UpdateWorkspaceMemberRole(ctx, o1RC, wks.ID, owner1Sess.User.ID, "editor")
	assertAppError(t, err, 409, "DFG_AUTH_LAST_OWNER_PROTECTED")
	err = env.svc.RemoveWorkspaceMember(ctx, o1RC, wks.ID, owner1Sess.User.ID)
	assertAppError(t, err, 409, "DFG_AUTH_LAST_OWNER_PROTECTED")

	// Once a 2nd owner joins, demoting owner1 succeeds
	if _, err := env.svc.AddWorkspaceMember(ctx, o1RC, wks.ID, owner2Sess.User.ID, "owner"); err != nil {
		t.Fatalf("add 2nd owner: %v", err)
	}
	if _, err := env.svc.UpdateWorkspaceMemberRole(ctx, o1RC, wks.ID, owner1Sess.User.ID, "editor"); err != nil {
		t.Fatalf("demoting 1st owner with 2nd owner present should succeed: %v", err)
	}

	// SQLite Read pool query_only(1) physically blocks writes
	if _, err := env.db.Read().ExecContext(ctx, `DELETE FROM dfg_users`); err == nil {
		t.Fatalf("expected SQLite Read pool to reject write under query_only(1)")
	}

	// C-02: 20 concurrent goroutines appending 100 audit events to one tenant -> zero gaps, VerifyChain intact
	cTenant := "tnt_01cccccccccccccccccccccccc"
	env.seedTenant(t, cTenant, "conc-tenant", "Concurrent Tenant")
	var wg sync.WaitGroup
	errCh := make(chan error, 100)
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				if aerr := env.audit.Append(ctx, ext.AuditEvent{
					TenantID: cTenant, ActorID: fmt.Sprintf("usr_%d", gid), ActorKind: "user",
					EventType: "auth.member.role_changed", RiskLevel: "L2",
					Payload: map[string]any{"g": gid, "j": j},
				}); aerr != nil {
					errCh <- aerr
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for aerr := range errCh {
		t.Fatalf("concurrent audit Append failed: %v", aerr)
	}
	vr, err := env.audit.VerifyChain(ctx, cTenant, 1, 100)
	if err != nil || !vr.Intact || vr.VerifiedCount != 100 {
		t.Fatalf("C-02 concurrent audit chain broken: %+v err=%v", vr, err)
	}

	// C-05: Argon2id semaphore backpressure returns 503 DFG_CORE_BUSY when slots are saturated
	tightHasher := NewPasswordHasher(PasswordHasherConfig{
		MaxSlots:    1,
		WaitTimeout: 10 * time.Millisecond,
	})
	// Occupy the single slot directly
	tightHasher.sem <- struct{}{}
	defer func() { <-tightHasher.sem }()
	_, busyErr := tightHasher.Hash(ctx, "Password123!")
	assertAppError(t, busyErr, 503, "DFG_CORE_BUSY")
}

func TestR3SecurityRegressions(t *testing.T) {
	ctx := context.Background()

	// 1. [R3 P0-1] RegisterInput JSON tag ignores isTenantAdmin: true
	var regIn RegisterInput
	if err := json.Unmarshal([]byte(`{"email":"evil@example.com","password":"Password123!","isTenantAdmin":true}`), &regIn); err != nil {
		t.Fatalf("unmarshal RegisterInput: %v", err)
	}
	if regIn.IsTenantAdmin {
		t.Fatal("RegisterInput.IsTenantAdmin MUST ignore JSON input (json:\"-\")")
	}

	// 2. [R3 P0-1] SaaSMode rejects self-registration into existing tenant with >= 1 user
	saasEnv := newTestEnv(t, func(cfg *Config) { cfg.SaaSMode = true })
	tenantB := "tnt_01bbbbbbbbbbbbbbbbbbbbbbbb"
	saasEnv.seedTenant(t, tenantB, "tenant-b", "Tenant B")
	if _, err := saasEnv.svc.Register(ctx, RegisterInput{TenantID: tenantB, Email: "founder@b.dev", Password: "Password123!"}); err != nil {
		t.Fatalf("first user in empty SaaS tenant should succeed: %v", err)
	}
	_, err := saasEnv.svc.Register(ctx, RegisterInput{TenantID: tenantB, Email: "intruder@b.dev", Password: "Password123!"})
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")
	_, err = saasEnv.svc.Register(ctx, RegisterInput{TenantSlug: "tenant-b", Email: "intruder2@b.dev", Password: "Password123!"})
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// 3. [R3 P0-2] Auto-login rejects non-loopback Host & sensitive routes
	autoEnv := newTestEnv(t, func(cfg *Config) {
		cfg.AutoLoginUnsafe = true
		cfg.ListenAddr = "127.0.0.1:8088"
	})
	_, _ = autoEnv.svc.Register(ctx, RegisterInput{Email: "admin@auto.dev", Password: "Password123!"})
	_, err = autoEnv.svc.Authenticate(ctx, ext.AuthInput{
		IsLoopbackConn: true,
		ClientIP:       "127.0.0.1",
		Host:           "evil-rebind.example:8088",
	})
	assertAppError(t, err, 401, "DFG_AUTH_UNAUTHORIZED")
	_, err = autoEnv.svc.Authenticate(ctx, ext.AuthInput{
		IsLoopbackConn: true,
		ClientIP:       "127.0.0.1",
		Host:           "localhost:8088",
		RoutePattern:   "POST /api/v1/api-keys",
	})
	assertAppError(t, err, 401, "DFG_AUTH_UNAUTHORIZED")
	_, err = autoEnv.svc.Authenticate(ctx, ext.AuthInput{
		IsLoopbackConn: true,
		ClientIP:       "127.0.0.1",
		Host:           "127.0.0.1:8088",
		RoutePattern:   "POST /api/v1/ai/approvals/{approvalId}/approve",
	})
	assertAppError(t, err, 401, "DFG_AUTH_UNAUTHORIZED")
	if rcOK, err := autoEnv.svc.Authenticate(ctx, ext.AuthInput{
		IsLoopbackConn: true,
		ClientIP:       "127.0.0.1",
		Host:           "localhost:8088",
		RoutePattern:   "GET /api/v1/documents",
	}); err != nil || rcOK.ActorKind != "user" {
		t.Fatalf("expected localhost:8088 non-sensitive auto-login to succeed: rc=%+v err=%v", rcOK, err)
	}

	// 4. [R3 P0-4] BYOK admin/owner enforcement, API key ownership isolation & tenant L3 confirm guard
	env := newTestEnv(t)
	adminSess, _ := env.svc.Register(ctx, RegisterInput{Email: "admin@r3.dev", Password: "Password123!"})
	memberSess, _ := env.svc.Register(ctx, RegisterInput{Email: "member@r3.dev", Password: "Password123!"})
	if memberSess.User.IsTenantAdmin {
		t.Fatal("second user must not be tenant admin")
	}
	adminRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: adminSess.AccessToken})
	memberRC, _ := env.svc.Authenticate(ctx, ext.AuthInput{BearerToken: memberSess.AccessToken})

	adminBYOK, err := env.svc.CreateAPIKey(ctx, adminRC, CreateAPIKeyInput{
		Kind: "byok_llm", Provider: "openai", Name: "Tenant OpenAI", Secret: "sk-admin-secret-123456", EndpointURL: "https://api.openai.com/v1",
	})
	if err != nil {
		t.Fatalf("admin CreateAPIKey byok_llm: %v", err)
	}
	// Non-admin member cannot create/update/revoke/resolve tenant-wide BYOK
	_, err = env.svc.CreateAPIKey(ctx, memberRC, CreateAPIKeyInput{
		Kind: "byok_llm", Provider: "openai", Name: "Rogue BYOK", Secret: "sk-rogue-123456", EndpointURL: "https://api.openai.com/v1",
	})
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")
	newName := "Hijacked"
	_, err = env.svc.UpdateAPIKey(ctx, memberRC, adminBYOK.ID, UpdateAPIKeyInput{Name: &newName})
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")
	err = env.svc.RevokeAPIKey(ctx, memberRC, adminBYOK.ID)
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")
	_, _, _, err = env.svc.ResolveBYOKSecret(platform.WithRequestContext(ctx, memberRC), adminBYOK.ID)
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// API key ownership isolation: member cannot see, update, or revoke admin's api_token
	adminTok, err := env.svc.CreateAPIKey(ctx, adminRC, CreateAPIKeyInput{
		Kind: "mcp_token", Name: "Admin MCP", Scopes: []string{ActionMCPInvoke, ActionDocRead},
	})
	if err != nil {
		t.Fatalf("admin CreateAPIKey mcp_token: %v", err)
	}
	memberTok, err := env.svc.CreateAPIKey(ctx, memberRC, CreateAPIKeyInput{
		Kind: "api_token", Name: "Member Token", Scopes: []string{ActionDocRead},
	})
	if err != nil {
		t.Fatalf("member CreateAPIKey api_token: %v", err)
	}
	memberKeys, err := env.svc.ListAPIKeys(ctx, memberRC, "", 20, 0)
	if err != nil || len(memberKeys) != 1 || memberKeys[0].ID != memberTok.ID {
		t.Fatalf("member ListAPIKeys must only see own keys, got %+v err=%v", memberKeys, err)
	}
	_, err = env.svc.UpdateAPIKey(ctx, memberRC, adminTok.ID, UpdateAPIKeyInput{Name: &newName})
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")
	err = env.svc.RevokeAPIKey(ctx, memberRC, adminTok.ID)
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// IssueConfirmToken: non-admin rejected for tenant.quota_update
	_, err = env.svc.IssueConfirmToken(ctx, memberRC, IssueConfirmTokenInput{
		Action: ConfirmActionTenantQuota, TargetID: storage.TenantDefaultID, Params: []byte(`{}`), Password: "Password123!",
	})
	assertAppError(t, err, 403, "DFG_AUTH_FORBIDDEN")

	// 5. [R3 P1-3] ResolveMCPKeyByHash rejects suspended tenant
	if err := env.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, env.db.Rebind(`UPDATE dfg_tenants SET status = 'suspended' WHERE id = ?`), storage.TenantDefaultID)
		return err
	}); err != nil {
		t.Fatalf("suspend tenant: %v", err)
	}
	_, err = env.svc.ResolveMCPKeyByHash(ctx, SHA256Hex([]byte(adminTok.PlainSecret)))
	assertAppError(t, err, 403, "DFG_AUTH_TENANT_SUSPENDED")

	// 6. [R2 P1-1] DBHashChainSink.Append returns 503 DFG_OPS_SERVER_DRAINING after Close
	if err := env.audit.Close(ctx); err != nil {
		t.Fatalf("audit Close: %v", err)
	}
	err = env.audit.Append(ctx, ext.AuditEvent{
		TenantID: storage.TenantDefaultID, ActorID: "usr_1", ActorKind: "user",
		EventType: "auth.apikey.created", RiskLevel: "L2",
	})
	assertAppError(t, err, 503, "DFG_OPS_SERVER_DRAINING")
}
