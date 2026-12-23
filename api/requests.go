package api

import (
	"time"

	"github.com/xraph/authsome/environment"
)

// ---------------------------------------------------------------------------
// Auth requests
// ---------------------------------------------------------------------------

// SignUpRequest binds the body for POST /signup.
type SignUpRequest struct {
	AppID        string            `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	Email        string            `json:"email" description:"User email address"`
	Password     string            `json:"password" description:"User password"`
	FirstName    string            `json:"first_name,omitempty" description:"First/given name"`
	LastName     string            `json:"last_name,omitempty" description:"Last/family name"`
	Username     string            `json:"username,omitempty" description:"Unique username"`
	Metadata     map[string]string `json:"metadata,omitempty" description:"Custom signup form field values"`
	CaptchaToken string            `json:"captcha_token,omitempty" description:"Cloudflare Turnstile / hCaptcha challenge token; required when the app has captcha enabled (auth.captcha_required setting). Can also be sent via X-Captcha-Token header."`
}

// SignInRequest binds the body for POST /signin.
type SignInRequest struct {
	AppID        string `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	Email        string `json:"email,omitempty" description:"User email address"`
	Username     string `json:"username,omitempty" description:"Username (alternative to email)"`
	Password     string `json:"password" description:"User password"`
	CaptchaToken string `json:"captcha_token,omitempty" description:"Cloudflare Turnstile / hCaptcha challenge token; required when the app has captcha enabled (auth.captcha_required setting). Can also be sent via X-Captcha-Token header."`
}

// SignOutRequest is an empty request for POST /signout (session from context).
type SignOutRequest struct{}

// RefreshRequest binds the body for POST /refresh. The token is optional at the
// binding layer: a request with a valid session cookie can refresh without one
// (the handler falls back to the cookie). Absence of both is rejected there.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token,omitempty" description:"Refresh token to exchange for new tokens (optional when a valid session cookie is present)"`
}

// ---------------------------------------------------------------------------
// Password management requests
// ---------------------------------------------------------------------------

// ForgotPasswordRequest binds the body for POST /forgot-password.
type ForgotPasswordRequest struct {
	AppID string `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	Email string `json:"email" description:"Email address of the account"`
}

// ResetPasswordRequest binds the body for POST /reset-password.
type ResetPasswordRequest struct {
	Token       string `json:"token" description:"Password reset token"`
	NewPassword string `json:"new_password" description:"New password"`
}

// ChangePasswordRequest binds the body for POST /change-password.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password" description:"Current password"`
	NewPassword     string `json:"new_password" description:"New password"`
}

// VerifyEmailRequest binds the body for POST /verify-email.
//
// Two modes are supported:
//   - Code: the 6-digit OTP emailed to the user. Verifies the email of the
//     authenticated session user (the account just created at signup).
//   - Token: a long verification token (link-based flows, e.g. magic link).
type VerifyEmailRequest struct {
	Code  string `json:"code,omitempty" description:"6-digit OTP code (verifies the authenticated user's email)"`
	Token string `json:"token,omitempty" description:"Email verification token (link-based flows)"`
	// Email scopes an OTP code to a specific user when the request is not
	// authenticated (e.g. cross-origin signup where the session cookie is not
	// carried). The code is still verified against that user's active
	// verification with per-user attempt limiting, so it is not brute-forceable.
	// Enables auto-login: on success a fresh session is issued and returned.
	Email string `json:"email,omitempty" description:"Email to scope the OTP code to when unauthenticated (enables auto-login)"`
	AppID string `json:"app_id,omitempty" description:"App ID (optional; resolved from publishable key when omitted)"`
}

