# Security model

Last verified against code: 2026-09-13.

The application has three separate authenticated identities: a guest participant,
a restaurant staff member, and a platform operator. They have different token
formats, stores, middleware, and scopes; a token from one class is not a token for
another (`backend/internal/handlers/guest_auth.go:25-32`,
`backend/internal/middleware/staff_auth.go:19-54`,
`backend/internal/middleware/platform_auth.go:15-47`).

## Guest participant

Guest input bounds limit names to 50 characters, fingerprints and idempotency keys to 128, notes to 280, orders to 50 lines, and modifiers to 20 per line (`backend/internal/validation/guest.go:9`). Control characters are rejected except newline, carriage return and tab in notes (`backend/internal/validation/guest.go:21`). Public request bodies are capped at 65536 bytes (`backend/internal/server/server.go:203`), including payment webhooks; check provider payload sizes before adding a real provider. Carts with more than 50 lines cannot be ordered and need a follow-up.


Create and join return an HMAC-SHA-256 guest access token whose claims bind the
participant to session, branch, table, organization, role, credential version,
audience, expiry, and a random token ID
(`backend/internal/auth/guest.go:18-39,46-80,114-125`). Validation checks encoding,
signature, audience, and expiry (`backend/internal/auth/guest.go:82-111`). Request
authorization additionally checks session binding, participant binding, the
current database credential version, and revocation
(`backend/internal/handlers/guest_auth.go:67-115`).

When `AUTH_GUEST_CREDENTIALS_REQUIRED=false`, the legacy participant identifier
path remains available, but it checks that the participant belongs to the named
session. When the flag is true, absence of the signed credential is rejected
(`backend/internal/handlers/guest_auth.go:34-65`). The code default is true
(`backend/internal/config/config.go:259`).

A guest names the menu item and modifiers it adds to the shared cart, so the
cart service checks that the item belongs to the session's own branch and that
every modifier belongs to that item. A foreign or missing item returns the same
`404 MENU_ITEM_NOT_FOUND` before anything is stored or broadcast
(`backend/internal/services/cart.go:79-85,160-208`,
`backend/internal/handlers/cart.go:99-100`), so a guest cannot read another
restaurant's item name, price or image through the cart. Carts that held a foreign
item before this check are not repaired.

Closing a session revokes its participants and increments their credential
versions, invalidating earlier guest tokens without a token denylist
(`backend/internal/repository/session.go:103-118`). A WebSocket ticket is consumed
once from Redis and its tenant, session, participant, credential-version, and
revocation claims are rechecked before upgrade
(`backend/internal/handlers/ws.go:109-149`).

## Restaurant staff

Staff authentication supports the branch-code/staff-code/PIN flow. It resolves
the branch and staff record, compares the stored bcrypt PIN hash, and applies a
Redis-backed failure/lockout policy that fails closed when the lockout store is
unavailable (`backend/internal/services/staff.go:26-55,115-176`). Successful auth
requires active branch and organization, creates an eight-hour hashed-token row
in PostgreSQL, and caches the session in Redis
(`backend/internal/services/staff.go:179-230`).

The middleware accepts the same opaque token in an Authorization bearer header
or the HttpOnly `qrd_staff_session` cookie
(`backend/internal/middleware/staff_auth.go:12-23,78-91`). Each use validates the
staff active state and token/PIN versions; strict mode additionally requires the
matching active database session row
(`backend/internal/services/staff.go:233-280`). The code default for strict DB
session validation is true (`backend/internal/config/config.go:261`). PIN
reset and staff deactivation revoke durable sessions and best-effort clear all
cached tokens (`backend/internal/services/staff.go:365-452`).

`POST /staff/logout` revokes the session the caller presented, not every session
of that staff member. The handler requires an authenticated session, calls the
service, records an audit event, clears the cookie, and returns 204
(`backend/internal/handlers/staff.go:133-157`). The service revokes the durable
`staff_sessions` row first and returns its failure, so a failed durable revoke
is a 500, not a successful logout. It then deletes the Redis token and removes it
from the per-staff token set; those two cache steps are best effort and only log
on failure (`backend/internal/services/staff.go:293-310`). Because strict DB
validation is the default (`backend/internal/config/config.go:261`), the revoked
row alone makes the presented token fail validation
(`backend/internal/services/staff.go:248-280`). Under
`AUTH_STAFF_SESSION_DB_REQUIRED=false` a missing database row is advisory, so a
cached token could outlive a logout whose Redis cleanup failed. Other devices
signed in as the same staff member stay logged in.

## Platform operator

