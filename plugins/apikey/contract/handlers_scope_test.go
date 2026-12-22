package contract

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xraph/keysmith"
	ksmemory "github.com/xraph/keysmith/store/memory"

	dashauth "github.com/xraph/forge/extensions/dashboard/auth"
	"github.com/xraph/forge/extensions/dashboard/contract"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/apikey"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	"github.com/xraph/authsome/user"
)

// The dashboard acts in one app at a time, the one the principal's app_id
// claim names. Another app's key must look exactly like a key that does not
// exist, whichever store holds it.

// forEachKeyStore runs fn on an engine using the composite store's keys and
// on one that keeps them in Keysmith.
func forEachKeyStore(t *testing.T, fn func(t *testing.T, eng *authsome.Engine)) {
	t.Helper()
	t.Run("default store", func(t *testing.T) {
		fn(t, secutil.NewTestEngine(t))
	})
	t.Run("keysmith", func(t *testing.T) {
		ks, err := keysmith.NewEngine(keysmith.WithStore(ksmemory.New()))
		if err != nil {
			t.Fatal(err)
		}
		fn(t, secutil.NewTestEngine(t, authsome.WithKeysmith(ks)))
	})
}

func principalIn(appID id.AppID, userID id.UserID) contract.Principal {
	return contract.Principal{
		User:   &dashauth.UserInfo{Subject: userID.String()},
		Claims: map[string]any{"app_id": appID.String()},
	}
}

func seedKey(t *testing.T, eng *authsome.Engine, appID id.AppID, userID id.UserID) *apikey.APIKey {
	t.Helper()
	_, hash, prefix, err := apikey.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	k := &apikey.APIKey{
		ID: id.NewAPIKeyID(), AppID: appID, UserID: userID, Name: "seeded",
		KeyHash: hash, KeyPrefix: prefix, CreatedAt: now, UpdatedAt: now,
	}
	if err := eng.APIKeyStore().CreateAPIKey(context.Background(), k); err != nil {
		t.Fatal(err)
	}
	return k
}

func seedUser(t *testing.T, eng *authsome.Engine, appID id.AppID, email string) *user.User {
	t.Helper()
	u := &user.User{ID: id.NewUserID(), AppID: appID, Email: email}
	if err := eng.Store().CreateUserWithPrimaryEmail(context.Background(), u, user.NewPrimaryEmail(u, "admin")); err != nil {
		t.Fatal(err)
	}
	return u
}

func isRevoked(t *testing.T, eng *authsome.Engine, keyID id.APIKeyID) bool {
	t.Helper()
	k, err := eng.APIKeyStore().GetAPIKey(context.Background(), keyID)
	if err != nil {
		t.Fatal(err)
	}
	return k.Revoked
}

// expectSameNotFound checks that both errors are NOT_FOUND with one message,
// so the answer never says that the key exists in another app.
func expectSameNotFound(t *testing.T, foreign, missing error) {
	t.Helper()
	expectCode(t, foreign, contract.CodeNotFound)
	expectCode(t, missing, contract.CodeNotFound)
	var f, m *contract.Error
	if !errors.As(foreign, &f) || !errors.As(missing, &m) || f.Message != m.Message {
		t.Fatalf("another app's key answers %q, a missing key answers %q", foreign, missing)
	}
}

func TestAPIKeysDetail_StaysInThePrincipalsApp(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, eng *authsome.Engine) {
		ctx := context.Background()
		mine, theirs := id.NewAppID(), id.NewAppID()
		p := principalIn(mine, id.NewUserID())
		h := apikeysDetailHandler(Deps{Engine: eng})

		own := seedKey(t, eng, mine, id.NewUserID())
		got, err := h(ctx, GetAPIKeyInput{ID: own.ID.String()}, p)
		if err != nil {
			t.Fatalf("a key in the principal's app must be readable: %v", err)
		}
		if got.ID != own.ID.String() || got.AppID != mine.String() {
			t.Fatalf("unexpected detail: %+v", got)
		}

		foreign := seedKey(t, eng, theirs, id.NewUserID())
		leaked, foreignErr := h(ctx, GetAPIKeyInput{ID: foreign.ID.String()}, p)
		if foreignErr == nil {
			t.Fatalf("read another app's key: %+v", leaked)
		}
		_, missingErr := h(ctx, GetAPIKeyInput{ID: id.NewAPIKeyID().String()}, p)
		expectSameNotFound(t, foreignErr, missingErr)
	})
}

func TestAPIKeysRevoke_StaysInThePrincipalsApp(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, eng *authsome.Engine) {
		ctx := context.Background()
		mine, theirs := id.NewAppID(), id.NewAppID()
		p := principalIn(mine, id.NewUserID())
		h := apikeysRevokeHandler(Deps{Engine: eng})

		foreign := seedKey(t, eng, theirs, id.NewUserID())
		_, foreignErr := h(ctx, RevokeAPIKeyInput{ID: foreign.ID.String()}, p)
		if isRevoked(t, eng, foreign.ID) {
			t.Fatal("another app's key was revoked")
		}
		_, missingErr := h(ctx, RevokeAPIKeyInput{ID: id.NewAPIKeyID().String()}, p)
		expectSameNotFound(t, foreignErr, missingErr)

		own := seedKey(t, eng, mine, id.NewUserID())
		if _, err := h(ctx, RevokeAPIKeyInput{ID: own.ID.String()}, p); err != nil {
			t.Fatalf("a key in the principal's app must be revocable: %v", err)
		}
		if !isRevoked(t, eng, own.ID) {
			t.Fatal("the principal's own app key was not revoked")
		}
	})
}

// A key signs its requests in as the user it is bound to, so an operator must
// not bind one to a user of another app.
func TestAPIKeysCreate_RefusesAnotherAppsUser(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, eng *authsome.Engine) {
		ctx := context.Background()
		mine, theirs := id.NewAppID(), id.NewAppID()
		p := principalIn(mine, id.NewUserID())
		h := apikeysCreateHandler(Deps{Engine: eng})

		victim := seedUser(t, eng, theirs, "victim@example.com")
		created, foreignErr := h(ctx, CreateAPIKeyInput{Name: "k", UserID: victim.ID.String()}, p)
		if foreignErr == nil {
			t.Fatalf("minted a key for another app's user: id=%s", created.ID)
		}
		_, missingErr := h(ctx, CreateAPIKeyInput{Name: "k", UserID: id.NewUserID().String()}, p)
		expectSameNotFound(t, foreignErr, missingErr)

		list, err := eng.APIKeyStore().ListAPIKeysByApp(ctx, mine)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Fatalf("a refused create left %d keys behind", len(list))
		}

		member := seedUser(t, eng, mine, "member@example.com")
		if _, err := h(ctx, CreateAPIKeyInput{Name: "k", UserID: member.ID.String()}, p); err != nil {
			t.Fatalf("a key for a user of the principal's app must be created: %v", err)
		}
	})
}

// A platform operator who switched the dashboard to a tenant app has no user
// record there, and may still mint a key in that app that acts as themselves.
func TestAPIKeysCreate_OperatorMayBindTheKeyToThemselves(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, eng *authsome.Engine) {
		operator := seedUser(t, eng, eng.PlatformAppID(), "operator@example.com")
		tenant := id.NewAppID()
		created, err := apikeysCreateHandler(Deps{Engine: eng})(context.Background(),
			CreateAPIKeyInput{Name: "k", UserID: operator.ID.String()}, principalIn(tenant, operator.ID))
		if err != nil || !created.OK {
			t.Fatalf("created = %+v, err = %v", created, err)
		}
	})
}