// ResendVerificationRequest binds the body for POST /verify-email/resend.
//
// The endpoint always returns 200 — caller cannot tell whether the email
// is registered or already verified — so this struct deliberately has no
// hard-required fields. An empty body is accepted (and silently no-ops).
type ResendVerificationRequest struct {
	AppID string `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	Email string `json:"email" description:"Email address of the account requesting a fresh verification token"`
}

// ---------------------------------------------------------------------------
// User requests
// ---------------------------------------------------------------------------

// GetMeRequest is an empty request for GET /me (user from context).
type GetMeRequest struct{}

// UpdateMeRequest binds the body for PATCH /me.
type UpdateMeRequest struct {
	FirstName *string `json:"first_name,omitempty" description:"First/given name"`
	LastName  *string `json:"last_name,omitempty" description:"Last/family name"`
	Image     *string `json:"image,omitempty" description:"Profile image URL"`
	Username  *string `json:"username,omitempty" description:"Unique username"`
}

// SwitchOrgRequest binds the body for POST /me/switch-org. An empty
// org_id clears the active organization on the session (legitimate
// "leave org" flow without logging out).
type SwitchOrgRequest struct {
	OrgID string `json:"org_id" description:"Organization ID to activate; empty to clear"`
}

// SwitchOrgResponse is the body returned by POST /me/switch-org.
//
// SessionToken and ExpiresAt are set only on an app that issues JWT access
// tokens. A JWT names its org in the org_id claim, so the switch mints a new
// one and the caller should use it from here on. An opaque token is left as it
// is, because the org is read off the session row, and both fields are omitted.
type SwitchOrgResponse struct {
	SessionID    string `json:"session_id"`
	OrgID        string `json:"org_id,omitempty"`
	SessionToken string `json:"session_token,omitempty" description:"New access token carrying the new org_id; set only for JWT apps"`
	ExpiresAt    string `json:"expires_at,omitempty" description:"Expiration time of session_token"`
}

// ---------------------------------------------------------------------------
// Session requests
// ---------------------------------------------------------------------------

// ListSessionsRequest binds the paging query params for GET /sessions (user from context).
type ListSessionsRequest struct {
	Limit  int    `query:"limit" description:"Page size (default 50, max 200)" optional:"true"`
	Cursor string `query:"cursor" description:"Cursor from the previous page's next_cursor" optional:"true"`
}

// RevokeOtherSessionsRequest binds DELETE /sessions, which takes no input.
type RevokeOtherSessionsRequest struct{}

// RevokeSessionRequest binds the path for DELETE /sessions/:sessionId.
type RevokeSessionRequest struct {
	SessionID string `path:"sessionId" description:"Session identifier"`
}

// ---------------------------------------------------------------------------
// Device requests
// ---------------------------------------------------------------------------

// ListDevicesRequest is an empty request for GET /devices (user from context).
type ListDevicesRequest struct{}

// GetDeviceRequest binds the path for GET /devices/:deviceId.
type GetDeviceRequest struct {
	DeviceID string `path:"deviceId" description:"Device identifier"`
}

// DeleteDeviceRequest binds the path for DELETE /devices/:deviceId.
type DeleteDeviceRequest struct {
	DeviceID string `path:"deviceId" description:"Device identifier"`
}

// TrustDeviceRequest binds the path for PATCH /devices/:deviceId/trust.
type TrustDeviceRequest struct {
	DeviceID string `path:"deviceId" description:"Device identifier"`
}

// ---------------------------------------------------------------------------
// Response types
// ---------------------------------------------------------------------------

// AuthResponse is the standard response for signup/signin.
type AuthResponse struct {
	User         any    `json:"user" description:"User object"`
	SessionToken string `json:"session_token" description:"JWT session token"`
	RefreshToken string `json:"refresh_token" description:"Refresh token"`
	ExpiresAt    string `json:"expires_at" description:"Token expiration time"`
}

// TokenResponse is the response for token refresh.
type TokenResponse struct {
	SessionToken string `json:"session_token" description:"New session token"`
	RefreshToken string `json:"refresh_token" description:"New refresh token"`
	ExpiresAt    string `json:"expires_at" description:"Token expiration time"`
}

// StatusResponse is a generic status response.
type StatusResponse struct {
	Status string `json:"status" description:"Operation status"`
}

// SessionListResponse wraps a list of sessions.
type SessionListResponse struct {
	Sessions any `json:"sessions" description:"List of sessions"`
	// NextCursor is set when more remain; pass it as cursor to continue.
	NextCursor string `json:"next_cursor,omitempty" description:"Cursor for the next page, absent on the last"`
}

// DeviceListResponse wraps a list of devices.
type DeviceListResponse struct {
	Devices any `json:"devices" description:"List of devices"`
}

// ---------------------------------------------------------------------------
// Webhook requests
// ---------------------------------------------------------------------------

// CreateWebhookRequest binds the body for POST /webhooks.
type CreateWebhookRequest struct {
	AppID  string   `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	URL    string   `json:"url" description:"Webhook endpoint URL"`
	Events []string `json:"events" description:"Event types to subscribe to"`
}

// CreateWebhookResponse is the answer to POST /webhooks: the webhook and
// its signing secret, shown this once and never again. Store it with the
// receiver; a lost secret is replaced through the rotate-secret route.
type CreateWebhookResponse struct {
	Webhook any    `json:"webhook" description:"The created webhook"`
	Secret  string `json:"secret" description:"Signing secret, shown only in this response"`
}

// RotateWebhookSecretRequest binds the path for POST /webhooks/:webhookId/rotate-secret.
type RotateWebhookSecretRequest struct {
	WebhookID string `path:"webhookId" description:"Webhook identifier"`
}

// RotateWebhookSecretResponse carries the new signing secret, shown once.
// Deliveries are signed with it from this moment; the old secret stops
// verifying at once.
type RotateWebhookSecretResponse struct {
	Secret string `json:"secret" description:"New signing secret, shown only in this response"`
}

// ListWebhooksRequest binds query params for GET /webhooks.
type ListWebhooksRequest struct {
	AppID string `query:"app_id" description:"Application ID"`
}

// GetWebhookRequest binds the path for GET /webhooks/:webhookId.
type GetWebhookRequest struct {
	WebhookID string `path:"webhookId" description:"Webhook identifier"`
}

