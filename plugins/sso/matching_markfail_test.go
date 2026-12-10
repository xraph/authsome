package sso

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	log "github.com/xraph/go-utils/log"

	"github.com/xraph/authsome/id"
	memory "github.com/xraph/authsome/store/memory"
)

// markFailingStore is a store whose MarkUserEmailVerified is down.
type markFailingStore struct{ *memory.Store }

func (markFailingStore) MarkUserEmailVerified(context.Context, id.UserID, string) error {
	return errors.New("email rows are read-only right now")
}

// Marking the stale row is best effort: when that write fails the account is
// still linked, and the failure is only logged.
func TestLinkableExistingUser_StaleRowMarkFailureStillLinks(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	p := New()
	p.SetStore(markFailingStore{Store: s})
	p.logger = log.NewNoopLogger()
	appID, envID := id.NewAppID(), id.NewEnvironmentID()

	u := seedUserWithEmail(t, s, appID, envID, "member@example.org", false, "own-password-hash")
	u.EmailVerified = true
	require.NoError(t, s.UpdateUser(ctx, u))

	got, err := p.linkableExistingUser(ctx, appID, envID, "member@example.org")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, u.ID, got.ID)

	rec, err := s.GetUserEmailRecord(ctx, appID, envID, "member@example.org")
	require.NoError(t, err)
	assert.False(t, rec.Verified, "the failed write left the row as it was")
}
