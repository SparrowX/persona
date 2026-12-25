package db

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// releasedGuardCount is what a build released before health_offline_snapshots counts as it starts, word for word. That
// build stops with "installed %d of %d triggers" unless it is releasedGuards.
const releasedGuardCount = `SELECT count(*) FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND t.tgname LIKE 'health_authority_%_guard'
		AND t.tgname NOT IN ('health_authority_row_guard', 'health_authority_no_truncate')
		AND NOT t.tgisinternal`

// releasedGuards: two for each of that build's twelve tables, and two on settings.
const releasedGuards = 26

func TestAnOlderBuildStartsOnTheGuardsOfThisOne(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	count := func() (n int) {
		t.Helper()
		if err := d.pool.QueryRow(ctx, releasedGuardCount).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != releasedGuards {
		t.Fatalf("an older build finds %d guards and stops: it wants %d", n, releasedGuards)
	}
	// A database guarded under the older names, which a build without this rule left, is put right by a start.
	if _, err := d.pool.Exec(ctx, `CREATE TRIGGER health_authority_health_offline_snapshots_guard
		BEFORE INSERT OR UPDATE OR DELETE ON health_offline_snapshots FOR EACH ROW EXECUTE FUNCTION health_authority_write_guard_v3();
		CREATE TRIGGER health_authority_health_offline_snapshots_truncate_guard
		BEFORE TRUNCATE ON health_offline_snapshots FOR EACH STATEMENT EXECUTE FUNCTION health_authority_truncate_guard()`); err != nil {
		t.Fatal(err)
	}
	if err := d.InstallHealthAuthorityGuards(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != releasedGuards {
		t.Fatalf("after a second start an older build finds %d guards, want %d", n, releasedGuards)
	}
	if err := d.CheckHealthAuthorityStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(healthLegacyTables) - len(healthLaterTables); 2*n+2 != releasedGuards {
		t.Errorf("%d tables carry the older names: a table added since belongs in healthLaterTables", n)
	}
	for _, table := range healthLaterTables {
		if !slices.Contains(healthLegacyTables, table) {
			t.Errorf("%s is not guarded", table)
		}
	}
}

// The names are different, the guard is not: a disabled one stops a start, and a frozen authority closes TRUNCATE. The
// blocked writes are TestHealthAuthorityAllLegacyWritesBlockedOutsideLegacy's, which has these tables too.
func TestALaterHealthTableIsGuardedLikeTheOthers(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	for _, table := range healthLaterTables {
		for _, name := range []string{healthTriggerName(table), healthTruncateTriggerName(table)} {
			on, id := pgx.Identifier{table}.Sanitize(), pgx.Identifier{name}.Sanitize()
			if _, err := d.pool.Exec(ctx, `ALTER TABLE `+on+` DISABLE TRIGGER `+id); err != nil {
				t.Fatal(err)
			}
			if d.CheckHealthAuthorityStartup(ctx) == nil {
				t.Errorf("a start goes on without %s", name)
			}
			if _, err := d.pool.Exec(ctx, `ALTER TABLE `+on+` ENABLE TRIGGER `+id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := d.CheckHealthAuthorityStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FreezeHealthAuthority(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for _, table := range healthLaterTables {
		if _, err := d.pool.Exec(ctx, `TRUNCATE `+pgx.Identifier{table}.Sanitize()); err == nil || !strings.Contains(err.Error(), "health legacy TRUNCATE is closed") {
			t.Errorf("TRUNCATE on %s was not blocked by its guard: %v", table, err)
		}
	}
}