// UpdateWebhookRequest binds path + body for PATCH /webhooks/:webhookId.
type UpdateWebhookRequest struct {
	WebhookID string   `path:"webhookId" description:"Webhook identifier"`
	URL       *string  `json:"url,omitempty" description:"Webhook endpoint URL"`
	Events    []string `json:"events,omitempty" description:"Event types to subscribe to"`
	Active    *bool    `json:"active,omitempty" description:"Whether the webhook is active"`
}

// DeleteWebhookRequest binds the path for DELETE /webhooks/:webhookId.
type DeleteWebhookRequest struct {
	WebhookID string `path:"webhookId" description:"Webhook identifier"`
}

// WebhookListResponse wraps a list of webhooks.
type WebhookListResponse struct {
	Webhooks any `json:"webhooks" description:"List of webhooks"`
}

// HealthResponse is the response for the health check endpoint.
type HealthResponse struct {
	Status string `json:"status" description:"Service health status"`
	Error  string `json:"error,omitempty" description:"Error details if unhealthy"`
}

// The three endpoints below answer with JSON whose shape is decided at runtime,
// so there is no struct to describe them with. A named map type closes that
// gap. It marshals exactly as the bare map does, and unlike an anonymous
// map[string]any it gives the OpenAPI generator a name to put on the component,
// which is what the SDK generators turn into a type you can hold.

// Manifest is the discovery document served at the API root: version, base
// path, endpoint list, and the platform app identifiers when there is a
// platform app to report.
type Manifest map[string]any

// OpenAPIDocument is the OpenAPI spec this API serves for itself.
type OpenAPIDocument map[string]any

// UserDataExport is everything held about one user, assembled at export time.
// The keys follow whatever the engine has stored, so they are not fixed here.
type UserDataExport map[string]any

// ---------------------------------------------------------------------------
// RBAC requests
// ---------------------------------------------------------------------------

