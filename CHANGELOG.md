# Changelog

## v0.6.4 - 2026-12-19

### Fixes
- Migration 00019 is now a no-op shell; timestamp normalization moved to Go (`db.normalizeLegacyTimestamps`, called from `Migrate` after goose) and checks `pragma_table_info` per table and column, skipping tables that are missing in a database file. Fixes the production startup failure `run migrations: ERROR 00019_normalize_timestamps.sql ... SQL logic error: no such table: error_logs (1)` on databases that reached goose version 17 without the `error_logs` table (00018 applied fine, then 00019 aborted)
- `ensureSchema` recreates `error_logs` with `CREATE TABLE IF NOT EXISTS` so such databases can log errors again
- Test `TestMigrateSurvivesMissingErrorLogsTable` reproduces the production state (schema 18, `error_logs` dropped, legacy timestamp row) and verifies startup, table recreation and normalization

## v0.6.3 - 2026-12-19

### Fixes
- Container entrypoint repairs data ownership before dropping privileges: the image now starts `docker-entrypoint.sh` as root, `chown -R koalabye:koalabye`s `/data` and the directory of `KOALABYE_DATABASE_PATH`, then `exec`s the application as UID/GID `100:101` via `su-exec`. Existing volumes whose owner does not match the image UID (older images, host bind mounts, prior owners) no longer cause `attempt to write a readonly database (8)` during migrations and the resulting crash loop (502)
- CI `container-scan` replaces the static UID check with a functional upgrade test: builds the image, starts it against a `/data` volume whose database file is owned by a different UID with mode `600`, and requires `/healthz` to answer, the database file to be owned by UID 100 and the running process to be UID 100

## v0.6.2 - 2026-12-19

### Fixes
- Container runtime user pinned to UID/GID `100:101`, the identity used by every image up to v0.6.0. alpine 3.24 ships a `klogd` user with UID 100, so `adduser -S` picked `101:102` in v0.6.1: existing `/data` volumes (owned by `100:101`) became read-only, migration `00018` failed with `attempt to write a readonly database`, and the container crash-looped (502 behind the reverse proxy). The image now removes the conflicting `klogd` user/group and creates `koalabye` explicitly as `100:101`; if the base image ever occupies those IDs again, the build fails instead of shipping a broken volume layout. The CI `container-scan` job asserts the runtime UID/GID after building the image
- Local round-trip note: fresh-install containers were unaffected because `/data` was created with the new UID, which hid the problem; upgrade paths over existing volumes must be tested

## v0.6.1 - 2026-12-19

