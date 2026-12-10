//go:build integration

package mongo

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/xraph/grove"
	"github.com/xraph/grove/drivers/mongodriver"
	"github.com/xraph/grove/drivers/mongodriver/mongomigrate"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/store"
)

// Named TestStoreConformance_ / TestMigration_ so the Store Conformance CI
// job, which filters on those prefixes, runs them against its replica set.

func openCanonicalTestStore(t *testing.T) *Store {
	t.Helper()
	uri := os.Getenv("AUTHSOME_MONGO_URI")
	if uri == "" {
		t.Skip("AUTHSOME_MONGO_URI not set; skipping mongo integration test")
	}
	ctx := context.Background()
	mdb := mongodriver.New()
	require.NoError(t, mdb.Open(ctx, uri))
	db, err := grove.Open(mdb)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	s := New(db)
	require.NoError(t, s.Migrate(ctx))
	return s
}

func cancelledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestStoreConformance_CanonicalLookupFailures(t *testing.T) {
	s := openCanonicalTestStore(t)
	appID := id.NewAppID()

	_, err := s.GetUserByCanonicalEmail(cancelledContext(), appID, id.Nil, "james@gmail.com")
	require.Error(t, err)
	assert.NotErrorIs(t, err, store.ErrNotFound, "a failed query is not a miss")

	// A row whose user id is not a user id is reported, not followed.
	_, err = s.mdb.Collection(colUserEmails).InsertOne(context.Background(), bson.M{
		"_id": id.NewUserEmailID().String(), "user_id": "not-a-user-id", "app_id": appID.String(),
		"env_id": id.NewEnvironmentID().String(), "email": "james@gmail.com",
		"canonical_email": "james@gmail.com", "is_primary": true,
	})
	require.NoError(t, err)
	_, err = s.GetUserByCanonicalEmail(context.Background(), appID, id.Nil, "james@gmail.com")
	require.Error(t, err)
	assert.NotErrorIs(t, err, store.ErrNotFound)
}

// The migration stops at its first failing step.
func TestMigration_CanonicalEmailUpStopsAtAFailingStep(t *testing.T) {
	s := openCanonicalTestStore(t)
	err := canonicalMigration(t).Up(cancelledContext(), mongomigrate.New(s.mdb))
	assert.Error(t, err)
}
