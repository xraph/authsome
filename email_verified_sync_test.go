package authsome_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/xraph/warden"
	wardenmem "github.com/xraph/warden/store/memory"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/bridge"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	"github.com/xraph/authsome/store/memory"
	"github.com/xraph/authsome/user"
)

func envOf(t *testing.T, s *memory.Store, uid id.UserID) id.EnvironmentID {
	t.Helper()
	u, err := s.GetUser(context.Background(), uid)
	require.NoError(t, err)
	return u.EnvID
}

// Proving an inbox marks both records of it: the user's EmailVerified and
// the primary row in the user's email set. Social and SSO sign-in link an
// existing account only through a verified email row; with the row left
// unverified, a Google sign-in by someone who verified after signing up
// made a second, emailless account.
func TestVerifyEmail_marksThePrimaryEmailRowVerified(t *testing.T) {
	eng, s := newBootstrapEngine(t)
	ctx := context.Background()
	uid := signUpUnverified(t, eng, "later@example.com")

	rec, err := s.GetUserEmailRecord(ctx, eng.PlatformAppID(), envOf(t, s, uid), "later@example.com")
	require.NoError(t, err)
	require.False(t, rec.Verified, "a fresh sign-up's email row starts unverified")

	secutil.VerifyEmail(t, eng, uid)

	rec, err = s.GetUserEmailRecord(ctx, eng.PlatformAppID(), envOf(t, s, uid), "later@example.com")
	require.NoError(t, err)
	require.True(t, rec.Verified, "verifying the email must mark its row verified too")
}

func TestMarkEmailVerified_marksThePrimaryEmailRowVerified(t *testing.T) {
	eng, s := newBootstrapEngine(t)
	ctx := context.Background()
	uid := signUpUnverified(t, eng, "linked@example.com")
	u, err := s.GetUser(ctx, uid)
	require.NoError(t, err)

	require.NoError(t, eng.MarkEmailVerified(ctx, u))

	rec, err := s.GetUserEmailRecord(ctx, eng.PlatformAppID(), u.EnvID, "linked@example.com")
	require.NoError(t, err)
	require.True(t, rec.Verified, "a magic link or sign-in code must mark the email row verified too")
}

// The emailed-link path, VerifyEmail(token), marks the row as well as the
// code path does.
func TestVerifyEmailToken_marksThePrimaryEmailRowVerified(t *testing.T) {
	eng, s := newBootstrapEngine(t)
	ctx := context.Background()
	uid := signUpUnverified(t, eng, "link@example.com")

	v, err := account.NewVerification(ctx, eng.PlatformAppID(), uid, account.VerificationEmail, 5*time.Minute)
	require.NoError(t, err)
	require.NoError(t, s.CreateVerification(ctx, v))

	require.NoError(t, eng.VerifyEmail(ctx, v.Token))

	rec, err := s.GetUserEmailRecord(ctx, eng.PlatformAppID(), envOf(t, s, uid), "link@example.com")
	require.NoError(t, err)
	require.True(t, rec.Verified, "verifying by link must mark the email row verified too")
}

// A user with no email (a phone-only account) has no row to mark.
func TestMarkEmailVerified_userWithoutAnEmailIsFine(t *testing.T) {
	eng, s := newBootstrapEngine(t)
	ctx := context.Background()
	u := &user.User{ID: id.NewUserID(), AppID: eng.PlatformAppID(), Phone: "+15550100", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.NoError(t, s.CreateUser(ctx, u))

	require.NoError(t, eng.MarkEmailVerified(ctx, u))
}

// rowWriteFailingStore is a store whose MarkUserEmailVerified is down.
type rowWriteFailingStore struct{ *memory.Store }

func (rowWriteFailingStore) MarkUserEmailVerified(context.Context, id.UserID, string) error {
	return errors.New("email rows are read-only right now")
}

// Marking the row is best effort: a failed write is logged, and the user is
// still verified.
func TestMarkEmailVerified_rowWriteFailureDoesNotFailVerification(t *testing.T) {
	s := memory.New()
	w, err := warden.NewEngine(warden.WithStore(wardenmem.New()))
	require.NoError(t, err)
	eng, err := authsome.NewEngine(authsome.WithChronicle(bridge.NewMemoryChronicle()),
		authsome.WithStore(rowWriteFailingStore{Store: s}),
		authsome.WithWarden(w),
		authsome.WithDisableMigrate(),
		authsome.WithConfig(testEngineConfig()),
		authsome.WithBootstrap(),
	)
	require.NoError(t, err)
	ctx := context.Background()
	require.NoError(t, eng.Start(ctx))
	t.Cleanup(func() { _ = eng.Stop(ctx) })
	secutil.RelaxAuthDefaults(t, eng)

	uid := signUpUnverified(t, eng, "flaky@example.com")
	u, err := s.GetUser(ctx, uid)
	require.NoError(t, err)

	require.NoError(t, eng.MarkEmailVerified(ctx, u))

	got, err := s.GetUser(ctx, uid)
	require.NoError(t, err)
	require.True(t, got.EmailVerified, "the user is verified even though the row write failed")
}
