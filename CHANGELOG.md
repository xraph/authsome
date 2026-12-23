# Changelog

Release notes for the Go module. The GitHub release also lists every commit
since the last tag; this file says what changes for you when you upgrade.

## Unreleased

No migrations.

### Security

- A token issued to an OAuth client no longer gets past the guards on your own
  routes. Such a token carries its user's ID, and two kinds of route honoured
  it as the user, roles included, even when it held `openid` alone:
  - Every signed-in route of a service in client mode. `RequireScope` did
    nothing there either.
  - Routes behind the `session` or `session-cookie` provider in forge's auth
    registry, `plugin.SessionGuard` included.

  Both now refuse the token until `middleware.RequireScope` admits it, as the
  auth middleware already did when authsome runs inside your app.
- `RequireScope` on a group and again on a route now checks both. The first
  one admitted the token and the second passed it without looking.
- If your code resolves a token itself, for example with
  `Engine.ResolveSessionByToken`, ask `middleware.OAuthSessionAdmitted` before
  you act on the session, or refuse any session with a `ClientID`.

What to change when you upgrade:

- If an OAuth client calls your routes in client mode, or through the
  `session` provider, add `middleware.RequireScope` with the scopes the route
  takes. Put it before the guard: a route that authenticates first has already
  refused the token. Without it those calls now get 401.
- In client mode, upgrade the identity server to v1.13.1 or later as well. An
  older one doesn't say which client a token belongs to, so a token with no
  scopes still reads as the user's own.
- Your users' own sign-ins and API keys are unchanged.

## v1.13.1

No migrations.

### Security

- An API key can no longer be minted for a user who holds more than you do.
  Anyone with `manage`/`apikey`, which includes every app admin, could mint a
  key for the app's owner, or for a platform owner on the platform app, and
  the key signs in as that user. `POST /v1/keys` now returns 403 and
  `apikeys.create` in the dashboard answers `PERMISSION_DENIED` unless you
  hold every permission the user's roles confer and, for an owner or admin, a
  role that ranks at least as high. These are the ceilings on granting a role,
  so an owner is refused too if the user has a custom permission the owner
  lacks. Minting for yourself is unchanged. Keys minted before the upgrade
  keep working, so review keys bound to owners and revoke any you do not
  recognise.
- You can no longer impersonate a user who holds more than you do. An
  impersonation session evaluates as the target alone, and anyone with
  `manage`/`user`, which includes every app admin, could start one as the
  app's owner, or as a platform owner on the platform app, and give
  themselves that role. `POST /v1/admin/impersonate/:userId` now returns 403
  under the same rule as API keys. An admin can still impersonate users and
  other admins, and an owner can still impersonate admins and other owners.
- Refreshing an impersonation session applies the rule again. If the target
  holds more than the admin by then, the refresh fails and the session ends.
- A plugin that issues credentials for another user can ask the same question
  through `Engine.MayActAs` (`plugin.ActAsChecker`).
- The dashboard no longer accepts a token issued to an OAuth client. If an
  admin signed in to a third-party app through authsome, that app could send
  the token it got to the dashboard, as a cookie or in the `Authorization`
  header, and act as the admin there, even with `openid` alone. Such a token
  now reads as signed out, opaque or JWT, and in client mode too. Signing in
  to the dashboard yourself is unchanged.
- `GET /v1/ssf/admin/streams` answers 401 to an OAuth client's token. It
  listed the app's Shared Signals streams to one. The stream secrets were
  never in the list.
- `POST /v1/introspect` returns `client_id` for a token issued to an OAuth
  client, whoever asks. Without it, that token looks like the user's own.

What to change when you upgrade:

- Upgrade promptly, then review who holds `owner`, `platform-owner` and
  `platform-admin`. The audit trail records each impersonation as
  `admin.impersonate`, with the admin as the actor and the target's ID in
  `target_user_id`.
- An impersonation session started before the upgrade works until its access
  token expires. To end one sooner, revoke the sessions of your owners and
  platform owners.
- A support role with `manage`/`user` can still impersonate ordinary users,
  but no longer admins or owners. Have an admin or an owner do that.
