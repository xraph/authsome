package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/grove"
	"github.com/xraph/grove/drivers/sqlitedriver"

	"github.com/xraph/authsome/app"
	"github.com/xraph/authsome/environment"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/store"
)

// A row whose user id is not a user id is reported, not followed.
func TestGetUserByCanonicalEmail_MalformedUserIDIsAnError(t *testing.T) {
	ctx := context.Background()
	sdb := sqlitedriver.New()
	require.NoError(t, sdb.Open(ctx, "file:"+filepath.Join(t.TempDir(), "uid.db")+"?cache=shared&_pragma=foreign_keys(1)"))
	db, err := grove.Open(sdb)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	s := New(db)
	require.NoError(t, s.Migrate(ctx))

	a := &app.App{ID: id.NewAppID(), Name: "Uid", Slug: "uid", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.NoError(t, s.CreateApp(ctx, a))
	env := &environment.Environment{ID: id.NewEnvironmentID(), AppID: a.ID, Name: "Production", Slug: "production",
		Type: environment.TypeProduction, IsDefault: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.NoError(t, s.CreateEnvironment(ctx, env))

	_, err = sdb.Exec(ctx, `INSERT INTO authsome_users (id, app_id, env_id, email) VALUES ('not-a-user-id', ?, ?, 'james@gmail.com')`,
		a.ID.String(), env.ID.String())
	require.NoError(t, err)
	_, err = sdb.Exec(ctx, `INSERT INTO authsome_user_emails (id, user_id, app_id, env_id, email, is_primary, canonical_email)
		VALUES (?, 'not-a-user-id', ?, ?, 'james@gmail.com', 1, 'james@gmail.com')`,
		id.NewUserEmailID().String(), a.ID.String(), env.ID.String())
	require.NoError(t, err)

	_, err = s.GetUserByCanonicalEmail(ctx, a.ID, id.Nil, "james@gmail.com")
	require.Error(t, err)
	assert.NotErrorIs(t, err, store.ErrNotFound)
}
