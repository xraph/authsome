//go:build integration

package sqlite

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/authsome/id"
)

// An email row written before canonical_email existed has it empty, and the
// alias check would never find it. The backfill fills it in, and is safe to
// run again.
func TestBackfillCanonicalEmails_StampsRowsFromBeforeTheColumn(t *testing.T) {
	ctx := context.Background()
	exec := openExec(t)
	applyAllMigrations(ctx, t, exec)

	appID, userID := seedLegacyApp(ctx, t, exec)
	rowID := id.NewUserEmailID().String()
	_, err := exec.Exec(ctx,
		`INSERT INTO authsome_user_emails (id, user_id, app_id, env_id, email, is_primary, canonical_email)
		 VALUES (?, ?, ?, '', 'j.ames+old@googlemail.com', 1, '')`,
		rowID, userID, appID)
	require.NoError(t, err)

	require.NoError(t, backfillCanonicalEmails(ctx, exec))
	require.NoError(t, backfillCanonicalEmails(ctx, exec), "a second run is a no-op")

	rows, err := exec.Query(ctx, `SELECT canonical_email FROM authsome_user_emails WHERE id = ?`, rowID)
	require.NoError(t, err)
	defer rows.Close()
	require.True(t, rows.Next())
	var canonical string
	require.NoError(t, rows.Scan(&canonical))
	assert.Equal(t, "james@gmail.com", canonical)
}