- If you call `Engine.Impersonate` from your own code, handle
  `authsome.ErrImpersonationCeiling`. The `adminID` you pass is now compared
  with the target, so it has to be a real user who holds the roles. A
  placeholder ID can only impersonate users with no roles.
- If a script or tool calls the dashboard with a token it got through an OAuth
  client, it stops working. Sign in as the user instead, or call the REST API
  with an API key.
- In client mode, upgrade the identity server as well as the services. An
  upgraded service in front of an older server recognises an OAuth token by
  its scopes, and misses one granted no scopes at all.
- If a service of yours trusts `user_id` from introspection, check `client_id`
  too. When it is set, an app is calling with the scopes in `scope`, and the
  user is not there.

## v1.13.0

No migrations.

### Dependencies

- keysmith 1.10.0, which closes two security problems. Its engine now checks
  that a key belongs to the caller's tenant before it reads, rotates, suspends
  or revokes it by ID, and its `KeyValidationFailed` hooks get a hint in place
  of the raw key. If a hook of yours logged that argument, treat the keys in
  those logs as exposed and rotate them.
- `RevokeKey` on the keysmith-backed `Engine.KeyManager()` answers
  `keysmith.ErrKeyNotFound` when the context carries another organization than
  the one the key was created in, or an app with no organization. Revoke it
  with that organization on the context. A context with no scope at all still
  works.
- This upgrade doesn't change API keys managed through `Engine.APIKeyStore()`,
  the API key plugin or the dashboard. They are stored under the app's ID, so
  keysmith's own API and engine no longer find them by ID from a user's
  session.

### Security

- The dashboard's admin intents now check who is calling. None of them did,
  and `Dashboard.RequiredRoles` is empty by default, so any signed-in user
  of any app could read and change users, sessions, roles, apps and
  settings, and could give themselves `platform-owner`. The standalone
  contract endpoint, `<basePath>/_forge/contract/dispatch`, resolves no
  session, so there the same intents answered callers who had not signed in
  at all. Every authsome and plugin intent outside the sign-in and setup
  pages now requires the `<contributor>.admin` scope (`authsome.admin`,
  `organization.admin`, `waitlist.admin` and so on). `platform-owner`,
  `platform-admin`, `owner` and `admin` already hold it. Upgrade promptly,
  and if either endpoint was reachable by people you do not trust, review
  who holds `platform-owner` and `platform-admin`, and your webhooks, API
  keys and OAuth clients.
- The dashboard acts on the active app only. Users, sessions, devices,
  environments, webhooks, roles, forms, credentials, the overview,
  organizations and waitlist entries used the platform app or loaded a row
  by its ID whatever app it belonged to. Another app's row now answers
  `NOT_FOUND`, exactly as a missing one does, and lists and counts cover
  the active app.
- Work that reaches past one app needs `platform-owner` or `platform-admin`
  on the platform app: creating and deleting apps, seeing or switching to
  an app other than your own, changing an app's slug, updating the platform
  app, and changing the platform app's roles or who holds them.
- `roles.assign` applies the REST API's ceilings. Only an owner may grant
  ownership or change their own roles, and nobody may grant a role that
  confers more than they hold.
- Settings writes and reads refuse an `appId` other than the active app, and
  an organization or user outside it. Global settings can only be changed by
  a `platform-owner`. `settings.detail` no longer returns the value of a
  setting marked sensitive.
- API keys stay inside their app. The dashboard's key detail and revoke
  (`apikeys.detail`, `apikeys.revoke`) loaded a key by ID without comparing
  its app with the one in use, so a dashboard user in one app could read or
  revoke another app's key by its ID. Both now answer `NOT_FOUND`, as they
  do for a key that does not exist. A missing key used to answer `INTERNAL`.
- `manage`/`apikey` on the REST routes covers the caller's own app only.
  A key admin could revoke another app's key with
  `DELETE /v1/keys/:keyId`, list another app's keys with
  `GET /v1/keys?app_id=`, and mint a key for another app's user with
  `POST /v1/keys`, which signs in as that user. Revoking now returns the
  same 404 as a missing key, listing returns 403, and minting returns the
  same 404 as an unknown user.
- `apikeys.create` in the dashboard no longer binds a key to another app's
  user. The user must belong to the active app, or be the operator.