// CreateRoleRequest binds the body for POST /roles.
type CreateRoleRequest struct {
	AppID       string `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	Name        string `json:"name" description:"Role name"`
	Slug        string `json:"slug" description:"URL-safe role slug"`
	Description string `json:"description,omitempty" description:"Role description"`
	ParentID    string `json:"parent_id,omitempty" description:"Must be omitted; creating a role with a parent is refused with 400"`
}

// ListRolesRequest binds query params for GET /roles.
type ListRolesRequest struct {
	AppID string `query:"app_id" description:"Application ID"`
}

// GetRoleRequest binds the path for GET /roles/:roleId.
type GetRoleRequest struct {
	RoleID string `path:"roleId" description:"Role identifier"`
}

// UpdateRoleRequest binds path + body for PATCH /roles/:roleId.
type UpdateRoleRequest struct {
	RoleID      string  `path:"roleId" description:"Role identifier"`
	Name        *string `json:"name,omitempty" description:"Role name"`
	Description *string `json:"description,omitempty" description:"Role description"`
	ParentID    *string `json:"parent_id,omitempty" description:"Must be omitted or equal the role's current parent; re-parenting is refused with 400"`
}

// DeleteRoleRequest binds the path for DELETE /roles/:roleId.
type DeleteRoleRequest struct {
	RoleID string `path:"roleId" description:"Role identifier"`
}

// AddPermissionRequest binds path + body for POST /roles/:roleId/permissions.
type AddPermissionRequest struct {
	RoleID   string `path:"roleId" description:"Role identifier"`
	Action   string `json:"action" description:"Permission action (e.g. read, write, delete, admin)"`
	Resource string `json:"resource" description:"Permission resource (e.g. user, org, document)"`
}

// RemovePermissionRequest binds the path for DELETE /roles/:roleId/permissions/:permissionId.
type RemovePermissionRequest struct {
	RoleID       string `path:"roleId" description:"Role identifier"`
	PermissionID string `path:"permissionId" description:"Permission identifier"`
}

// ListRolePermissionsRequest binds the path for GET /roles/:roleId/permissions.
type ListRolePermissionsRequest struct {
	RoleID string `path:"roleId" description:"Role identifier"`
}

// AssignRoleRequest binds path + body for POST /roles/:roleId/assign.
type AssignRoleRequest struct {
	RoleID string `path:"roleId" description:"Role identifier"`
	UserID string `json:"user_id" description:"User identifier"`
	OrgID  string `json:"org_id,omitempty" description:"Optional organization scope"`
}

// UnassignRoleRequest binds path + body for POST /roles/:roleId/unassign.
type UnassignRoleRequest struct {
	RoleID string `path:"roleId" description:"Role identifier"`
	UserID string `json:"user_id" description:"User identifier"`
}

// ListUserRolesRequest binds path + query for GET /users/:userId/roles.
// AppID is optional — when set the listing scopes to that app instead of
// the engine's platform app. Cross-app admin clients (e.g. TwinOS studio,
// where roles live in per-workspace apps but the calling API key
// authenticates against the platform app) MUST pass app_id; without it
// the engine queries the wrong tenant and returns an empty list.
type ListUserRolesRequest struct {
	UserID string `path:"userId" description:"User identifier"`
	AppID  string `query:"app_id" description:"Optional app scope; defaults to the platform app" optional:"true"`
}

// RoleListResponse wraps a list of roles.
type RoleListResponse struct {
	Roles any `json:"roles" description:"List of roles"`
}

// PermissionListResponse wraps a list of permissions.
type PermissionListResponse struct {
	Permissions any `json:"permissions" description:"List of permissions"`
}

// UserRoleListResponse wraps a list of roles for a user.
type UserRoleListResponse struct {
	Roles any `json:"roles" description:"List of roles assigned to the user"`
}

// ForgotPasswordResponse is returned for forgot password requests.
// Intentionally sparse to avoid email enumeration.
type ForgotPasswordResponse struct {
	Status string `json:"status" description:"Always 'ok' regardless of email existence"`
}

// ---------------------------------------------------------------------------
// Admin requests
// ---------------------------------------------------------------------------

// AdminListUsersRequest binds query params for GET /admin/users.
type AdminListUsersRequest struct {
	AppID  string `query:"app_id" description:"Application ID"`
	Email  string `query:"email" description:"Filter by email (partial match)" optional:"true"`
	Cursor string `query:"cursor" description:"Pagination cursor" optional:"true"`
	Limit  int    `query:"limit" description:"Maximum number of results (default 20, max 100)" default:"20" optional:"true"`
}

// AdminGetUserRequest binds the path for GET /admin/users/:userId.
type AdminGetUserRequest struct {
	UserID string `path:"userId" description:"User identifier"`
}

// AdminBanUserRequest binds path + body for POST /admin/users/:userId/ban.
type AdminBanUserRequest struct {
	UserID    string  `path:"userId" description:"User identifier"`
	Reason    string  `json:"reason,omitempty" description:"Ban reason"`
	ExpiresAt *string `json:"expires_at,omitempty" description:"Ban expiration (RFC3339, omit for permanent)"`
}

// AdminUnbanUserRequest binds the path for POST /admin/users/:userId/unban.
type AdminUnbanUserRequest struct {
	UserID string `path:"userId" description:"User identifier"`
}

// AdminUnlockUserRequest binds the path for POST /admin/users/:userId/unlock.
type AdminUnlockUserRequest struct {
	UserID string `path:"userId" description:"User identifier"`
}

// AdminDeleteUserRequest binds the path for DELETE /admin/users/:userId.
type AdminDeleteUserRequest struct {
	UserID string `path:"userId" description:"User identifier"`
}

// AdminUpdateUserRequest binds path + body for PATCH /admin/users/:userId.
type AdminUpdateUserRequest struct {
	UserID        string  `path:"userId" description:"User identifier"`
	FirstName     *string `json:"first_name,omitempty" description:"First/given name"`
	LastName      *string `json:"last_name,omitempty" description:"Last/family name"`
	Username      *string `json:"username,omitempty" description:"Unique username"`
	EmailVerified *bool   `json:"email_verified,omitempty" description:"Email verification status"`
}

// AdminCreateUserRequest binds the body for POST /admin/users/create.
type AdminCreateUserRequest struct {
	AppID     string `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	Email     string `json:"email" description:"User email address"`
	Password  string `json:"password" description:"User password"`
	FirstName string `json:"first_name,omitempty" description:"First/given name"`
	LastName  string `json:"last_name,omitempty" description:"Last/family name"`
	Username  string `json:"username,omitempty" description:"Unique username"`
}

// AdminCopyUserRequest binds the body for POST /admin/users/copy.
// Provisions a duplicate of source_user_id under target_app_id while
// reusing the source user's stored password hash so the copy can
// authenticate with the original password. Used by TwinOS studio's
// "Add existing user" flow to lift an end-user from one workspace's
// Authsome App into another's.
type AdminCopyUserRequest struct {
	SourceUserID string `json:"source_user_id" description:"User to duplicate"`
	TargetAppID  string `json:"target_app_id" description:"Authsome App that will hold the duplicate"`
	EnvID        string `json:"env_id,omitempty" description:"Optional target environment; falls back to the App's default environment"`
}

// AdminCreateAppRequest binds the body for POST /admin/apps. Used
// by platform-admin clients (e.g. TwinOS studio) to spin up a fresh
// App per tenant. Slug must be globally unique within the Authsome
// instance — caller is responsible for adding a tenant-derived
// suffix to avoid collisions.
type AdminCreateAppRequest struct {
	Name string `json:"name" description:"Human-readable app name"`
	Slug string `json:"slug" description:"URL-safe app slug (globally unique)"`
	Logo string `json:"logo,omitempty" description:"App logo URL"`
}

// AdminAppResponse is the create response for POST /admin/apps.
// Includes the generated PublishableKey so the caller can hand it
// to the frontend without a follow-up read.
type AdminAppResponse struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Slug           string `json:"slug"`
	Logo           string `json:"logo,omitempty"`
	PublishableKey string `json:"publishable_key,omitempty"`
	IsPlatform     bool   `json:"is_platform"`
}

