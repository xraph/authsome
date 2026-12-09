package authsome_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	"github.com/xraph/authsome/store/memory"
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
