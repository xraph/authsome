package authsome_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/settings"
	"github.com/xraph/authsome/store"
	"github.com/xraph/authsome/store/memory"
	"github.com/xraph/authsome/user"
)

const aliasTestPassword = "Secure-P@ssword-91"

// One inbox gets one account: a plus tag, or Gmail's ignored dots, must not
// mint a second account for an address that already has one.
func TestSignUp_RefusesAnAliasOfAnExistingInbox(t *testing.T) {
	cases := []struct {
		name, first, second string
	}{
		{"plus tag on a taken address", "james@example.com", "james+1@example.com"},
		{"base address after a tagged one", "james+hello@example.com", "james@example.com"},
		{"two different tags", "james+a@example.com", "james+b@example.com"},
		{"gmail dots", "james@gmail.com", "j.a.mes@gmail.com"},
		{"googlemail with a tag", "james@gmail.com", "James+x@googlemail.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, _ := newTestEngine(t)
			ctx := context.Background()
			_, _, err := eng.SignUp(ctx, &account.SignUpRequest{AppID: testAppID(t), Email: tc.first, Password: aliasTestPassword})
			require.NoError(t, err)

			_, _, err = eng.SignUp(ctx, &account.SignUpRequest{AppID: testAppID(t), Email: tc.second, Password: aliasTestPassword})
			require.ErrorIs(t, err, account.ErrEmailAliasTaken)
			assert.ErrorIs(t, err, account.ErrEmailTaken,
				"an alias is reported like a taken email, so the API stays enumeration-safe")
		})
	}
}

func TestSignUp_DifferentInboxesAreNotAliases(t *testing.T) {
	eng, _ := newTestEngine(t)
	ctx := context.Background()
	for _, email := range []string{
		"james@example.com",
		"j.ames@example.com", // dots matter outside gmail
		"james@example.org",  // other domain
		"jamesb@example.com",
	} {
		_, _, err := eng.SignUp(ctx, &account.SignUpRequest{AppID: testAppID(t), Email: email, Password: aliasTestPassword})
		require.NoError(t, err, email)
	}
}

func TestSignUp_AliasesAllowedWhenTheAppTurnsTheCheckOff(t *testing.T) {
	eng, _ := newTestEngine(t)
	ctx := context.Background()
	appID := testAppID(t)
	raw, err := json.Marshal(false)
	require.NoError(t, err)
	require.NoError(t, eng.Settings().Set(ctx, "auth.block_email_aliases", raw,
		settings.ScopeApp, appID.String(), appID.String(), "", "test"))

	_, _, err = eng.SignUp(ctx, &account.SignUpRequest{AppID: appID, Email: "james@example.com", Password: aliasTestPassword})
	require.NoError(t, err)
	_, _, err = eng.SignUp(ctx, &account.SignUpRequest{AppID: appID, Email: "james+1@example.com", Password: aliasTestPassword})
	assert.NoError(t, err)
}

func TestSignUpPasswordless_RefusesAnAliasOfAnExistingInbox(t *testing.T) {
	eng, _ := newTestEngine(t)
	ctx := context.Background()
	_, _, err := eng.SignUp(ctx, &account.SignUpRequest{AppID: testAppID(t), Email: "james@example.com", Password: aliasTestPassword})
	require.NoError(t, err)

	_, err = eng.SignUpPasswordless(ctx, &account.SignUpRequest{AppID: testAppID(t), Email: "james+2@example.com"})
	assert.ErrorIs(t, err, account.ErrEmailTaken)
}

// storeWithoutCanonicalLookup hides GetUserByCanonicalEmail: embedding the
// interface promotes only store.Store's methods, the way a custom store
// written before the alias check looks.
type storeWithoutCanonicalLookup struct{ store.Store }

func TestSignUp_StoreWithoutCanonicalLookupSkipsTheAliasCheck(t *testing.T) {
	inner := memory.New()
	eng, _ := newTestEngineOver(t, inner, &storeWithoutCanonicalLookup{Store: inner})
	ctx := context.Background()

	_, _, err := eng.SignUp(ctx, &account.SignUpRequest{AppID: testAppID(t), Email: "james@example.com", Password: aliasTestPassword})
	require.NoError(t, err)
	_, _, err = eng.SignUp(ctx, &account.SignUpRequest{AppID: testAppID(t), Email: "james+1@example.com", Password: aliasTestPassword})
	assert.NoError(t, err, "a custom store keeps working; it just has no alias check")
}

// failingCanonicalLookup is a store whose canonical lookup is down.
type failingCanonicalLookup struct{ *memory.Store }

var errCanonicalLookupDown = errors.New("canonical lookup is down")

func (failingCanonicalLookup) GetUserByCanonicalEmail(context.Context, id.AppID, id.EnvironmentID, string) (*user.User, error) {
	return nil, errCanonicalLookupDown
}

func TestSignUp_AFailedAliasLookupRefusesTheSignUp(t *testing.T) {
	inner := memory.New()
	eng, _ := newTestEngineOver(t, inner, failingCanonicalLookup{Store: inner})

	_, _, err := eng.SignUp(context.Background(), &account.SignUpRequest{AppID: testAppID(t), Email: "james@example.com", Password: aliasTestPassword})
	require.ErrorIs(t, err, errCanonicalLookupDown, "fail closed: a lookup that could not run does not let the sign-up through")
	assert.NotErrorIs(t, err, account.ErrEmailTaken, "and it is not reported as a taken email")
}
