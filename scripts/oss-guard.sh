#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# DiagramForge Open-Source Release Guard (pre-commit / pre-push / CI audit)
# Blocks any private SaaS files, internal production topology, local relative
# dependencies, or secrets from entering the public repository.
# ==============================================================================
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

FAILED=0

fail() {
  echo "❌ [OSS-GUARD] $1" >&2
  FAILED=1
}

# 1. Forbidden private files
FORBIDDEN_FILES=(
  "internal/server/handlers_sso.go"
  "internal/server/sso_test.go"
  "internal/server/sso_hardening_test.go"
  "internal/server/sso_team_test.go"
  "internal/server/eco_ops.go"
  "internal/server/eco_ops_test.go"
  "internal/auth/sso.go"
  "internal/auth/identities.go"
  "deploy/DEPLOY_ECS_SAAS.md"
  "deploy/docker-compose.saas.yml"
  "deploy/.env.saas.example"
  "deploy/nginx-diagramforge.conf"
  "deploy/init-mysql.sql"
  ".env"
  "deploy/.env"
  "data/.master.key"
)
for f in "${FORBIDDEN_FILES[@]}"; do
  if [[ -e "$f" ]]; then
    fail "Private SaaS / secret file present: $f"
  fi
done

# 2. Forbidden local relative dependencies
if grep -Eq '^replace .*=>[[:space:]]*\.\./' go.mod; then
  fail "go.mod contains local relative replace directive"
fi
if grep -Eq '"(link|file):\.\./' web/package.json; then
  fail "web/package.json contains local relative dependency"
fi

# 3. Scan source & config files (excluding self, node_modules, dist, .git)
SCAN_EXCLUDES=(
  "--glob=!.git/**"
  "--glob=!web/node_modules/**"
  "--glob=!web/dist/**"
  "--glob=!cmd/diagramforge/dist/**"
  "--glob=!scripts/oss-guard.sh"
  "--glob=!web/pnpm-lock.yaml"
)

PATTERNS=(
  "DFG_SSO_CLIENT_SECRET"
  "DFG_SSO_AUTHORIZE_URL"
  "DFG_SSO_SERVER_URL"
  "DFG_OPS_TOKEN"
  "DFG_ECO_TELEMETRY"
  "DFG_TOKENY_GATEWAY_KEY"
  "/api/v1/auth/sso/"
  "/api/v1/eco/"
  "tokeny_diagram"
  "diagram_app"
  "47\.110\.228\.58"
  "18082"
  "ghp_[A-Za-z0-9]{20,}"
  "gho_[A-Za-z0-9]{20,}"
  "sk-[A-Za-z0-9]{24,}"
  "BEGIN (RSA|EC|OPENSSH) PRIVATE KEY"
)

for pat in "${PATTERNS[@]}"; do
  if rg -n --hidden "${SCAN_EXCLUDES[@]}" "$pat" . >/tmp/oss_guard_hits.txt 2>/dev/null; then
    fail "Forbidden pattern matched: $pat"
    head -10 /tmp/oss_guard_hits.txt >&2
  fi
done
rm -f /tmp/oss_guard_hits.txt

if [[ "$FAILED" -ne 0 ]]; then
  echo "🚫 [OSS-GUARD] Security audit failed. Commit/push aborted." >&2
  exit 1
fi

echo "✅ [OSS-GUARD] Security audit passed (0 private SaaS files, 0 secrets, 0 local deps)."
