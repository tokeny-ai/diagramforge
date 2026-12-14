package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/platform/oauth21"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

type dfgWriteExec struct {
	db storage.DB
}

func (e dfgWriteExec) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	var res sql.Result
	err := e.db.WriteTx(ctx, func(txCtx context.Context, tx storage.Querier) error {
		var eerr error
		res, eerr = tx.ExecContext(txCtx, query, args...)
		return eerr
	})
	return res, err
}

func (e dfgWriteExec) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return e.db.Read().QueryRowContext(ctx, query, args...)
}

func (s *Server) initOAuth21() *oauth21.Server {
	return oauth21.NewServer(oauth21.Config{
		Prefix:      "dfg",
		AppName:     "绘界 DiagramForge",
		AccentColor: "#3b82f6",
		SupportedScopes: []oauth21.ScopeInfo{
			{Name: "mcp:invoke", Description: "通过 MCP 协议调用绘界架构图与分析工具"},
			{Name: "doc:read", Description: "读取工作空间中的架构图、画布与拓扑文档"},
			{Name: "doc:write", Description: "创建与编辑架构图（支持审批安全门禁）"},
			{Name: "ai:invoke", Description: "调用架构分析、SQL 转 ER 图与智能绘图工具"},
		},
		DefaultScopes: []string{"mcp:invoke", "doc:read", "doc:write", "ai:invoke"},
		DB: oauth21.DBAdapter{
			Read: func(ctx context.Context) oauth21.Executor {
				return s.db.Read()
			},
			Write: func(ctx context.Context) oauth21.Executor {
				return dfgWriteExec{db: s.db}
			},
			Tx: func(ctx context.Context, fn func(ctx context.Context, exec oauth21.Executor) error) error {
				return s.db.WriteTx(ctx, func(txCtx context.Context, tx storage.Querier) error {
					return fn(txCtx, tx)
				})
			},
			Rebind: func(query string) string {
				return s.db.Rebind(query)
			},
		},
		OriginFunc: func(r *http.Request) string {
			if orig := strings.TrimRight(strings.TrimSpace(s.cfg.ApprovalBaseURL), "/"); orig != "" {
				return orig
			}
			if ph := strings.TrimSpace(s.cfg.PublicHost); ph != "" {
				return "https://" + ph
			}
			return ""
		},
		UseHostCookies: func(r *http.Request) bool {
			return r != nil && (r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https"))
		},
		SSOEnabled: func() bool {
			return false
		},
				LocalLoginPath: "/projects",
		ResolveUser: func(r *http.Request) (*oauth21.UserSession, error) {
			in, _ := extractAuthInputFromHTTP(r, extractRemoteIP(r.RemoteAddr))
			// OAuth /oauth/authorize POST is already protected by oauth21's strict double-submit
			// __Host-dfg_oauth_csrf cookie + form token check; clear Origin here because browsers
			// submit Origin: null from pages served with Referrer-Policy: no-referrer.
			in.Origin = ""
			rc, err := s.authenticator.Authenticate(r.Context(), in)
			if err != nil || rc.ActorKind != "user" {
				return nil, errors.New("unauthenticated")
			}
			me, err := s.authSvc.GetMe(r.Context(), rc)
			if err != nil || me == nil {
				return nil, err
			}
			wsList, err := s.authSvc.ListWorkspaces(r.Context(), rc, 100, 0)
			if err != nil {
				return nil, err
			}
			opts := make([]oauth21.WorkspaceOption, 0, len(wsList))
			for _, ws := range wsList {
				kind := "team"
				if ws.IsPersonal {
					kind = "personal"
				}
				role := s.authSvc.LookupEffectiveWorkspaceRole(r.Context(), rc.TenantID, ws.ID, rc.ActorID)
				if role == "" {
					role = "member"
				}
				opts = append(opts, oauth21.WorkspaceOption{
					ID:   ws.ID,
					Name: ws.Name,
					Kind: kind,
					Role: role,
				})
			}
			return &oauth21.UserSession{
				TenantID:    rc.TenantID,
				UserID:      rc.ActorID,
				DisplayName: me.User.DisplayName,
				Email:       me.User.Email,
				Workspaces:  opts,
			}, nil
		},
		VerifyWorkspace: func(ctx context.Context, user *oauth21.UserSession, workspaceID string) (bool, error) {
			role := s.authSvc.LookupEffectiveWorkspaceRole(ctx, user.TenantID, workspaceID, user.UserID)
			return role != "", nil
		},
	})
}

func (s *Server) registerOAuth21Routes(m *http.ServeMux) {
	m.HandleFunc("/.well-known/oauth-protected-resource", s.oauth.HandleProtectedResourceMetadata)
	m.HandleFunc("/.well-known/oauth-protected-resource/mcp", s.oauth.HandleProtectedResourceMetadata)
	m.HandleFunc("/.well-known/oauth-authorization-server", s.oauth.HandleAuthorizationServerMetadata)
	m.HandleFunc("/.well-known/openid-configuration", s.oauth.HandleAuthorizationServerMetadata)
	m.HandleFunc("/oauth/register", s.oauth.HandleRegister)
	m.HandleFunc("/oauth/authorize", s.oauth.HandleAuthorize)
	m.HandleFunc("/oauth/token", s.oauth.HandleToken)
	m.HandleFunc("/oauth/revoke", s.oauth.HandleRevoke)
}
