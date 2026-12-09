package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/grove/drivers/sqlitedriver"
	_ "github.com/xraph/grove/drivers/sqlitedriver/sqlitemigrate"
	"github.com/xraph/grove/migrate"

	"github.com/xraph/authsome/id"
)

// SQLite is embedded, so unlike the other migration tests this one needs no
// integration tag and runs in the normal suite.

func openCanonicalTestExec(t *testing.T) migrate.Executor {
	t.Helper()
	ctx := context.Background()
	dsn := "file:" + filepath.Join(t.TempDir(), "canonical.db") + "?cache=shared&_pragma=foreign_keys(1)"
	sdb := sqlitedriver.New()
	require.NoError(t, sdb.Open(ctx, dsn))
	t.Cleanup(func() { _ = sdb.Close() })
	exec, err := migrate.NewExecutorFor(sdb)
	require.NoError(t, err)
	for _, m := range Migrations.Migrations() {
		require.NoErrorf(t, m.Up(ctx, exec), "migration %s (%s)", m.Version, m.Name)
	}
	return exec
}

func canonicalOf(ctx context.Context, t *testing.T, exec migrate.Executor, rowID string) string {
	t.Helper()
	rows, err := exec.Query(ctx, `SELECT canonical_email FROM authsome_user_emails WHERE id = ?`, rowID)
	require.NoError(t, err)
	defer rows.Close()
	require.True(t, rows.Next(), "email row %s not found", rowID)
	var canonical string
	require.NoError(t, rows.Scan(&canonical))
	return canonical
}

// An email row written before canonical_email existed has it empty, and the
// alias check would never find it. The backfill fills it in, leaves rows that
// already have one alone, and is safe to run again.
func TestBackfillCanonicalEmails_StampsRowsFromBeforeTheColumn(t *testing.T) {
	ctx := context.Background()
	exec := openCanonicalTestExec(t)

	appID := id.NewAppID().String()
	userID := id.NewUserID().String()
	_, err := exec.Exec(ctx, `INSERT INTO authsome_apps (id, name, slug) VALUES (?, 'Legacy', ?)`, appID, "legacy-"+appID[len(appID)-8:])
	require.NoError(t, err)
	_, err = exec.Exec(ctx, `INSERT INTO authsome_users (id, app_id, env_id, email) VALUES (?, ?, '', 'legacy@test.com')`, userID, appID)
	require.NoError(t, err)

	legacy := id.NewUserEmailID().String()
	stamped := id.NewUserEmailID().String()
	_, err = exec.Exec(ctx,
		`INSERT INTO authsome_user_emails (id, user_id, app_id, env_id, email, is_primary, canonical_email)
		 VALUES (?, ?, ?, '', 'j.ames+old@googlemail.com', 1, ''),
		        (?, ?, ?, '', 'other+x@example.com', 0, 'already@set.com')`,
		legacy, userID, appID, stamped, userID, appID)
	require.NoError(t, err)

	require.NoError(t, backfillCanonicalEmails(ctx, exec))
	require.NoError(t, backfillCanonicalEmails(ctx, exec), "a second run is a no-op")

	assert.Equal(t, "james@gmail.com", canonicalOf(ctx, t, exec, legacy))
	assert.Equal(t, "already@set.com", canonicalOf(ctx, t, exec, stamped), "a row that has one is not rewritten")
}

// The migration's Down removes what its Up added, so a rollback leaves the
// table as it was.
func TestCanonicalEmailMigration_DownRemovesTheColumn(t *testing.T) {
	ctx := context.Background()
	exec := openCanonicalTestExec(t)

	var down func(context.Context, migrate.Executor) error
	for _, m := range Migrations.Migrations() {
		if m.Name == "add_user_email_canonical" {
			down = m.Down
		}
	}
	require.NotNil(t, down, "migration add_user_email_canonical is registered")
	require.NoError(t, down(ctx, exec))

	_, err := exec.Query(ctx, `SELECT canonical_email FROM authsome_user_emails`)
	assert.Error(t, err, "the column is gone after Down")
}
