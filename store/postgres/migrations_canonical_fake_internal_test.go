package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/grove/driver"
	"github.com/xraph/grove/migrate"
)

// These tests drive the canonical-email migration through a fake executor,
// so every step, including each way it can fail, is checked without a
// database. The fake fails the first statement containing failOn.

type fakeCanonicalRows struct {
	rows    [][2]string
	i       int
	scanErr error
	iterErr error
}

func (r *fakeCanonicalRows) Next() bool                 { r.i++; return r.i <= len(r.rows) }
func (r *fakeCanonicalRows) Columns() ([]string, error) { return []string{"id", "email"}, nil }
func (r *fakeCanonicalRows) Close() error               { return nil }
func (r *fakeCanonicalRows) Err() error                 { return r.iterErr }
func (r *fakeCanonicalRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	*dest[0].(*string), *dest[1].(*string) = r.rows[r.i-1][0], r.rows[r.i-1][1]
	return nil
}

type fakeCanonicalExec struct {
	migrate.Executor // unused methods; calling one panics
	rows             *fakeCanonicalRows
	failOn           string
	execs            []string
	args             [][]any
}

var errFakeExec = errors.New("statement refused")

func (f *fakeCanonicalExec) Exec(_ context.Context, query string, args ...any) (driver.Result, error) {
	if f.failOn != "" && strings.Contains(query, f.failOn) {
		return nil, errFakeExec
	}
	f.execs = append(f.execs, strings.TrimSpace(query))
	f.args = append(f.args, args)
	return nil, nil
}

func (f *fakeCanonicalExec) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	if f.failOn != "" && strings.Contains(query, f.failOn) {
		return nil, errFakeExec
	}
	if f.rows == nil {
		return &fakeCanonicalRows{}, nil
	}
	return f.rows, nil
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

func TestBackfillCanonicalEmails_WritesEachRowsCanonicalForm(t *testing.T) {
	f := &fakeCanonicalExec{rows: &fakeCanonicalRows{rows: [][2]string{
		{"ue_1", "J.Ames+news@googlemail.com"},
		{"ue_2", "pat+x@example.com"},
	}}}
	require.NoError(t, backfillCanonicalEmails(context.Background(), f))

	require.Len(t, f.args, 2)
	assert.Equal(t, []any{"james@gmail.com", "ue_1"}, f.args[0])
	assert.Equal(t, []any{"pat@example.com", "ue_2"}, f.args[1])
}

func TestBackfillCanonicalEmails_ReportsEachFailure(t *testing.T) {
	cases := []struct {
		name string
		exec *fakeCanonicalExec
		want string
	}{
		{"listing fails", &fakeCanonicalExec{failOn: "SELECT"}, "list emails"},
		{"a row will not scan", &fakeCanonicalExec{rows: &fakeCanonicalRows{rows: [][2]string{{"ue_1", "a@b.c"}}, scanErr: errFakeExec}}, "scan email row"},
		{"iteration fails", &fakeCanonicalExec{rows: &fakeCanonicalRows{iterErr: errFakeExec}}, "iterate email rows"},
		{"an update fails", &fakeCanonicalExec{rows: &fakeCanonicalRows{rows: [][2]string{{"ue_1", "a@b.c"}}}, failOn: "UPDATE"}, "backfill canonical email for ue_1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := backfillCanonicalEmails(context.Background(), tc.exec)
			require.ErrorIs(t, err, errFakeExec)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestCanonicalEmailMigration_UpAddsBackfillsThenIndexes(t *testing.T) {
	f := &fakeCanonicalExec{}
	require.NoError(t, canonicalMigration(t).Up(context.Background(), f))

	require.Len(t, f.execs, 2)
	assert.Contains(t, f.execs[0], "ADD COLUMN")
	assert.Contains(t, f.execs[1], "CREATE INDEX")
}

func TestCanonicalEmailMigration_UpStopsAtTheFirstFailure(t *testing.T) {
	for _, failOn := range []string{"ADD COLUMN", "SELECT", "CREATE INDEX"} {
		t.Run(failOn, func(t *testing.T) {
			err := canonicalMigration(t).Up(context.Background(), &fakeCanonicalExec{failOn: failOn})
			assert.ErrorIs(t, err, errFakeExec)
		})
	}
}

func TestCanonicalEmailMigration_DownDropsTheIndexThenTheColumn(t *testing.T) {
	f := &fakeCanonicalExec{}
	require.NoError(t, canonicalMigration(t).Down(context.Background(), f))
	require.Len(t, f.execs, 2)
	assert.Contains(t, f.execs[0], "DROP INDEX")
	assert.Contains(t, f.execs[1], "DROP COLUMN")

	for _, failOn := range []string{"DROP INDEX", "DROP COLUMN"} {
		err := canonicalMigration(t).Down(context.Background(), &fakeCanonicalExec{failOn: failOn})
		assert.ErrorIs(t, err, errFakeExec, failOn)
	}
}