// AdminDeleteAppRequest binds the path for DELETE /admin/apps/:appId.
type AdminDeleteAppRequest struct {
	AppID string `path:"appId" description:"Application identifier to delete"`
}

// AdminStatsRequest is an empty request for GET /admin/stats.
type AdminStatsRequest struct {
	AppID string `query:"app_id" description:"Application ID"`
}

// ---------------------------------------------------------------------------
// Admin response types
// ---------------------------------------------------------------------------

// AdminUserListResponse wraps a paginated list of users.
type AdminUserListResponse struct {
	Users      any    `json:"users" description:"List of users"`
	NextCursor string `json:"next_cursor,omitempty" description:"Pagination cursor for next page"`
	Total      int    `json:"total" description:"Total number of matching users"`
}

// AdminStatsResponse returns basic analytics for an app.
type AdminStatsResponse struct {
	TotalUsers int `json:"total_users" description:"Total number of users"`
}

// AdminImpersonateRequest binds the path for POST /admin/impersonate/:userId.
type AdminImpersonateRequest struct {
	UserID string `path:"userId" description:"User identifier to impersonate"`
}

// AdminStopImpersonationRequest is an empty request for POST /admin/impersonate/stop.
type AdminStopImpersonationRequest struct{}

// AdminGrantPlatformOwnerRequest binds the body for POST /admin/platform/owners.
// Either user_id or email must be provided.
type AdminGrantPlatformOwnerRequest struct {
	UserID string `json:"user_id,omitempty" description:"User identifier (mutually exclusive with email)"`
	Email  string `json:"email,omitempty" description:"User email address (mutually exclusive with user_id)"`
}

// AdminRevokePlatformOwnerRequest binds the path for DELETE /admin/platform/owners/:userID.
type AdminRevokePlatformOwnerRequest struct {
	UserID string `path:"userID" description:"User identifier to revoke platform-owner role from"`
}

// AdminPlatformOwnerResponse is returned by grant/revoke platform owner endpoints.
type AdminPlatformOwnerResponse struct {
	UserID string `json:"user_id"`
	RoleID string `json:"role_id"`
	Status string `json:"status"`
}

// ---------------------------------------------------------------------------
// GDPR / Account deletion requests
// ---------------------------------------------------------------------------

// DeleteAccountRequest is an empty request for DELETE /me (user from context).
type DeleteAccountRequest struct{}

// ExportDataRequest is an empty request for GET /me/export (user from context).
type ExportDataRequest struct{}

// ---------------------------------------------------------------------------
// Environment requests
// ---------------------------------------------------------------------------

