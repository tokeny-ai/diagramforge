package storage

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// Members provisioned through Tokeny SSO before 0005 keep their home identity, so their AI key and
// team groups in other organizations resolve after the upgrade.
func TestSSOIdentityBackfill(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(filepath.Join(t.TempDir(), "backfill.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer store.Close()

	entries, err := fs.ReadDir(MigrationsFS, "migrations/sqlite")
	if err != nil {
		t.Fatal(err)
	}
	before, all := fstest.MapFS{}, fstest.MapFS{}
	for _, e := range entries {
		data, err := fs.ReadFile(MigrationsFS, "migrations/sqlite/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		all["m/"+e.Name()] = &fstest.MapFile{Data: data}
		if !strings.HasPrefix(e.Name(), "0005_") {
			before["m/"+e.Name()] = &fstest.MapFile{Data: data}
		}
	}
	if err := store.MigrateWithFS(ctx, before, "m"); err != nil {
		t.Fatalf("migrate to 0004: %v", err)
	}
	if err := store.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
		for _, q := range []string{
			`INSERT INTO dfg_tenants (id, slug, name, plan, status, quota_json, watermark_json, branding_json, created_at, updated_at, deleted_at)
			 VALUES ('tnt_tokeny_10086', 'tokeny-10086', 'Alice', 'team', 'active', '{}', '{}', '{}', 1, 1, 0),
			        ('tnt_local', 'local', 'Local', 'team', 'active', '{}', '{}', '{}', 1, 1, 0)`,
			`INSERT INTO dfg_users (id, tenant_id, email, display_name, created_at, updated_at)
			 VALUES ('usr_alice', 'tnt_tokeny_10086', 'tokeny-10086@sso.tokeny.local', 'Alice', 7, 7),
			        ('usr_other', 'tnt_tokeny_10086', 'tokeny-555@sso.tokeny.local', 'Other', 8, 8),
			        ('usr_local', 'tnt_local', 'tokeny-1@sso.tokeny.local', 'Local', 9, 9)`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := store.MigrateWithFS(ctx, all, "m"); err != nil {
		t.Fatalf("migrate 0005: %v", err)
	}

	rows, err := store.Read().QueryContext(ctx, `SELECT provider, external_member_id, tenant_id, user_id, is_home, created_at FROM dfg_sso_identities`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var provider, tenant, user string
		var ext, home, created int64
		if err := rows.Scan(&provider, &ext, &tenant, &user, &home, &created); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{provider, tenant, user}, "/"))
		if ext != 10086 || home != 1 || created != 7 {
			t.Fatalf("unexpected identity row: ext=%d home=%d created=%d", ext, home, created)
		}
	}
	if len(got) != 1 || got[0] != "tokeny/tnt_tokeny_10086/usr_alice" {
		t.Fatalf("expected only Alice's home identity, got %v", got)
	}
}