- Platform admins are held to the same rule on the REST routes, as on the
  other admin routes. To manage a tenant's keys, switch the dashboard to
  that app. Anyone can still list and revoke their own keys.
- Both the built-in stores and the Keysmith-backed one were affected. The
  checks sit in front of the store, so upgrading Keysmith alone does not
  fix this.

What to change when you upgrade:

- Someone who used the dashboard's admin pages without an admin role loses
  them. Give them `admin` or `owner` in their app, or grant the scope to a
  role they hold with `Dashboard.RoleScopes`, for example
  `{"support": ["authsome.admin"]}`. A plugin's pages need that plugin's
  own scope.
- An operator who holds only `admin` or `owner` on the platform app can no
  longer manage other apps or platform roles. Give them `platform-admin` or
  `platform-owner`.
- A dashboard that reaches authsome over the standalone contract endpoint
  has its admin intents refused, because that endpoint cannot tell who is
  asking. Serve authsome's pages from a dashboard in the same process as
  the engine.
- To work on a tenant, switch the dashboard to it first. Calls that relied
  on the platform app being the default now act on the active app.
- A custom store keeps compiling. Per-app lists use the optional
  `session.AppLister` and `device.AppLister` interfaces, which all four
  built-in stores implement. Without them authsome filters the 10,000 most
  recent rows.

## v1.12.5

This release adds one migration: email rows gain a `canonical_email` column
(postgres and SQLite TEXT NOT NULL DEFAULT ''; mongo refreshes the
collection validator) with a non-unique `(app_id, canonical_email)` index.
Existing rows are backfilled during the migration.

### Sign-up

- One inbox, one account. Sign-up refuses an address that is an alias of
  an inbox that already has an account: a `+tag` (`you+1@example.com` when
  `you@example.com` exists, or the other way round), and for Gmail the
  ignored dots and the `googlemail.com` spelling. Dots on other domains are
  real characters and are left alone. The refusal is
  `account.ErrEmailAliasTaken`, which wraps `account.ErrEmailTaken`, so it
  gets the same enumeration-safe response as a taken address.
- The new setting `auth.block_email_aliases` (default on, global or per
  app) turns the check off for products where a `+alias` is a legitimate
  second account.
- Mail still goes to the address exactly as typed. `user.CanonicalEmail`
  is used only to detect duplicates.
- A custom store keeps compiling: the lookup is the optional
  `user.CanonicalEmailLookup` interface, and a store without it skips the
  check. All four built-in stores implement it.
- Social and SSO first sign-ins are not checked. They have no password
  account to duplicate, and the identity provider has already proven the
  inbox.

## v1.12.2 (unreleased)

No migrations.

### Dependencies

- ledger 1.9.3, so saving a card works on a Stripe account with Managed
  Payments on, which Stripe now enables by default. Ledger's setup-mode
  Checkout session used to be refused with "Invalid mode: setup"; it now
  turns Managed Payments off for that session alone.
- forge 1.13.7, which ledger 1.9.3 requires.

## v1.12.1 (unreleased)

This release adds one migration: passkey credentials gain a nullable `flags`
column (postgres SMALLINT, SQLite INTEGER; mongo needs nothing). It is not
backfilled. A passkey registered before it fills its flags in on its next
sign-in.

### Passkeys

- Synced passkeys (iCloud Keychain, Google Password Manager, any
  authenticator that reports itself backup eligible) can sign in. authsome
  never stored a credential's WebAuthn flags, and go-webauthn refuses an
  assertion whose backup-eligible bit differs from the stored one, so these
  sign-ins failed with "Backup Eligible flag inconsistency". Registration now
  stores the flags and every sign-in saves what go-webauthn settled on.
- A passkey that verified its user (PIN or biometric) signs in without a
  second factor again when built against go-webauthn v0.18. From v0.18 the
  credential go-webauthn returns carries the stored "user verified" bit, not
  the assertion's, so every passkey sign-in was asked for a code. authsome now
  reads it from the sign-in's own assertion, on any go-webauthn version.
- `Credential` gains `Flags *uint8`, nil for a passkey stored before this
  release. A store that implements the new optional `passkey.FlagsStore`
  (`UpdateCredentialFlags`) keeps flags across sign-ins; the built-in stores
  all do. A `Store` without it keeps working, with each sign-in's backup bits
  taken from its own assertion.
