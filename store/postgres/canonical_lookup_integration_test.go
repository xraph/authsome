//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/store"
)

// Named TestStoreConformance_ so the Store Conformance CI job runs it.
//
// A row whose user id is not a user id is reported, not followed, and a query
// that cannot run is not mistaken for a miss.
func TestStoreConformance_CanonicalLookupFailures(t *testing.T) {
	s, pgdb := setupTestDatabase(t, true)
	ctx := context.Background()
	a := createTestApp(t, s, "canonical-bad-uid")
	envID := testEnvID(t, a.ID)

	_, err := pgdb.Exec(ctx, `INSERT INTO authsome_users (id, app_id, env_id, email) VALUES ('not-a-user-id', $1, $2, 'james@gmail.com')`,
		a.ID.String(), envID.String())
	require.NoError(t, err)
	_, err = pgdb.Exec(ctx, `INSERT INTO authsome_user_emails (id, user_id, app_id, env_id, email, is_primary, canonical_email)
		VALUES ($1, 'not-a-user-id', $2, $3, 'james@gmail.com', TRUE, 'james@gmail.com')`,
		id.NewUserEmailID().String(), a.ID.String(), envID.String())
	require.NoError(t, err)

	_, err = s.GetUserByCanonicalEmail(ctx, a.ID, id.Nil, "james@gmail.com")
	require.Error(t, err)
	assert.NotErrorIs(t, err, store.ErrNotFound)
}