Platform users use email/password, four platform roles, bcrypt cost 12, and
eight-hour opaque tokens (`backend/internal/services/platform.go:22-30,82-110`).
The lockout permits five failures per five minutes and locks for 30 minutes; a
lockout-backend failure does not fail open
(`backend/internal/services/platform.go:41-55,152-162`). If active MFA exists, a
password-authenticated session is immediately revoked and replaced with an MFA
challenge; only a completed second factor yields a usable session
(`backend/internal/services/platform.go:113-142`).

Platform sessions are stored hashed in PostgreSQL and cached in Redis. Validation
rechecks the active user, current roles, and database session; logout revokes both
stores (`backend/internal/services/platform.go:180-253`). Platform middleware
accepts only bearer transport (`backend/internal/middleware/platform_auth.go:15-46`).
`super_admin` satisfies every platform role check
(`backend/internal/services/platform.go:256-265`).

## Authorization and environment-dependent enforcement

The central staff policy checks tenant scope before role. Same-branch actions,
same-organization actions, and role permissions are enumerated in one policy
(`backend/internal/authz/policy.go:80-113,115-193`). Scope violations are always
blocked. Role denials are blocked only when `AUTHZ_CENTRAL_POLICY_ENFORCE=true`;
otherwise they are audited and metered but the central decision allows the
request to continue (`backend/internal/handlers/authz.go:48-106`). Individual
handlers and services may still enforce roles independently.

Role denials on money actions are the exception: staff payment settle, staff
payment cancel, session force-close, and the four promo writes (create, update,
deactivate, activate) refuse the roles the policy table refuses whatever the flag
says. `roleEnforcedActions` names the actions
(`backend/internal/authz/policy.go:28-36`), `Authorize` marks a role denial on one
of them (`backend/internal/authz/policy.go:104-107`), and `requireAuthorized`
treats that mark like a scope violation (`backend/internal/handlers/authz.go:61`).
The denial is the flag-on one: 403 `{"code":"FORBIDDEN","message":"access denied"}`
and an `authz.denied` audit row with result `denied`. The role list stays the one
in the policy table. The flag default is unchanged
(`backend/internal/config/config.go:262`). Branch settings and the loyalty ledger
check roles on their own, also without the flag
(`backend/internal/handlers/branches.go:131-134`,
`backend/internal/handlers/loyalty.go:47-54`); they have their own message and no
`authz.denied` row.

There is no universal value for this flag:

- the application default is `false`
  (`backend/internal/config/config.go:262`);
- the manual-testing stack explicitly starts both backends with `true`
  (`scripts/manual-testing-up.sh:62-75`); and
- deployment behavior is whatever its environment sets. The production example
  currently shows `false` (`deploy/vm/.env.production.example:46-58`).

Do not describe the policy as globally “enabled” or “disabled” without naming
the environment.

## Safe projections and credential stripping

`sessions.session_token` is a stored guest credential and must not be serialized.
The handler projection clears it from guest responses
(`backend/internal/handlers/guest_auth.go:15-22`). Session creation returns that
safe session beside the separate guest access token
(`backend/internal/handlers/session.go:59-81`). The service uses a second safe
projection before `SESSION_CREATED` is published or persisted
(`backend/internal/services/session.go:68-96`). Snapshot responses clear it at
the last serialization boundary (`backend/internal/handlers/snapshot.go:50-65`).

Staff active-session results and force-close results also pass through safe
projections; integration tests assert that neither body contains the stored token
(`backend/internal/handlers/session_credential_leak_integration_test.go:40-89,91-132`,
`backend/internal/services/session_close.go:17-31,73-80`).

The pattern is deliberate: generated database structs contain storage-only
fields, so a response, event, or log must map to an explicit safe projection at
the boundary. Do not serialize a raw `sqlc.Session` from a new surface; the
existing regression test explains why raw embedding leaked credentials
(`backend/internal/handlers/session_credential_leak_integration_test.go:16-28`).

## Secrets and exposure boundaries

Release-mode configuration (`GIN_MODE=release`) refuses to start when the guest
token secret is the development default or shorter than the minimum, when
`CORS_ALLOWED_ORIGINS` is empty, when a set `MFA_ENCRYPTION_KEY` is too short, or
when any configured payment webhook secret is shorter than the minimum
(`backend/internal/config/config.go:290-323`). It does not make a webhook
provider secret mandatory; it validates the ones that are configured. The
metrics endpoint is public in the application router
(`backend/internal/server/server.go:187-197`). The production vhost
`deploy/vm/nginx/qr-dining-beta.conf` serves `/metrics` only to `127.0.0.1` and
denies every other client (`deploy/vm/nginx/qr-dining-beta.conf:212-216`);
Prometheus scrapes the app containers directly over the Docker network, not
through that proxy path. WebSocket origins are allowlisted when configured; an
empty allowlist permits all origins and logs a warning, a state release-mode
configuration rejects but non-release modes allow
(`backend/internal/websocket/hub.go:53-83`).
