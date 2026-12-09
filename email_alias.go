package authsome

import (
	"context"
	"errors"
	"fmt"

	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/settings"
	"github.com/xraph/authsome/store"
	"github.com/xraph/authsome/user"
)

// emailAliasesBlocked reports whether appID refuses sign-ups from an alias of
// an inbox that already has an account. It defaults to on, and settings.Get
// answers with that default when the lookup fails, so an outage keeps the
// check on.
func (e *Engine) emailAliasesBlocked(ctx context.Context, appID id.AppID) bool {
	opts := settings.ResolveOpts{}
	if appID.Prefix() != "" {
		opts.AppID = appID.String()
	}
	on, _ := settings.Get(ctx, e.Settings(), SettingBlockEmailAliases, opts) //nolint:errcheck // on error Get returns the default, which is on
	return on
}

// checkEmailAlias refuses email when it is an alias of an inbox that already
// has an account in appID: a "+tag", or Gmail's ignored dots and googlemail
// spelling. The exact-address check runs before this one, so a hit here is
// always a different spelling of a taken inbox. The answer is
// account.ErrEmailAliasTaken, which wraps account.ErrEmailTaken.
//
// A store that cannot look up canonical addresses skips the check.
func (e *Engine) checkEmailAlias(ctx context.Context, appID id.AppID, email string) error {
	if email == "" || !e.emailAliasesBlocked(ctx, appID) {
		return nil
	}
	lookup, ok := UnwrapStore(e.store).(user.CanonicalEmailLookup)
	if !ok {
		return nil
	}
	_, err := lookup.GetUserByCanonicalEmail(ctx, appID, id.Nil, user.CanonicalEmail(email))
	switch {
	case err == nil:
		return account.ErrEmailAliasTaken
	case errors.Is(err, store.ErrNotFound):
		return nil
	default:
		return fmt.Errorf("authsome: check email alias: %w", err)
	}
}