- go-webauthn is now v0.18.2.

## v1.12.0 (unreleased)

Breaking changes start with "Breaking:" and say what to do about them.

This release adds one migration: the mfa plugin gains an
`authsome_mfa_trusted_devices` table (postgres and SQLite; mongo needs nothing).
It starts empty. The magic link sign-in code needs none: it lives in the
ceremony store next to the link's existing verification row.

### Magic link

- The magic link email can carry a 6-digit code as well. Turn it on with
  `EmailCode` on the plugin's config or the `magiclink.email_code` setting.
  The code and the link share one lifetime, and using either one uses up
  both. Each code allows five tries, and a resend replaces it. The code is
  stored only as a hash.
- New route `POST /v1/magic-link/verify-code` takes `{email, code}` and
  answers like `/verify`, including the 403 `mfa_required` body with an
  `mfa_ticket` for a user with a second factor. It is rate limited like
  `/verify`. An unknown address, a wrong code and an expired one all get the
  same 401.
- A `Mailer` that also implements the new `magiclink.CodeMailer` gets
  `SendMagicLinkWithCode` with a `MagicLinkMessage`: the address, token, code,
  purpose (`signin` or `signup`), expiry and name. The code is only sent
  through it. A plain `Mailer` works as before and gets no code.
- `POST /v1/magic-link/send` answers with `expires_in` (seconds) and, when a
  code is sent, `code_length`, so a client can draw the boxes and a
  countdown. The answer is the same whether or not the address has an
  account.
- Passwordless sign-up. With `AllowSignUp` on the plugin's config or the
  `magiclink.allow_signup` setting, and sign-up enabled for the app, a send
  with `create_user: true` (and an optional `name`) creates an account with
  no password when none has the address, then emails a `signup` link. An
  existing account gets an ordinary sign-in link and the same answer. The
  account is created through the same path as `/v1/signup`, so sign-up
  hooks such as the waitlist, the app's sign-up switch, the sign-up captcha
  and email normalization all apply. A sign-up that is off or refused is a
  403.
- Using a link or a code now marks the email verified the way the
  verification code does: it fires the email-verified hook and webhook, and
  can claim an open platform owner slot.

### Accounts

- New `Engine.SignUpPasswordless` creates an account with no password
  through the sign-up path, and `Engine.MarkEmailVerified` records an inbox
  proven some other way. A disabled sign-up now wraps
  `account.ErrSignUpDisabled`, and `SignUpPasswordless` wraps a hook's
  refusal in `account.ErrSignUpRefused`.
- An account with no password can't be signed in through `/v1/signin` with
  any password, empty or not, and the refusal takes as long as any other.
  Forgot and reset password give it one.

### Trusted devices

- A user can now trust the device they just passed the second factor on, and
  skip it there for 30 days. Send `"trust_device": true` to
  `POST /v1/mfa/challenge`. The response then carries `trusted_device_token`
  and `trusted_device_expires_at`, and sets an httpOnly
  `authsome_trusted_device` cookie (Path `/`, SameSite Lax, Secure whenever
  the session cookie is). Only a hash of the token is stored.
- Every sign-in path honours the token: password, email-verification
  auto-login, magic link, passkey, social, SSO and phone. Browsers send the
  cookie; other clients send the `X-Authsome-Trusted-Device` header, which wins
  when both are present. A trusted device skips the per-user gate and the
  app-wide `MFARequired` rule alike, and its session gets `MFAVerifiedAt` set
  to when the device was trusted, so a host that wants a recent second factor
  still asks for one. An unknown, expired, removed or other user's token
  changes nothing, and a failed lookup asks for the second factor.
- If you call `IssueSession` yourself, set the new
  `IssueSessionRequest.TrustedDeviceToken` from
  `authsome.TrustedDeviceToken(r)`. `account.SignInRequest` has the same field
  for `Engine.SignIn`. Leave it empty and nothing changes.
- New routes. `GET /v1/mfa/trusted-devices` lists the signed-in user's live
  devices with a label, user agent, IP, created, last used and expiry times,
  and marks the one making the request `current`.
  `DELETE /v1/mfa/trusted-devices/:id` removes one and
  `DELETE /v1/mfa/trusted-devices` removes them all. `GET /v1/mfa/enrollment`
  gains a `trusted_devices` count.