// CreateEnvironmentRequest binds the body for POST /environments.
type CreateEnvironmentRequest struct {
	AppID       string                `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	Name        string                `json:"name" description:"Environment name"`
	Slug        string                `json:"slug" description:"URL-safe environment slug"`
	Type        string                `json:"type" description:"Environment type (development, staging, production)"`
	Color       string                `json:"color,omitempty" description:"UI badge color (hex, defaults to type color)"`
	Description string                `json:"description,omitempty" description:"Environment description"`
	Settings    *environment.Settings `json:"settings,omitempty" description:"Per-environment settings overrides"`
}

// ListEnvironmentsRequest binds query params for GET /environments.
type ListEnvironmentsRequest struct {
	AppID string `query:"app_id" description:"Application ID"`
}

// GetEnvironmentRequest binds the path for GET /environments/:envId.
type GetEnvironmentRequest struct {
	EnvID string `path:"envId" description:"Environment identifier"`
}

// UpdateEnvironmentRequest binds path + body for PATCH /environments/:envId.
type UpdateEnvironmentRequest struct {
	EnvID       string  `path:"envId" description:"Environment identifier"`
	Name        *string `json:"name,omitempty" description:"Environment name"`
	Description *string `json:"description,omitempty" description:"Environment description"`
	Color       *string `json:"color,omitempty" description:"UI badge color (hex)"`
}

// DeleteEnvironmentRequest binds the path for DELETE /environments/:envId.
type DeleteEnvironmentRequest struct {
	EnvID string `path:"envId" description:"Environment identifier"`
}

// CloneEnvironmentRequest binds path + body for POST /environments/:envId/clone.
type CloneEnvironmentRequest struct {
	EnvID              string                `path:"envId" description:"Source environment identifier"`
	Name               string                `json:"name" description:"Name for the cloned environment"`
	Slug               string                `json:"slug" description:"URL-safe slug for the cloned environment"`
	Type               string                `json:"type" description:"Environment type (development, staging, production)"`
	Description        string                `json:"description,omitempty" description:"Description for the cloned environment"`
	Settings           *environment.Settings `json:"settings,omitempty" description:"Settings overrides for the cloned environment"`
	WebhookURLOverride string                `json:"webhook_url_override,omitempty" description:"Override URL for cloned webhooks"`
}

// GetEnvironmentSettingsRequest binds the path for GET /environments/:envId/settings.
type GetEnvironmentSettingsRequest struct {
	EnvID string `path:"envId" description:"Environment identifier"`
}

// SetDefaultEnvironmentRequest binds the path for POST /environments/:envId/set-default.
type SetDefaultEnvironmentRequest struct {
	EnvID string `path:"envId" description:"Environment identifier"`
}

// UpdateEnvironmentSettingsRequest binds path + body for PATCH /environments/:envId/settings.
type UpdateEnvironmentSettingsRequest struct {
	EnvID string `path:"envId" description:"Environment identifier"`
	environment.Settings
}

// EnvironmentListResponse wraps a list of environments.
type EnvironmentListResponse struct {
	Environments any `json:"environments" description:"List of environments"`
	Total        int `json:"total" description:"Total number of environments"`
}

// EnvironmentSettingsResponse returns resolved settings with breakdown.
type EnvironmentSettingsResponse struct {
	Settings     *environment.Settings `json:"settings" description:"Resolved effective settings"`
	TypeDefaults *environment.Settings `json:"type_defaults" description:"Default settings for the environment type"`
	Overrides    *environment.Settings `json:"overrides" description:"Per-environment overrides (nil fields inherit type defaults)"`
}

// CloneEnvironmentResponse wraps the result of a clone operation.
type CloneEnvironmentResponse struct {
	Environment       any               `json:"environment" description:"Newly created environment"`
	RolesCloned       int               `json:"roles_cloned" description:"Number of roles cloned"`
	PermissionsCloned int               `json:"permissions_cloned" description:"Number of permissions cloned"`
	WebhooksCloned    int               `json:"webhooks_cloned" description:"Number of webhooks cloned"`
	RoleIDMap         map[string]string `json:"role_id_map" description:"Mapping of old role IDs to new role IDs"`
}

// ---------------------------------------------------------------------------
// App session config requests
// ---------------------------------------------------------------------------

// GetAppSessionConfigRequest binds the path for GET /admin/apps/:appId/session-config.
type GetAppSessionConfigRequest struct {
	AppID string `path:"appId" description:"Application identifier"`
}

// SetAppSessionConfigRequest binds the path and body for PUT /admin/apps/:appId/session-config.
type SetAppSessionConfigRequest struct {
	AppID                   string `path:"appId" description:"Application identifier"`
	TokenTTLSeconds         *int   `json:"token_ttl_seconds,omitempty" description:"Token TTL in seconds (nil = inherit)"`
	RefreshTokenTTLSeconds  *int   `json:"refresh_token_ttl_seconds,omitempty" description:"Refresh token TTL in seconds (nil = inherit)"`
	TokenExchangeTTLSeconds *int   `json:"token_exchange_ttl_seconds,omitempty" description:"RFC 8693 token exchange TTL in seconds (nil = inherit)"`
	MaxActiveSessions       *int   `json:"max_active_sessions,omitempty" description:"Maximum active sessions per user (nil = inherit)"`
	RotateRefreshToken      *bool  `json:"rotate_refresh_token,omitempty" description:"Rotate refresh token on use (nil = inherit)"`
	BindToIP                *bool  `json:"bind_to_ip,omitempty" description:"Bind sessions to IP address (nil = inherit)"`
	BindToDevice            *bool  `json:"bind_to_device,omitempty" description:"Bind sessions to device (nil = inherit)"`
	TokenFormat             string `json:"token_format,omitempty" description:"Token format: opaque or jwt (empty = inherit)"`
}

// DeleteAppSessionConfigRequest binds the path for DELETE /admin/apps/:appId/session-config.
type DeleteAppSessionConfigRequest struct {
	AppID string `path:"appId" description:"Application identifier"`
}

// ---------------------------------------------------------------------------
// App client config requests
// ---------------------------------------------------------------------------

// GetAppClientConfigRequest binds the path for GET /admin/apps/:appId/client-config.
type GetAppClientConfigRequest struct {
	AppID string `path:"appId" description:"Application identifier"`
}

// SetAppClientConfigRequest binds the path + body for PUT /admin/apps/:appId/client-config.
type SetAppClientConfigRequest struct {
	AppID                    string   `path:"appId" description:"Application identifier"`
	SignupEnabled            *bool    `json:"signup_enabled,omitempty" description:"Enable new user signup (nil = enabled by default)"`
	PasswordEnabled          *bool    `json:"password_enabled,omitempty" description:"Enable password auth (nil = inherit)"`
	PasskeyEnabled           *bool    `json:"passkey_enabled,omitempty" description:"Enable passkey auth (nil = inherit)"`
	MagicLinkEnabled         *bool    `json:"magic_link_enabled,omitempty" description:"Enable magic link auth (nil = inherit)"`
	MFAEnabled               *bool    `json:"mfa_enabled,omitempty" description:"Enable MFA (nil = inherit)"`
	MFARequired              *bool    `json:"mfa_required,omitempty" description:"Require MFA on every sign-in (nil = false)"`
	SSOEnabled               *bool    `json:"sso_enabled,omitempty" description:"Enable SSO (nil = inherit)"`
	SocialEnabled            *bool    `json:"social_enabled,omitempty" description:"Enable social auth (nil = inherit)"`
	WaitlistEnabled          *bool    `json:"waitlist_enabled,omitempty" description:"Enable waitlist (nil = inherit)"`
	RequireEmailVerification *bool    `json:"require_email_verification,omitempty" description:"Block sign-in until email is verified (nil = inherit)"`
	SocialProviders          []string `json:"social_providers,omitempty" description:"Allowed social providers"`
	MFAMethods               []string `json:"mfa_methods,omitempty" description:"Allowed MFA methods"`
	AppName                  *string  `json:"app_name,omitempty" description:"Branding app name override"`
	LogoURL                  *string  `json:"logo_url,omitempty" description:"Branding logo URL override"`
}

// DeleteAppClientConfigRequest binds the path for DELETE /admin/apps/:appId/client-config.
type DeleteAppClientConfigRequest struct {
	AppID string `path:"appId" description:"Application identifier"`
}

// ---------------------------------------------------------------------------
// Public client config requests
// ---------------------------------------------------------------------------

// GetClientConfigRequest binds query params for GET /client-config.
type GetClientConfigRequest struct {
	Key string `query:"key" optional:"true" description:"Publishable key to resolve the app"`
}

// ---------------------------------------------------------------------------
// Token introspection (RFC 7662)
// ---------------------------------------------------------------------------

// IntrospectRequest binds the body for POST /v1/introspect.
type IntrospectRequest struct {
	Token string `json:"token" description:"Token to introspect (JWT or opaque session token)"`
}

// IntrospectResponse is the token introspection result.
// When the token is invalid or expired, Active is false and all other fields
// are empty. When valid, it contains the resolved identity claims.
type IntrospectResponse struct {
	Active    bool            `json:"active" description:"Whether the token is valid and active"`
	UserID    string          `json:"user_id,omitempty" description:"Authenticated user ID"`
	AppID     string          `json:"app_id,omitempty" description:"Application ID"`
	OrgID     string          `json:"org_id,omitempty" description:"Organization ID"`
	EnvID     string          `json:"env_id,omitempty" description:"Environment ID"`
	SessionID string          `json:"session_id,omitempty" description:"Session ID"`
	ExpiresAt string          `json:"expires_at,omitempty" description:"Token expiration time (RFC 3339)"`
	Audience  []string        `json:"aud,omitempty" description:"Resource identifiers this token is valid for (RFC 8707)"`
	Scope     string          `json:"scope,omitempty" description:"Space-separated scopes the token was issued with"`
	ClientID  string          `json:"client_id,omitempty" description:"OAuth2 client the token was issued to, absent for a user's own sign-in"`
	User      *IntrospectUser `json:"user,omitempty" description:"Resolved user details (callers with manage on app only)"`

	// Confirmation carries the RFC 7800 cnf claim for a DPoP-bound token
	// (RFC 9449 section 7.3). A resource server that validates tokens by
	// introspection has no other way to learn the token is bound, so
	// omitting this leaves it accepting a stolen token as an ordinary
	// bearer token. Absent means unbound.
	Confirmation *IntrospectConfirmation `json:"cnf,omitempty" description:"Proof-of-possession confirmation for a DPoP-bound token"`

	// PrincipalKind and Delegated tell a resource server who really holds
	// the token. An agent token carries its delegating user's ID in user_id,
	// so without these the agent reads as that user.
	PrincipalKind string `json:"principal_kind,omitempty" description:"Kind of caller holding the token: user, agent, workload or service_account"`
	Delegated     bool   `json:"delegated,omitempty" description:"True when the token acts for user_id without being that user's own sign-in (an agent, or a token-exchange session)"`
}

// IntrospectConfirmation is the RFC 7800 cnf claim. Only the jkt member is
// used, holding the RFC 7638 thumbprint of the key the token is bound to.
type IntrospectConfirmation struct {
	JKT string `json:"jkt" description:"RFC 7638 thumbprint of the confirmation key"`
}

// IntrospectUser holds basic user details returned by introspection.
type IntrospectUser struct {
	ID        string `json:"id" description:"User ID"`
	Email     string `json:"email" description:"User email"`
	FirstName string `json:"first_name,omitempty" description:"First name"`
	LastName  string `json:"last_name,omitempty" description:"Last name"`
	Username  string `json:"username,omitempty" description:"Username"`
}

// ---------------------------------------------------------------------------
// Service Account admin requests
// ---------------------------------------------------------------------------

// AdminCreateServiceAccountRequest binds the body for POST /admin/service-accounts.
type AdminCreateServiceAccountRequest struct {
	AppID       string   `json:"app_id,omitempty" description:"Application ID (optional, uses default)"`
	Name        string   `json:"name" description:"Service account name (unique per app)"`
	Description string   `json:"description,omitempty" description:"Human-readable description"`
	Scopes      []string `json:"scopes,omitempty" description:"Default scopes for API keys minted for this service account"`
}

// AdminListServiceAccountsRequest binds query params for GET /admin/service-accounts.
type AdminListServiceAccountsRequest struct {
	AppID  string `query:"app_id" description:"Application ID"`
	Limit  int    `query:"limit,omitempty" description:"Maximum number of results (default 20, max 100)"`
	Cursor string `query:"cursor,omitempty" description:"Pagination cursor"`
}

// AdminGetServiceAccountRequest binds the path for GET /admin/service-accounts/:serviceAccountId.
type AdminGetServiceAccountRequest struct {
	ServiceAccountID string `path:"serviceAccountId" description:"Service account ID"`
}

// AdminDeleteServiceAccountRequest binds the path for DELETE /admin/service-accounts/:serviceAccountId.
type AdminDeleteServiceAccountRequest struct {
	ServiceAccountID string `path:"serviceAccountId" description:"Service account ID"`
}

// AdminCreateServiceAccountAPIKeyRequest binds path + body for
// POST /admin/service-accounts/:serviceAccountId/api-keys.
type AdminCreateServiceAccountAPIKeyRequest struct {
	ServiceAccountID string   `path:"serviceAccountId" description:"Service account ID"`
	Name             string   `json:"name" description:"API key name"`
	Scopes           []string `json:"scopes,omitempty" description:"Scopes for this key"`
	ExpiresAt        *string  `json:"expires_at,omitempty" description:"Optional expiration time (RFC 3339)"`
}

// ---------------------------------------------------------------------------
// Delegation / token exchange requests
// ---------------------------------------------------------------------------

// TokenExchangeRequest binds the body for POST /token/exchange, an RFC 8693
// shaped grant_type=token-exchange call scoped to this engine's own
// delegation grants. The caller's own credential (resolved from the request's
// auth, not carried in the body) is the RFC's subject_token; Subject here is
// the RFC's requested actor target.
type TokenExchangeRequest struct {
	Subject string   `json:"subject" description:"User ID the exchanged session should act on behalf of"`
	Scopes  []string `json:"scopes,omitempty" description:"Scopes requested for the exchanged session; each must fall inside the delegation grant and the caller's own scopes, or the exchange is refused"`
}

// TokenExchangeResponse is the RFC 8693 (section 2.2.1) shaped response for
// a successful exchange.
type TokenExchangeResponse struct {
	AccessToken     string   `json:"access_token" description:"The exchanged session token"`
	IssuedTokenType string   `json:"issued_token_type" description:"RFC 8693 token type URN"`
	TokenType       string   `json:"token_type" description:"Always \"Bearer\""`
	ExpiresIn       int64    `json:"expires_in" description:"Seconds until the exchanged token expires"`
	Scopes          []string `json:"scopes,omitempty" description:"Scopes granted on the exchanged session"`
	Subject         string   `json:"subject" description:"The principal this session acts for"`
	Actor           string   `json:"actor" description:"The principal exercising the delegation"`
}

// DelegationResponse is the wire shape of one delegation grant.
type DelegationResponse struct {
	ID        string   `json:"id"`
	Actor     string   `json:"actor" description:"kind:id of the principal that may act"`
	Subject   string   `json:"subject" description:"kind:id of the principal being acted for"`
	GrantKind string   `json:"grant_kind"`
	Scopes    []string `json:"scopes,omitempty"`
	GrantedBy string   `json:"granted_by" description:"kind:id of who consented to this grant"`
	ExpiresAt string   `json:"expires_at,omitempty" description:"RFC 3339; absent means no expiry"`
	CreatedAt string   `json:"created_at"`
}

// DelegationListResponse wraps a list of delegation grants.
type DelegationListResponse struct {
	Delegations []DelegationResponse `json:"delegations"`
}

// ---------------------------------------------------------------------------
// Ephemeral child principals
// ---------------------------------------------------------------------------

// MintChildRequest binds the path + body for POST /principals/:id/children.
// ID is the calling principal's own id: a parent may only mint children
// under itself, and the handler checks that against the authenticated
// caller rather than trusting this field for anything but routing.
type MintChildRequest struct {
	ID         string   `path:"id" description:"The calling parent principal's own ID"`
	Name       string   `json:"name" description:"Name for the ephemeral child"`
	Scopes     []string `json:"scopes,omitempty" description:"Scopes for the child; must be a subset of the parent's own scopes"`
	TTLSeconds int      `json:"ttl_seconds" description:"How long the child may live, in seconds. Capped by the parent's own expiry, if it has one"`
}

// MintChildResponse is the wire shape of a newly minted ephemeral child
// principal, including its one-time credential.
type MintChildResponse struct {
	ID        string     `json:"id"`
	ParentID  string     `json:"parent_id"`
	Name      string     `json:"name"`
	Scopes    []string   `json:"scopes,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Key       string     `json:"key" description:"Plaintext API key secret; returned once and never stored"`
	KeyPrefix string     `json:"key_prefix"`
	CreatedAt time.Time  `json:"created_at"`
}
