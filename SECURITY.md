# Security Policy

## Reporting a Vulnerability

Please do not open a public issue for an exploitable vulnerability. Contact the maintainers privately through the security contact published in the repository profile. Include affected versions, reproduction steps, and impact. The project will acknowledge reports and coordinate disclosure as maintainers become available.

## Current Controls

- No default administrator credentials. The first-run flow creates the Instance Owner.
- Argon2id password hashing with random salts and a 12-character minimum.
- Cryptographically random sessions with only token hashes stored server-side.
- HttpOnly, SameSite session cookies and configurable Secure cookies.
- Signed CSRF tokens on setup, login, logout, and future state-changing forms.
- Server-side permission checks with deny-by-default behavior.
- Hashed, expiring, revocable organization invite codes with bounded use counts.
- Owner invariants for organizations and the instance; the final active owner cannot be removed or disabled.
- Transactional enforcement of organization, member, and active-invite safety limits.
- Transactional campaign quota and final-explicit-owner enforcement.
- Campaign privacy settings make token hashing mandatory and keep IP storage and fingerprinting outside the data model.
- Cookie-free public campaign pages require no session and use URL-based language selection.
- Optional install tokens are length-bounded and HMAC-SHA256 hashed with the instance secret; raw values are never stored or rendered.
- Recent requests with the same campaign and install-token hash reuse one visit record for 30 minutes, preventing retry/reload double counting without cookies or IP-based identifiers.
- Referrers are reduced to hostnames and user agents to coarse browser/OS families before storage.
- Optional URL context accepts only documented keys and validated values; unknown parameters and the raw query string are discarded.
- Monthly visit safety limits are enforced before a visit row is inserted.
- Public feedback bodies are capped at 128 KiB and validated against active fields and options.
- Anonymous public submissions do not use session-bound CSRF tokens because they carry no authenticated session or ambient authority. Body limits, strict validation, a honeypot, and transactional submission quotas provide the applicable abuse controls.
- Submission inserts and UTC monthly safety limits are enforced transactionally.
- Submission rows store no IP address, raw user agent, or raw install token; linked visits contribute only their existing HMAC hash.
- A honeypot returns generic success without storing a submission.
- Response contents require organization membership plus an owner, editor, or analyst campaign role. Instance Owner status alone is insufficient.
- Private analytics and CSV/JSON exports use the same membership boundary; export audit events contain counts and format, never answers.
- Exports omit IP addresses, raw user agents, raw tokens, token-hash values, and internal integer IDs.
- Exports include allowlisted URL context only when its campaign collection setting was enabled.
- Retention and delete-all actions are CSRF-protected, owner-only, transactional hard deletions. Delete-all requires typed campaign-slug confirmation.
- Inline SVG charts and HTML tables use only local rendering and minimized stored aggregates.
- CSP, frame denial, MIME sniffing prevention, no-referrer, and restrictive permissions headers.
- SQLite foreign keys, WAL mode, busy timeout, transactions, and migrations.
- All stored timestamps use one fixed-width UTC layout (`YYYY-MM-DDTHH:MM:SS.fffffffffZ`); `db.Now()`/`db.FormatTimestamp` are used for every write and filter bound and migration 00019 normalizes existing rows, so SQLite text order of `ORDER BY`, range filters, API delta cursors, and retention cutoffs matches chronological order.
- No external CDN requests, IP database storage, fingerprinting, or raw user-agent retention.
- No hidden partial-response or text-draft autosave.
- The container image starts its entrypoint as root only to repair `/data` and database-directory ownership for existing volumes, then drops privileges with `su-exec` to the unprivileged `koalabye` user (UID/GID 100:101) and execs the application; a non-root runtime process and persistent `/data` volume.
- Personal API keys (`kby_` + 256 random bits) are stored only as SHA-256 hex hashes plus a 12-character display prefix; the plaintext key is shown exactly once at creation in a `Cache-Control: no-store` response and never stored, flashed, cookie-set, logged, or placed in redirect URLs.
- API keys are listed, created, and revoked only through the CSRF-protected account UI; revocation is immediate and only the key's owner can see or revoke it (foreign identifiers return 404). Creation and revocation are audited with name and expiry only.
- At most 20 non-revoked API keys exist per account; creating another requires revoking one first.
- API keys act as a full delegation of their owner with exactly the owner's web permissions, including Instance Admin rights when present; there are no scopes or reduced read-only key variants, so a key must be treated like the account password.
- The `/api/v1` group runs on a separate router without session loading, CSRF, flash, or language handling; it never reads cookies, accepts only `Authorization: Bearer <key>`, and answers missing, malformed, unknown, revoked, expired, or disabled-owner credentials with one generic 401 (`WWW-Authenticate: Bearer`).
- API permissions mirror the HTML handlers (organization membership plus owner/editor/analyst campaign role for responses and analytics); Instance Owner status alone never exposes private responses of other organizations. Campaign lists are stricter than the dashboard: plain organization members only see explicitly assigned campaigns, and campaigns of disabled organizations are hidden from lists and direct lookups. Non-members and unknown campaigns receive 404, insufficient roles receive 403.
- API responses are rate-limited to 120 requests per minute per key and failed authentications to 10 per minute per client IP (fixed window in memory, 429 with `Retry-After`); while an IP's failure budget is exhausted, unauthenticated API requests from it are rejected before any token lookup. `last_used_at` is written at most once per hour per key.
- API responses use the export privacy boundary: no internal integer IDs, readers, internal notes, IP addresses, user agents, or raw/hashed install-token values, and URL context only for campaigns that collect it. Every handler error and recovered panic uses the fixed JSON envelope with `Cache-Control: no-store`; only the outer request timeout answers a plain 504.
- Automated tests cover setup lockout, authentication, registration policies, session revocation, tenant isolation, invite lifecycle, owner invariants, instance administration, CSRF-backed flows, security headers, translations, and migrations.

Use HTTPS in production, set `KOALABYE_SECURE_COOKIES=true`, protect the database file and backups, and replace the example secret with at least 32 random characters.

## MVP Limitations

- Login rate limiting is per-process and username-keyed. It is not coordinated across replicas and resets at restart. API key and failed-authentication rate limits are also per-process in-memory fixed windows.
- API keys have no scopes or read-only partial rights; every key carries the full permissions of its owner. Phase 1 of `/api/v1` is read-only (no POST/PATCH/DELETE endpoints), and API rate-limit counters reset on restart.
- There is no password reset, MFA, passkey, account recovery, or session management UI.
- Audit retention and export policies are not configurable yet.
- Invite links are bearer credentials and must be shared through a trusted channel.
- Retention deletion is manual; there is no background scheduler or automated retention job.
- Security contact and signed release procedures must be finalized before a public hosted launch.
- Go dependency vulnerability scanning runs in CI and weekly on a schedule with a pinned `govulncheck` version; CodeQL analyzes Go on pushes, pull requests, and weekly; Dependabot monitors Go modules, GitHub Actions, and Docker base images (major/minor bumps of the Go builder image are ignored so it tracks the pinned project toolchain). The container image is built and scanned in CI (`container-scan`, Trivy pinned) and fails on fixable CRITICAL/HIGH OS or library vulnerabilities; the runtime stage runs `apk upgrade` on every build.
- SQLite backups and restore verification remain an operator responsibility.

The authenticated application may store a non-sensitive language preference cookie after an explicit language choice. Public uninstall pages remain cookie-free; language selection is carried in the URL.
