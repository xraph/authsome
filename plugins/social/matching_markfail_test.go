package social

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	log "github.com/xraph/go-utils/log"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/store/memory"
	"github.com/xraph/authsome/user"
)

// markFailingStore is a store whose MarkUserEmailVerified is down.
type markFailingStore struct{ *memory.Store }

func (markFailingStore) MarkUserEmailVerified(context.Context, id.UserID, string) error {
	return errors.New("email rows are read-only right now")
}

// Marking the stale row is best effort: when that write fails the sign-in
// still links to the existing account, and the failure is only logged.
func TestResolve_StaleRowMarkFailureStillLinks(t *testing.T) {
	ctx := context.Background()
	p, ms := newResolveTestPlugin(t)
	p.SetStore(markFailingStore{Store: ms})
	p.logger = log.NewNoopLogger()
	appID, envID := id.NewAppID(), id.NewEnvironmentID()

	existing := &user.User{ID: id.NewUserID(), AppID: appID, EnvID: envID, Email: "a@x.com", EmailVerified: true}
	require.NoError(t, ms.CreateUserWithPrimaryEmail(ctx, existing, &user.UserEmail{
		ID: id.NewUserEmailID(), UserID: existing.ID, AppID: appID, EnvID: envID,
		Email: "a@x.com", Verified: false, IsPrimary: true, Source: "signup",
	}))

	pu := &ProviderUser{
		ProviderUserID: "g-3", Email: "a@x.com", EmailVerified: true,
		Emails: []ProviderEmail{{Email: "a@x.com", Verified: true, Primary: true}},
	}
	got, err := p.resolveUserForCallback(ctx, appID, envID, "google", pu, tok(), signUpClient{})
	require.NoError(t, err)
	assert.Equal(t, existing.ID.String(), got.ID.String())

	rec, err := ms.GetUserEmailRecord(ctx, appID, envID, "a@x.com")
	require.NoError(t, err)
	assert.False(t, rec.Verified, "the failed write left the row as it was")
}