- Trusted devices are forgotten when the user turns MFA off, changes or resets
  their password, or is deleted.
- `mfa.Config` gains `TrustedDeviceTTL` (30 days when left at zero; a negative
  value turns the feature off) and `DisableTrustedDevices`. The
  `mfa.trusted_devices_enabled` setting turns it off for one app; off, existing
  tokens stop working too.
- Breaking, if you implement `mfa.Store` yourself: it gains six
  trusted-device methods. The built-in stores and `EncryptedStore` have them.
- New hooks: `auth.mfa.trusted_device_add` and
  `auth.mfa.trusted_device_remove`.

### Social and SSO sign-in from a browser

- Breaking: when a browser social callback (`GET /v1/social/:provider/callback`) needs a
  second factor, it now redirects with `302` to the `redirect_url` the flow started with
  (else its `frontend_url`), adding `mfa_ticket=<ticket>&mfa_methods=<a,b>` to the query.
  It used to answer the JSON 403 `mfa_required` body, which the browser rendered as a
  page. Read the two parameters on your landing page and finish at the MFA challenge with
  the ticket. A flow started without either URL still gets the JSON 403.
- Breaking: the SSO OIDC landing and SAML ACS now redirect with `mfa_ticket` and
  `mfa_methods` too, where they used to redirect with `sso_error=auth_failed`. The JSON
  `POST /v1/sso/:provider/callback` still answers the 403.
- The ticket keeps the auth method (`social:google`, `social:kineta`, `sso:<provider>`),
  so the session minted after the challenge records it as before (with `+mfa`).
- A successful browser social callback still sets the session cookie and serves the
  page that closes a popup, and now also adds a one-time `code` to the URL it redirects
  to. An app that keeps tokens on its own origin redeems it once, within 60 seconds and
  with its publishable key, at the new `POST /v1/social/exchange {code}`, which answers
  like the API callback (`session_token`, `refresh_token`, `expires_at`, `user`,
  `provider`, `is_new_user`). The exchange rotates the session, so the cookie's token
  stops working; use one or the other. `POST /v1/sso/exchange` shares the code and now
  also refuses a code two replicas try to redeem at once.

### Sign-up gates

- Breaking: a first social or SSO sign-in now has to pass the same gates as a password
  sign-up before the account is created: the app's sign-up switch (`signup_enabled`) and
  every `BeforeSignUp` plugin hook (waitlist, IP reputation, geofencing, the password
  plugin's `AllowedDomains`, your own). The `AfterSignUp` hooks fire after. Accounts that
  already exist are never gated. A refused browser sign-in redirects with
  `error=<code>` (social) or `sso_error=<code>` (SSO), where the code is
  `signup_disabled`, `waitlist_required` or `signup_refused`, and writes nothing. API
  callers get 403 `{"type":"signup_refused","reason":"<code>"}`. If you relied on social
  or SSO to let people past a waitlist or a closed sign-up, approve them first.
- Captcha is not asked for on these sign-ups. It is a check on the sign-up form, and the
  identity provider round trip already shows a person is there.
- `Engine.GateFederatedSignUp` and `Engine.FinishFederatedSignUp` run those gates for
  any other path that creates accounts. A refusal is `*authsome.SignUpRefusedError`.
- `account.SignUpRequest` gains `AuthMethod` (`social:google`, `sso:acme`; empty for a
  password sign-up), so a hook can tell the paths apart.
- A `BeforeSignUp` hook can name its own refusal code by returning an error that
  implements `authsome.SignUpRefusal`. The waitlist's refusal is
  `waitlist.ErrApprovalRequired`, with the same message as before.

### SSO discovery

- New route `GET /v1/sso/discover?email=` answers `{connection_id, provider, name,
  protocol, domain, enforced}` for the active connection on the email's domain, or 404
  `{"error":"no sso connection for this domain"}`. Unlike `POST /v1/sso/login` it starts
  no login. It shares the SSO routes' per-address rate limit. `Plugin.DiscoverByEmail`
  answers the same in-process and returns `sso.ErrNoConnectionForDomain` on a miss.

## v1.11.0 (unreleased)

Breaking changes start with "Breaking:" and say what to do about them.

This release adds two migrations: invitations gain a nullable `sent_at` column, and
sessions gain a nullable `mfa_verified_at` column. Neither backfills.

### Invitations

- New routes. `POST /v1/orgs/:orgId/invitations/:invitationId/resend` gives a
  pending or expired invitation a new token and a fresh expiry, so the old link
  stops working. `DELETE /v1/orgs/:orgId/invitations/:invitationId` revokes it
  and keeps the row. Both need an admin who may grant the invitation's role,
  both answer 409 for any other status, and resend answers 429 inside a minute
  of the last send. They fire `org.invitation.resend` and
  `org.invitation.revoke` hooks. The SDKs and embedded clients have both.
- Authsome now emails an invitation itself, on create and on resend, when you
  set `InvitationURLTemplate` on the organization plugin's config (a URL with a
  `{token}` placeholder). It sends through the plugin registered as
  `notification`. With no template, or no notification plugin, nothing is sent,
  as before. A failed send is logged and never fails the create or the resend.
