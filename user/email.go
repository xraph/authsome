package user

import (
	"strings"
	"time"

	"github.com/xraph/authsome/id"
)

// UserEmail is a single email address belonging to a user. A user may own
// multiple emails; exactly one is marked primary and mirrors User.Email /
// User.EmailVerified. Email uniqueness is enforced per (AppID, EnvID, Email)
// so an address can belong to at most one account within an environment.
type UserEmail struct { //nolint:revive // exported name stutter is intentional: User.Email is the field, UserEmail is the row type
	ID        id.UserEmailID   `json:"id"`
	UserID    id.UserID        `json:"user_id"`
	AppID     id.AppID         `json:"app_id"`
	EnvID     id.EnvironmentID `json:"env_id"`
	Email     string           `json:"email"` // always stored lowercased + trimmed
	Verified  bool             `json:"verified"`
	IsPrimary bool             `json:"is_primary"`
	Source    string           `json:"source"` // e.g. "password", "social:github", "sso", "scim", "admin", "backfill"
	CreatedAt time.Time        `json:"created_at"`
	UpdatedAt time.Time        `json:"updated_at"`
	DeletedAt *time.Time       `json:"deleted_at,omitempty"`
}

// NormalizeEmail lowercases and trims an email address so lookups and
// uniqueness checks are case-insensitive and whitespace-insensitive.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// NewPrimaryEmail builds the primary UserEmail row mirroring a user's current
// Email/EmailVerified, for use with Store.CreateUserWithPrimaryEmail. source
// records where the address came from (e.g. "password", "sso", "scim").
func NewPrimaryEmail(u *User, source string) *UserEmail {
	return &UserEmail{
		ID:        id.NewUserEmailID(),
		UserID:    u.ID,
		AppID:     u.AppID,
		EnvID:     u.EnvID,
		Email:     NormalizeEmail(u.Email),
		Verified:  u.EmailVerified,
		IsPrimary: true,
		Source:    source,
	}
}

// CanonicalEmail reduces an address to the inbox it delivers to, so aliases
// of one inbox compare equal. On top of NormalizeEmail it drops a "+tag" from
// the local part (plus addressing, honoured by Gmail, Outlook, iCloud,
// Fastmail, Proton and most hosts) and, for Gmail, the dots Gmail ignores and
// the googlemail.com spelling of the domain. Dots elsewhere are kept: other
// hosts treat "j.ames" and "james" as different mailboxes.
//
// It is for detecting duplicates only. Mail still goes to the address as the
// person typed it.
func CanonicalEmail(email string) string {
	norm := NormalizeEmail(email)
	at := strings.LastIndexByte(norm, '@')
	if at <= 0 || at == len(norm)-1 {
		return norm
	}
	local, domain := norm[:at], norm[at+1:]
	if plus := strings.IndexByte(local, '+'); plus > 0 {
		local = local[:plus]
	}
	if domain == "googlemail.com" {
		domain = "gmail.com"
	}
	if domain == "gmail.com" {
		if stripped := strings.ReplaceAll(local, ".", ""); stripped != "" {
			local = stripped
		}
	}
	return local + "@" + domain
}