### Fixes
- Fixed-width UTC timestamps (`YYYY-MM-DDTHH:MM:SS.fffffffffZ`): `db.Now()` and `db.FormatTimestamp` are used for every timestamp write and filter bound, and migration 00019 normalizes all existing timestamp columns. Text order of `ORDER BY`, range filters, API delta cursors, and retention cutoffs now matches chronological order (Go's `RFC3339Nano` trimmed trailing zeros, so `...00.55Z` sorted before `...00.5Z` and `...00Z` after both); legacy variable-width rows still compare correctly in the API feed
- Dockerfile runtime stage runs `apk upgrade` so base-image packages (busybox etc.) are patched, and the builder image is back on `golang:1.26.12-alpine`: the automated Docker bump to Go 1.27.4 introduced stdlib HIGH findings and diverged from the pinned toolchain. Dependabot now ignores major/minor updates of the Go builder image

### Security & Dependencies
- CI job `container-scan`: builds the image and fails on fixable CRITICAL/HIGH OS or library vulnerabilities (Trivy v0.77.0 pinned); local scan of the resulting image reports 0 findings (alpine 3.24 + Go binary)
- Dependency updates: templ v0.3.1118 (templates regenerated, generator and Makefile pins bumped), goose v3.30.2, golang.org/x/crypto v0.61.0, modernc.org/sqlite v1.64.0 (libc v1.80.2), npm semver 7.8.6, GitHub Actions group updates, alpine 3.24 base image

## v0.6.0 - 2026-12-18

### Features
- Personal API keys: signed-in users can list, create, and revoke keys on `/app/account/tokens` (linked from the account navigation). Keys are shown once at creation, optionally expire after 30/90/365 days or never, and are stored only as SHA-256 hashes with a 12-character display prefix (migration 00018)
- JSON API `/api/v1` (phase 1, read-only) authenticated with `Authorization: Bearer <key>`: `GET /api/v1/me`, `/orgs`, `/campaigns` (`?org=`), `/campaigns/{campaignPublicID}/responses` (cursor-based delta, limit 1–200), and `/campaigns/{campaignPublicID}/stats` (`range=7d|30d|90d|all`)
- A key acts as its owner with exactly the owner's web permissions (including Instance Admin when the owner is an Instance Owner). Campaign lists show all campaigns to organization owners/admins and only explicitly assigned campaigns to other members; responses and stats keep the private-response boundary: organization membership plus owner/editor/analyst campaign role. Campaigns of disabled organizations are hidden
- Response feed mirrors the JSON export privacy boundary (public IDs, workflow metadata, answers with label snapshots, URL context only when collected) and omits internal IDs, readers, notes, IP/UAs, and install-token values or hashes; it is ordered chronologically on a normalized nanosecond key and cursors are normalized to UTC
- API rate limits: 120 requests/minute per key and 10 failed authentications/minute per client IP (429 with `Retry-After`); `last_used_at` written at most once per hour per key
- Audit events `api_token.created` and `api_token.revoked` (name and expiry only)

### Security
- `/api/v1` runs on its own router without session loading, CSRF, flash, or language cookies; cookies are never read, a session cookie alone yields 401, and a Bearer key is not accepted as a web login
- 401 responses are identical for missing, malformed, unknown, revoked, expired, and disabled-owner credentials; handler panics are recovered as JSON 500, and the show-once page is sent with `Cache-Control: no-store`
- At most 20 non-revoked API keys per account; creating another requires revoking one first
- Supply chain: `.github/dependabot.yml` monitors Go modules, GitHub Actions, and Docker base images; new CodeQL workflow analyzes Go on pushes, pull requests, and weekly; `govulncheck` is pinned to v1.11.0 (CI, release workflow, `make vulncheck`); `make check` now also runs staticcheck SA* checks (pinned v0.8.2); CI and the vulnerability scan run weekly on a schedule in addition to push/PR; Docker builder image updated to `golang:1.26.12-alpine`

## v0.5.2 - 2026-11-07

### Fixes
- Fixed form input and textarea visibility in dark mode: resolved white-on-white text readability in free-text fields on public feedback forms and dark-themed pages
- Added consistent dark mode theme classes (`.theme-dark`), custom properties, and placeholder contrast styling across themes
- Updated theme toggle state sync for campaign branding dark mode and system color scheme

### Security & Dependencies
- Upgraded `toolchain` to `go1.26.10` in `go.mod`, resolving GO-2026-6809
- Upgraded `modernc.org/sqlite` to `v1.62.0` and `modernc.org/libc` to `v1.80.1`
- Verified all npm dependencies (0 vulnerabilities) and govulncheck clean

## v0.5.1 - 2026-10-23

### Maintenance
- Bumped Go version to 1.26.10 in CI to fix govulncheck GO-2026-6809

## v0.5.0 - 2026-10-08

### Features
- Responses list shows whether a response contains free text (badge + text preview) next to the chosen options
- Per-user read tracking (migration 00016): every response is *Unread* (nobody opened it), *Read by me* and/or *Read by team (n)*; opening a response marks it read, the detail page lists who read it and when, and it can be marked unread again
- Responses list: quick-filter chips with counts, filters (status, read state, free text vs. choices only, starred, date range, search over answers and IDs), sort order, pagination (50 per page)
- Bulk actions on selected responses or on all responses matching the active filter: mark read/unread (own marker), star, set status
- Star responses (shared with the team); next/newer/older/next-unread navigation on the detail page; unread count on the campaign overview

- Internal team notes per response (never visible to respondents); assignee per response with an "Assigned to me" quick filter and bulk assign
- Tags per response (free-form, case-insensitive, up to 100 per campaign): add/remove per response or in bulk, filter by tag, tag counts and tag management
- Saved views: store the current filter as a personal or team-shared view (migration 00017)
- Keyboard shortcuts: `j`/`k`/`Enter`/`x`/`/` in the list, `j`/`k`/`n`/`r`/`s`/`u` on a response, `?` for help
- CSV/JSON export honours the active filter and adds status, star, free-text flag, tags, assignee and readers
- Auto-close: optionally closes responses that were read, are not starred or assigned and are still New/Reviewed after N days (hourly background job, audited)
- Analytics: tag overview, frequent words in free text (counted once per answer, de/en/es stopwords) and groups of repeated answers

### Security
- Archived and disabled campaigns are read-only for shared response state (status, star, tags, assignment, notes, auto-close); personal read markers still work
- CSV export neutralises spreadsheet formula injection (`=`, `+`, `-`, `@`, tab/CR/LF prefixes) in respondent-controlled cells

### Maintenance
- Templ generator pin aligned with `go.mod` (`v0.3.1070`); generated templates regenerated
- Export loader fetches option labels once per campaign instead of once per submission

## v0.4.3 - 2026-06-18

### Security
- Login rate limiter no longer trusts `X-Forwarded-For`/`X-Real-IP` unless the
  peer is in the new `KOALABYE_TRUSTED_PROXIES` allowlist, closing a brute-force
  bypass when the app is exposed directly (removed unconditional `RealIP` middleware)
- Login attempt map is now swept of expired entries, preventing unbounded
  memory growth from failed logins and rotated IPs
- Added per-IP fixed-window rate limiting to public submission endpoints
  (10/minute) to prevent flooding and denial-of-feedback abuse

### Performance
- Active-session `last_seen_at` is now written at most once per 10 minutes
  instead of on every authenticated request, reducing SQLite write contention

## v0.4.0 - 2026-06-16

### Design System
- Added CSS custom properties for typography scale (`--text-xs` through `--text-4xl`)
- Added CSS custom properties for spacing system (`--space-xs` through `--space-xl`)
- Replaced hardcoded font-size values with semantic CSS variables throughout
- Created reusable icon component library (`icons.templ`): Sun, Moon, EyeOpen, EyeClosed, GitHub, Info, Close
- Unified icon rendering across theme toggle, password toggle, and footer
- Consolidated `.compact-button` duplicate CSS rules

### Features
- Added server-side Toast/Flash API: `web.SetFlashCookie()`, `FlashMiddleware`, `FlashToasts` component
- Added Custom CSS field to Campaign Branding (migration 00013)
- Campaign owners can now inject custom CSS into public campaign pages
- Campaign public pages render custom CSS via `<style>` tag in `<head>`
- Added HSTS header (`Strict-Transport-Security`) to security headers
- Added `Cache-Control: public, max-age=31536000, immutable` for static assets

### Security
- Changed `KOALABYE_SECURE_COOKIES` default from `false` to `true`
- Updated `.env.example` to reflect secure defaults
- Decoupled `isLocalDevelopment()` from `SecureCookies` flag

### Housekeeping
- Removed 22 unused CSS classes (icon, drag-handle, command-dialog, etc.)
- Fixed `.skip-link` to use `:focus-visible` alongside `:focus`
- Added `will-change: transform` to hover-animated cards
- Added all i18n keys for custom CSS in EN, DE, ES

## v0.3.1 - 2026-06-15

### UI & Design
- Fixed `.grid.four` CSS bug (rendered 3 columns instead of 4)
- Added disabled form input styling (`opacity: .55`)
- Added skeleton shimmer animation for `[aria-busy]` loading states
- Added password show/hide toggle on login form
- Added pause-on-hover for toast notifications
- Added `<hr>` theme styling and removed duplicate CSS rules
- Added password-wrapper CSS for toggle button layout
- Consolidated inline styles into CSS utility classes

### QoL
- Added `docs/audits/` to `.gitignore` to prevent audit bloat

## v0.2.10 - 2026-06-14

### Added
- Professional favicon set, web app manifest, and reproducible favicon generation script.
- Configurable public contact email for the privacy and imprint pages.
- Shared responsive footer with project, legal, support, repository, and build links.

### Changed
- Polished the legal pages and localized footer content in English, German, and Spanish.
- Improved footer consistency and restored a clearly visible light/dark mode toggle icon.
- Documented production, privacy, operations, and release requirements more precisely.

### Privacy
- Deduplicate repeated campaign visits for the same privacy-preserving install-token hash within 30 minutes.
- Continue to store no IP addresses, raw user agents, unknown URL parameters, or other direct identifiers.
- Reuse the original public visit identifier for duplicate requests without consuming campaign quotas.

### Security
- Validate configured public contact email addresses before storing them.
- Keep all icons, fonts, and frontend assets self-hosted.

## v0.1.12 - 2026-06-13

### Added
- Dynamic campaigns list on the main dashboard showing recent campaigns.
- Inline campaigns list inside organization details for direct access.
- Dynamic conditional field visibility in Form Builder (Add Field form).
- Keyboard accessibility for tooltip info-icons (tabindex="0").

### Changed
- Refined empty states for campaigns and organizations with a premium dashed card design.
- Reorganized Campaign Detail page layout with adaptive visual states (Onboarding Mode vs. Active Mode).
- Made browser extension uninstall URL registration persistent on startup (MV3 service worker compliance).

## v0.1.3 - 2026-06-13

### Added
- transparent setting-driven public collection notices
- opt-in allowlisted URL context with sanitized export support
- structured privacy documentation and operator legal placeholders
- shared flag-backed language controls for English, German, and Spanish
- responsive authenticated navigation and clearer instance administration shortcuts
- campaign preview and copy controls for public links and browser snippets

### Changed
- improved dark-theme contrast, responsive layout, status badges, and form-builder clarity
- expanded README quick start, project badges, privacy summary, and asset attribution

### Privacy
- partial responses, text drafts, browser major version, device class, and UTC offset remain uncollected
- raw query strings, unknown URL parameters, IP addresses, raw user agents, and raw install tokens remain unstored
- flag artwork and UI behavior are served locally without external asset requests

## v0.1.0 - Experimental initial release

### Added
- setup without default credentials
- username/password auth
- organizations and invite codes
- instance admin and safety limits
- campaigns and roles
- public campaign links
- anonymous visit counting
- install-token HMAC hashing
- form builder
- submissions
- response inbox
- analytics
- CSV/JSON exports
- retention/manual deletion
- i18n EN/DE/ES
- Docker/selfhost docs
- no email requirement
- no billing/payment code
- no external CDN

### Security
- Initial experimental release

### Privacy
- Initial experimental release

### Operations
- Initial experimental release

### Known limitations
- retention is manual, no scheduler yet
- legal pages are placeholders and must be replaced before public production
- no email/password reset
- no passkeys/OAuth yet
- no custom domains
- no automated backup scheduler
- Docker build must pass in CI/release environment
