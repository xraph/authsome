package mongo

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/xraph/grove/migrate"
)

// fakeBackfillColl stands in for the email collection: Find hands back docs,
// and either call can be made to fail.
type fakeBackfillColl struct {
	docs      []any
	findErr   error
	updateErr error
	updates   map[string]string
}

var errFakeColl = errors.New("collection refused")

func (f *fakeBackfillColl) Find(context.Context, any, ...options.Lister[options.FindOptions]) (*mongo.Cursor, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	return mongo.NewCursorFromDocuments(f.docs, nil, nil)
}

func (f *fakeBackfillColl) UpdateByID(_ context.Context, id any, update any, _ ...options.Lister[options.UpdateOneOptions]) (*mongo.UpdateResult, error) {
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	if f.updates == nil {
		f.updates = map[string]string{}
	}
	f.updates[id.(string)] = update.(bson.M)["$set"].(bson.M)["canonical_email"].(string)
	return &mongo.UpdateResult{}, nil
}

func TestBackfillCanonicalEmails_WritesEachDocsCanonicalForm(t *testing.T) {
	f := &fakeBackfillColl{docs: []any{
		bson.D{{Key: "_id", Value: "ue_1"}, {Key: "email", Value: "J.Ames+news@googlemail.com"}},
		bson.D{{Key: "_id", Value: "ue_2"}, {Key: "email", Value: "pat+x@example.com"}},
	}}
	require.NoError(t, backfillCanonicalEmails(context.Background(), f))
	assert.Equal(t, map[string]string{"ue_1": "james@gmail.com", "ue_2": "pat@example.com"}, f.updates)
}

func TestBackfillCanonicalEmails_ReportsEachFailure(t *testing.T) {
	cases := []struct {
		name string
		coll *fakeBackfillColl
		want string
	}{
		{"listing fails", &fakeBackfillColl{findErr: errFakeColl}, "list emails"},
		{"a doc will not decode", &fakeBackfillColl{docs: []any{bson.D{{Key: "_id", Value: int32(7)}}}}, "read emails"},
		{"an update fails", &fakeBackfillColl{docs: []any{bson.D{{Key: "_id", Value: "ue_1"}, {Key: "email", Value: "a@b.c"}}}, updateErr: errFakeColl}, "backfill canonical email for ue_1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := backfillCanonicalEmails(context.Background(), tc.coll)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func canonicalMigration(t *testing.T) *migrate.Migration {
	t.Helper()
	for _, m := range Migrations.Migrations() {
		if m.Name == "add_user_email_canonical" {
			return m
		}
	}
	t.Fatal("migration add_user_email_canonical is not registered")
	return nil
}

// notMongoExec is any executor that is not mongo's.
type notMongoExec struct{ migrate.Executor }

func TestCanonicalEmailMigration_RefusesANonMongoExecutor(t *testing.T) {
	err := canonicalMigration(t).Up(context.Background(), notMongoExec{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected mongomigrate executor")
}

// Down has nothing to undo: an extra field and index are harmless to the
// code before this migration.
func TestCanonicalEmailMigration_DownIsANoOp(t *testing.T) {
	assert.NoError(t, canonicalMigration(t).Down(context.Background(), notMongoExec{}))
}