- Breaking: declining an invitation needs a signed-in invitee. An anonymous
  decline with just the token is refused with 401. Send the person through
  sign-in first.
- Breaking: when someone who isn't the invitee accepts or declines, they
  get the same 404 as an unknown token (it was 403 for a live one). The check
  runs before status and expiry, and their request never changes the
  invitation. If your client showed a "wrong account" message on 403, show it
  on 404 now.
- Breaking: `organization.ErrInvitationEmailMismatch` is gone, since that case
  is now the same not-found error as an unknown token. If your code checks for
  it, check for `store.ErrNotFound` instead.
- A token that was already used answers 409, and an expired one answers 410.
  Both used to be a 500.
- Breaking: only a verified address counts as the invitee: the primary
  email with `EmailVerified`, or a verified secondary one. An invitee whose
  matching address isn't verified gets the 404 above until they verify it.
- `RoleRanks` on the organization plugin's config gives custom role names a
  rank on the built-in scale. Unlisted names keep rank 0, below member, and
  owner, admin and member can't be changed. Use it when your own roles need to
  read the member list.

### Sessions and MFA

- A session now records `MFAVerifiedAt`: when it passed a second factor at the
  sign-in challenge, on verify, recovery verify or SMS verify from the session
  itself, or through a passkey sign-in that verified the user.
  `MarkSessionMFAVerified` updates only that column (and `updated_at`), so it
  can't race a refresh rotation, and the zero time clears it. Authsome's
  `MFARequired` is per app, so a host that enforces two-step per workspace can
  read this instead.
- Breaking: regenerating recovery codes needs a session that passed a
  second factor, or a current TOTP code in the body (the request has a new
  optional `code` field). Sessions that existed before this release have no
  stamp, so your client must pass a code for them. The route is also rate
  limited now.
- `POST /v1/mfa/enroll` and `DELETE /v1/mfa/enrollment` are rate limited like
  the other code-submission routes, keyed off `MFAChallengeLimit`. Both take a
  TOTP or recovery code, and could be brute-forced before.
- The MFA routes now count against their own per-address budget
  (`MFAChallengeLimit`), kept apart from the one sign-up, email verification
  and sign-in share. Before, someone who enrolled straight after signing up
  could have their first code refused with 429.
- Breaking: once your SMS number is verified, `POST /v1/mfa/sms/send` always
  sends to it and ignores a `phone` in the body. Before this, a session that had
  only the password could text a code to any number and pass the second
  factor. To change a verified number, enroll again.
- Breaking: on an SMS enrollment that isn't verified yet, a `phone` in
  `POST /v1/mfa/sms/send` moves the enrollment to that number. It needs the same
  step-up as enrolling: a current TOTP code if the user has one (so the call
  is refused with 401 for them; enroll again with a code instead), or a recent
  sign-in. Confirming that enrollment with `POST /v1/mfa/sms/verify` marks it
  verified but no longer stamps the session. Send and verify a fresh code to
  stamp it.
- Turning MFA off with `DELETE /v1/mfa/enrollment` clears the current
  session's stamp. Other sessions were already revoked.

### Other

- The SCIM plugin's new `SCIMStore()` returns its config and token store, so
  your host app can read an org's provisioning state behind its own
  authorization.
