package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/koalastuff/koalabye/internal/apitoken"
	"github.com/koalastuff/koalabye/internal/db"
	"github.com/koalastuff/koalabye/internal/ids"
)

func TestAPIKeyActiveLimitPerUser(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	owner, password := seedOwner(t, application)
	q := db.NewQuerier(application.Database)
	var lastPublicID string
	for i := 0; i < 20; i++ {
		_, publicID := apiTokenFor(t, application, owner.ID, "bulk-"+strconv.Itoa(i), "")
		lastPublicID = publicID
	}
	active, err := q.CountActiveAPITokens(context.Background(), owner.ID)
	if err != nil || active != 20 {
		t.Fatalf("active key count=%d err=%v", active, err)
	}
	ownerLogin := login(t, application, owner.Username, password)
	csrfCookie, csrfToken, _ := csrfPage(t, application, "/app/account/tokens", ownerLogin.session)
	blocked := formPost(application, "/app/account/tokens", url.Values{"csrf_token": {csrfToken}, "name": {"21st"}}, ownerLogin.session, csrfCookie)
	if blocked.Code != http.StatusUnprocessableEntity || !strings.Contains(blocked.Body.String(), "maximum of 20 active API keys") {
		t.Fatalf("active key cap not enforced: %d", blocked.Code)
	}
	if active, err := q.CountActiveAPITokens(context.Background(), owner.ID); err != nil || active != 20 {
		t.Fatalf("blocked create changed key count: %d %v", active, err)
	}
	// Revoking a key frees a slot again.
	if _, _, err := q.RevokeAPIToken(context.Background(), owner.ID, lastPublicID); err != nil {
		t.Fatalf("revoke key: %v", err)
	}
	allowed := formPost(application, "/app/account/tokens", url.Values{"csrf_token": {csrfToken}, "name": {"replacement"}}, ownerLogin.session, csrfCookie)
	if allowed.Code != http.StatusOK || !regexp.MustCompile(`<code>(kby_[A-Za-z0-9_-]{43})</code>`).MatchString(allowed.Body.String()) {
		t.Fatalf("create after revoke=%d", allowed.Code)
	}
	if active, err := q.CountActiveAPITokens(context.Background(), owner.ID); err != nil || active != 20 {
		t.Fatalf("count after replacement=%d %v", active, err)
	}
}

func apiTokenFor(t *testing.T, application *App, userID int64, name, expiresAt string) (string, string) {
	t.Helper()
	raw, err := apitoken.Generate()
	if err != nil {
		t.Fatalf("generate api token: %v", err)
	}
	publicID, err := ids.New("tok")
	if err != nil {
		t.Fatalf("generate token public id: %v", err)
	}
	q := db.NewQuerier(application.Database)
	if _, err := q.CreateAPIToken(context.Background(), db.CreateAPITokenInput{
		PublicID: publicID, UserID: userID, Name: name, TokenHash: apitoken.Hash(raw),
		TokenPrefix: apitoken.DisplayPrefix(raw), CreatedAt: db.Now(), ExpiresAt: expiresAt,
	}); err != nil {
		t.Fatalf("create api token: %v", err)
	}
	return raw, publicID
}

func apiDo(application *App, method, target, authorization string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, nil)
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	for _, cookie := range cookies {
		if cookie != nil {
			request.AddCookie(cookie)
		}
	}
	response := httptest.NewRecorder()
	application.Handler.ServeHTTP(response, request)
	return response
}

func decodeJSONBody(t *testing.T, recorder *httptest.ResponseRecorder, into any) {
	t.Helper()
	if err := json.Unmarshal(recorder.Body.Bytes(), into); err != nil {
		t.Fatalf("decode JSON (status %d): %v: %s", recorder.Code, err, recorder.Body.String())
	}
}

func assertAPIError(t *testing.T, recorder *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("expected status %d, got %d: %s", status, recorder.Code, recorder.Body.String())
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "application/json; charset=utf-8" {
		t.Fatalf("unexpected content type %q", contentType)
	}
	if cache := recorder.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("unexpected cache control %q", cache)
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	decodeJSONBody(t, recorder, &envelope)
	if envelope.Error.Code != code || envelope.Error.Message == "" {
		t.Fatalf("expected error code %q, got %#v", code, envelope.Error)
	}
}

func TestAPIKeyAccountLifecycleAndAudit(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	owner, password := seedOwner(t, application)
	ownerLogin := login(t, application, owner.Username, password)

	// The signed-in layout links to the account API key page.
	dashboard := httptest.NewRecorder()
	dashboardRequest := httptest.NewRequest(http.MethodGet, "/app", nil)
	dashboardRequest.AddCookie(ownerLogin.session)
	application.Handler.ServeHTTP(dashboard, dashboardRequest)
	if dashboard.Code != http.StatusOK || !strings.Contains(dashboard.Body.String(), `href="/app/account/tokens"`) {
		t.Fatalf("dashboard is missing the API key navigation link: %d", dashboard.Code)
	}
	page := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/app/account/tokens", nil)
	pageRequest.AddCookie(ownerLogin.session)
	application.Handler.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "API keys") || !strings.Contains(page.Body.String(), `name="expires_in"`) {
		t.Fatalf("account token page missing content: %d %s", page.Code, page.Body.String())
	}

	csrfCookie, csrfToken, _ := csrfPage(t, application, "/app/account/tokens", ownerLogin.session)

	noCSRF := formPost(application, "/app/account/tokens", url.Values{"name": {"CLI"}}, ownerLogin.session)
	if noCSRF.Code != http.StatusForbidden {
		t.Fatalf("create without CSRF=%d", noCSRF.Code)
	}
	for _, invalid := range []url.Values{
		{"csrf_token": {csrfToken}, "name": {"   "}},
		{"csrf_token": {csrfToken}, "name": {strings.Repeat("a", 101)}},
	} {
		rejected := formPost(application, "/app/account/tokens", invalid, ownerLogin.session, csrfCookie)
		if rejected.Code != http.StatusUnprocessableEntity || !strings.Contains(rejected.Body.String(), `role="alert"`) {
			t.Fatalf("invalid token name accepted: %d", rejected.Code)
		}
	}
	var rejectedCount int
	if err := application.Database.QueryRow(`SELECT COUNT(*) FROM api_tokens`).Scan(&rejectedCount); err != nil || rejectedCount != 0 {
		t.Fatalf("invalid submission created a token: %d %v", rejectedCount, err)
	}

	created := formPost(application, "/app/account/tokens", url.Values{
		"csrf_token": {csrfToken}, "name": {"  CLI tool  "}, "expires_in": {"90"},
	}, ownerLogin.session, csrfCookie)
	if created.Code != http.StatusOK {
		t.Fatalf("create token=%d %s", created.Code, created.Body.String())
	}
	createdBody := created.Body.String()
	match := regexp.MustCompile(`<code>(kby_[A-Za-z0-9_-]{43})</code>`).FindStringSubmatch(createdBody)
	if len(match) != 2 {
		t.Fatalf("plaintext key was not rendered exactly once: %s", createdBody)
	}
	rawKey := match[1]
	for _, expected := range []string{"This key acts with all rights of this account", "only be shown once"} {
		if !strings.Contains(createdBody, expected) {
			t.Fatalf("show-once response missing %q", expected)
		}
	}
	for _, cookie := range created.Result().Cookies() {
		if strings.Contains(cookie.Value, rawKey) {
			t.Fatal("plaintext key leaked into a cookie")
		}
	}
	if cache := created.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("show-once response is cacheable: %q", cache)
	}

	var storedHash, storedPrefix string
	var expiresAt sql.NullString
	if err := application.Database.QueryRow(`SELECT token_hash,token_prefix,expires_at FROM api_tokens WHERE name='CLI tool'`).Scan(&storedHash, &storedPrefix, &expiresAt); err != nil {
		t.Fatalf("read stored token: %v", err)
	}
	if storedHash == rawKey || storedHash != apitoken.Hash(rawKey) {
		t.Fatalf("stored hash is not the SHA-256 of the key: %q", storedHash)
	}
	if storedPrefix != rawKey[:12] || storedPrefix != apitoken.DisplayPrefix(rawKey) {
		t.Fatalf("unexpected stored prefix %q", storedPrefix)
	}
	if !expiresAt.Valid {
		t.Fatal("expires_at was not stored for a 90 day key")
	}
	expires, err := time.Parse(time.RFC3339Nano, expiresAt.String)
	if err != nil {
		t.Fatalf("parse expires_at: %v", err)
	}
	if delta := time.Until(expires); delta < 89*24*time.Hour || delta > 91*24*time.Hour {
		t.Fatalf("unexpected expiry window: %v", delta)
	}
	var rawLeak, auditLeak int
	if err := application.Database.QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE token_hash=? OR token_prefix=? OR public_id=? OR name=?`, rawKey, rawKey, rawKey, rawKey).Scan(&rawLeak); err != nil || rawLeak != 0 {
		t.Fatalf("plaintext key was stored: %d %v", rawLeak, err)
	}
	if err := application.Database.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE metadata_json LIKE ? OR target_id LIKE ?`, "%"+rawKey+"%", "%"+rawKey+"%").Scan(&auditLeak); err != nil || auditLeak != 0 {
		t.Fatalf("plaintext key leaked into audit log: %d %v", auditLeak, err)
	}

	// The listing shows the prefix and never the plaintext key.
	listing := httptest.NewRecorder()
	listingRequest := httptest.NewRequest(http.MethodGet, "/app/account/tokens", nil)
	listingRequest.AddCookie(ownerLogin.session)
	application.Handler.ServeHTTP(listing, listingRequest)
	listingBody := listing.Body.String()
	if !strings.Contains(listingBody, storedPrefix) || strings.Contains(listingBody, rawKey) {
		t.Fatal("token listing leaked the plaintext key or omitted the prefix")
	}
	if !strings.Contains(listingBody, "data-confirm=") {
		t.Fatal("revoke form is missing the confirmation prompt")
	}

	// "never" produces a NULL expiry; unknown selections fall back to 365 days.
	never := formPost(application, "/app/account/tokens", url.Values{
		"csrf_token": {csrfToken}, "name": {"Never expires"}, "expires_in": {"never"},
	}, ownerLogin.session, csrfCookie)
	if never.Code != http.StatusOK {
		t.Fatalf("never-expiring token=%d", never.Code)
	}
	defaulted := formPost(application, "/app/account/tokens", url.Values{
		"csrf_token": {csrfToken}, "name": {"Default expiry"}, "expires_in": {"bogus"},
	}, ownerLogin.session, csrfCookie)
	if defaulted.Code != http.StatusOK {
		t.Fatalf("default-expiry token=%d", defaulted.Code)
	}
	var neverExpires, defaultExpires sql.NullString
	if err := application.Database.QueryRow(`SELECT expires_at FROM api_tokens WHERE name='Never expires'`).Scan(&neverExpires); err != nil || neverExpires.Valid {
		t.Fatalf("never-expiring key stored an expiry: %#v %v", neverExpires, err)
	}
	if err := application.Database.QueryRow(`SELECT expires_at FROM api_tokens WHERE name='Default expiry'`).Scan(&defaultExpires); err != nil || !defaultExpires.Valid {
		t.Fatalf("default-expiring key missing expiry: %#v %v", defaultExpires, err)
	}
	defaultTime, _ := time.Parse(time.RFC3339Nano, defaultExpires.String)
	if delta := time.Until(defaultTime); delta < 364*24*time.Hour || delta > 366*24*time.Hour {
		t.Fatalf("default expiry not 365 days: %v", delta)
	}
	listingRequest = httptest.NewRequest(http.MethodGet, "/app/account/tokens", nil)
	listingRequest.AddCookie(ownerLogin.session)
	listing = httptest.NewRecorder()
	application.Handler.ServeHTTP(listing, listingRequest)
	for _, expected := range []string{"Never expires", "Default expiry", "Active"} {
		if !strings.Contains(listing.Body.String(), expected) {
			t.Fatalf("listing missing %q", expected)
		}
	}

	// Revoke the first key.
	var tokenPublicID, neverPublicID string
	if err := application.Database.QueryRow(`SELECT public_id FROM api_tokens WHERE name='CLI tool'`).Scan(&tokenPublicID); err != nil {
		t.Fatal(err)
	}
	if err := application.Database.QueryRow(`SELECT public_id FROM api_tokens WHERE name='Never expires'`).Scan(&neverPublicID); err != nil {
		t.Fatal(err)
	}
	revoked := formPost(application, "/app/account/tokens/"+tokenPublicID+"/revoke", url.Values{"csrf_token": {csrfToken}}, ownerLogin.session, csrfCookie)
	if revoked.Code != http.StatusSeeOther || revoked.Header().Get("Location") != "/app/account/tokens" {
		t.Fatalf("revoke=%d location=%q", revoked.Code, revoked.Header().Get("Location"))
	}
	var revokedAt sql.NullString
	if err := application.Database.QueryRow(`SELECT revoked_at FROM api_tokens WHERE public_id=?`, tokenPublicID).Scan(&revokedAt); err != nil || !revokedAt.Valid {
		t.Fatalf("token was not revoked in the database: %#v %v", revokedAt, err)
	}
	secondRevoke := formPost(application, "/app/account/tokens/"+tokenPublicID+"/revoke", url.Values{"csrf_token": {csrfToken}}, ownerLogin.session, csrfCookie)
	if secondRevoke.Code != http.StatusSeeOther {
		t.Fatalf("second revoke=%d", secondRevoke.Code)
	}

	// Another user cannot revoke or even discover the owner's key.
	foreign := seedNonOwner(t, application, "tokenforeign", "foreign token long password")
	foreignLogin := login(t, application, foreign.Username, "foreign token long password")
	foreignCSRF, foreignToken, _ := csrfPage(t, application, "/app/account/tokens", foreignLogin.session)
	cross := formPost(application, "/app/account/tokens/"+neverPublicID+"/revoke", url.Values{"csrf_token": {foreignToken}}, foreignLogin.session, foreignCSRF)
	if cross.Code != http.StatusNotFound {
		t.Fatalf("foreign revoke=%d", cross.Code)
	}
	var foreignTouched sql.NullString
	if err := application.Database.QueryRow(`SELECT revoked_at FROM api_tokens WHERE public_id=?`, neverPublicID).Scan(&foreignTouched); err != nil || foreignTouched.Valid {
		t.Fatalf("foreign revoke changed the token: %#v %v", foreignTouched, err)
	}

	// Audit records carry the name and expiry only.
	var createdAudits, revokedAudits int
	if err := application.Database.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='api_token.created' AND target_type='api_token' AND actor_user_id=?`, owner.ID).Scan(&createdAudits); err != nil || createdAudits != 3 {
		t.Fatalf("expected 3 api_token.created audits, got %d (%v)", createdAudits, err)
	}
	if err := application.Database.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='api_token.revoked' AND target_type='api_token' AND target_id=? AND actor_user_id=?`, tokenPublicID, owner.ID).Scan(&revokedAudits); err != nil || revokedAudits != 1 {
		t.Fatalf("expected 1 api_token.revoked audit, got %d (%v)", revokedAudits, err)
	}
	var metadataJSON string
	if err := application.Database.QueryRow(`SELECT metadata_json FROM audit_log WHERE action='api_token.created' AND target_id=?`, tokenPublicID).Scan(&metadataJSON); err != nil {
		t.Fatal(err)
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(metadataJSON), &metadata); err != nil {
		t.Fatalf("decode audit metadata: %v", err)
	}
	if len(metadata) != 2 || metadata["name"] != "CLI tool" {
		t.Fatalf("unexpected audit metadata: %#v", metadata)
	}
	if _, ok := metadata["expires_at"]; !ok {
		t.Fatalf("audit metadata missing expiry: %#v", metadata)
	}

	for _, tc := range []struct{ lang, text string }{{"de", "API-Schlüssel"}, {"es", "Claves API"}} {
		request := httptest.NewRequest(http.MethodGet, "/app/account/tokens?lang="+tc.lang, nil)
		request.AddCookie(ownerLogin.session)
		response := httptest.NewRecorder()
		application.Handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), tc.text) {
			t.Fatalf("token page locale %s missing %q: %d", tc.lang, tc.text, response.Code)
		}
	}
}

func TestAPIAuthenticationAndCookieIsolation(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	owner, password := seedOwner(t, application)
	ctx := context.Background()

	validToken, _ := apiTokenFor(t, application, owner.ID, "valid", "")
	revokedToken, revokedID := apiTokenFor(t, application, owner.ID, "revoked", "")
	expiredToken, _ := apiTokenFor(t, application, owner.ID, "expired", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano))
	disabledUser := seedNonOwner(t, application, "disabledtoken", "disabled token password")
	disabledToken, _ := apiTokenFor(t, application, disabledUser.ID, "disabled", "")
	q := db.NewQuerier(application.Database)
	if _, _, err := q.RevokeAPIToken(ctx, owner.ID, revokedID); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	if _, err := application.Database.Exec(`UPDATE users SET disabled_at=? WHERE id=?`, db.Now(), disabledUser.ID); err != nil {
		t.Fatal(err)
	}
	unknownToken := "kby_" + strings.Repeat("A", 43)
	ownerLogin := login(t, application, owner.Username, password)

	// Valid bearer request returns identity fresh from the database.
	meResponse := apiDo(application, http.MethodGet, "/api/v1/me", "Bearer "+validToken)
	if meResponse.Code != http.StatusOK {
		t.Fatalf("/me with valid key=%d %s", meResponse.Code, meResponse.Body.String())
	}
	if len(meResponse.Result().Cookies()) != 0 {
		t.Fatal("/api/v1/me set cookies")
	}
	var me struct {
		User struct {
			PublicID    string `json:"public_id"`
			Username    string `json:"username"`
			DisplayName string `json:"display_name"`
		} `json:"user"`
		InstanceRoles []string `json:"instance_roles"`
		Organizations []struct {
			PublicID string `json:"public_id"`
			Slug     string `json:"slug"`
			Name     string `json:"name"`
			Role     string `json:"role"`
		} `json:"organizations"`
		ServerTime string `json:"server_time"`
	}
	decodeJSONBody(t, meResponse, &me)
	if me.User.PublicID != owner.PublicID || me.User.Username != "owner" || me.User.DisplayName != "Owner" {
		t.Fatalf("unexpected /me user: %#v", me.User)
	}
	if len(me.InstanceRoles) != 1 || me.InstanceRoles[0] != "instance_owner" {
		t.Fatalf("unexpected instance roles: %#v", me.InstanceRoles)
	}
	if len(me.Organizations) != 1 || me.Organizations[0].PublicID != "org_owner" || me.Organizations[0].Role != "owner" {
		t.Fatalf("unexpected organizations: %#v", me.Organizations)
	}
	if _, err := time.Parse(time.RFC3339, me.ServerTime); err != nil {
		t.Fatalf("server_time is not RFC3339: %q", me.ServerTime)
	}

	// The API never negotiates cookies, even with ?lang=.
	langResponse := apiDo(application, http.MethodGet, "/api/v1/me?lang=de", "Bearer "+validToken)
	if langResponse.Code != http.StatusOK || len(langResponse.Result().Cookies()) != 0 {
		t.Fatalf("language parameter set a cookie on the API: %d %v", langResponse.Code, langResponse.Result().Cookies())
	}

	failures := []struct {
		name          string
		authorization string
		cookies       []*http.Cookie
	}{
		{name: "missing header", authorization: ""},
		{name: "wrong scheme", authorization: "Basic " + validToken},
		{name: "malformed token", authorization: "Bearer not-a-token"},
		{name: "unknown token", authorization: "Bearer " + unknownToken},
		{name: "revoked token", authorization: "Bearer " + revokedToken},
		{name: "expired token", authorization: "Bearer " + expiredToken},
		{name: "disabled user", authorization: "Bearer " + disabledToken},
		{name: "session cookie only", authorization: "", cookies: []*http.Cookie{ownerLogin.session}},
	}
	var referenceBody string
	for _, failure := range failures {
		failure := failure
		t.Run(failure.name, func(t *testing.T) {
			response := apiDo(application, http.MethodGet, "/api/v1/me", failure.authorization, failure.cookies...)
			assertAPIError(t, response, http.StatusUnauthorized, "unauthorized")
			if response.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("missing WWW-Authenticate header: %v", response.Header())
			}
			if referenceBody == "" {
				referenceBody = response.Body.String()
			} else if response.Body.String() != referenceBody {
				t.Fatalf("401 responses are not identical: %q vs %q", response.Body.String(), referenceBody)
			}
		})
	}

	// A cookie on the request does not distract from a valid bearer key.
	mixed := apiDo(application, http.MethodGet, "/api/v1/me", "Bearer "+validToken, ownerLogin.session)
	if mixed.Code != http.StatusOK {
		t.Fatalf("valid bearer with cookie=%d", mixed.Code)
	}

	// A bearer key is not a web login: the session-protected UI still redirects.
	bearerOnWeb := apiDo(application, http.MethodGet, "/app", "Bearer "+validToken)
	if bearerOnWeb.Code != http.StatusSeeOther || bearerOnWeb.Header().Get("Location") != "/login" {
		t.Fatalf("bearer on /app was accepted as login: %d %q", bearerOnWeb.Code, bearerOnWeb.Header().Get("Location"))
	}

	// Unknown API paths and unsupported methods keep the JSON envelope.
	unknown := apiDo(application, http.MethodGet, "/api/v1/unknown", "")
	assertAPIError(t, unknown, http.StatusNotFound, "not_found")
	bare := apiDo(application, http.MethodGet, "/api/v1", "")
	assertAPIError(t, bare, http.StatusNotFound, "not_found")
	unsupported := apiDo(application, http.MethodPost, "/api/v1/me", "Bearer "+validToken)
	if unsupported.Code != http.StatusMethodNotAllowed || unsupported.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("unsupported method=%d %s", unsupported.Code, unsupported.Body.String())
	}
}

func TestAPIPermissionParityWithWebUI(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	instanceOwner, instancePassword := seedOwner(t, application)
	q := db.NewQuerier(application.Database)
	ctx := context.Background()

	alice := seedNonOwner(t, application, "apialice", "alice api password")
	org, err := q.CreateOrganization(ctx, db.CreateOrganizationInput{
		PublicID: "org_api", Slug: "api-org", Name: "API Org", UserID: alice.ID,
		Limits: db.DefaultLimits{MaxOrganizationsPerUser: 1, MaxCampaignsPerOrg: 3, MaxMembersPerOrg: 10, MaxActiveInvitesPerOrg: 10, MaxMonthlyVisitsPerOrg: 1000, MaxMonthlySubmissionsPerOrg: 1000},
	})
	if err != nil {
		t.Fatalf("create organization: %v", err)
	}
	for _, publicID := range []string{"camp_api_one", "camp_api_two"} {
		if _, err := q.CreateCampaign(ctx, db.CreateCampaignInput{
			PublicID: publicID, OrganizationID: org.ID, CreatedBy: alice.ID,
			Name: "Campaign " + publicID, Slug: strings.ReplaceAll(publicID, "_", "-"), Language: "en", PrivacyPreset: "strict",
		}); err != nil {
			t.Fatalf("create campaign %s: %v", publicID, err)
		}
	}
	campaignOne, err := q.GetCampaignByPublicID(ctx, org.PublicID, "camp_api_one")
	if err != nil {
		t.Fatalf("load campaign: %v", err)
	}
	if err := q.CreateFormField(ctx, db.SaveFormFieldInput{PublicID: "field_api", CampaignID: campaignOne.ID, FieldType: "textarea", Label: "Why?"}, alice.ID); err != nil {
		t.Fatalf("create field: %v", err)
	}
	field, err := q.GetFormField(ctx, campaignOne.ID, "field_api")
	if err != nil {
		t.Fatalf("load field: %v", err)
	}
	rawAnswer, _ := json.Marshal("private reason")
	if err := q.CreateSubmission(ctx, db.CreateSubmissionInput{
		PublicID: "sub_api_one", CampaignID: campaignOne.ID, OrgID: org.ID, SubmittedAt: time.Now().UTC(),
		Answers: []db.SubmissionAnswerInput{{FieldID: field.ID, FieldPublicID: field.PublicID, FieldType: field.FieldType, FieldLabelSnapshot: field.Label, ValueJSON: string(rawAnswer)}},
	}); err != nil {
		t.Fatalf("create submission: %v", err)
	}

	members := []struct {
		name   string
		org    string
		role   string
		target *db.Campaign
	}{
		{name: "apibob", org: "member"},
		{name: "apicarol", org: "member", role: "viewer", target: &campaignOne},
		{name: "apidave", org: "member", role: "analyst", target: &campaignOne},
		{name: "apifrank", org: "admin"},
	}
	users := map[string]db.User{alice.Username: alice}
	for _, member := range members {
		user := seedNonOwner(t, application, member.name, member.name+" long password")
		users[member.name] = user
		if _, err := application.Database.Exec(`INSERT INTO organization_members(organization_id,user_id,role,created_at,created_by_user_id) VALUES(?,?,?,?,?)`,
			org.ID, user.ID, member.org, db.Now(), alice.ID); err != nil {
			t.Fatal(err)
		}
		if member.role != "" {
			if err := q.SetCampaignMember(ctx, *member.target, user.PublicID, member.role, alice.ID); err != nil {
				t.Fatalf("set campaign member %s: %v", member.name, err)
			}
		}
	}
	erin := seedNonOwner(t, application, "apierin", "erin api password")
	users["apierin"] = erin

	tokens := map[string]string{}
	for name, user := range users {
		tokens[name], _ = apiTokenFor(t, application, user.ID, name, "")
	}
	tokens["instance_owner"], _ = apiTokenFor(t, application, instanceOwner.ID, "instance", "")

	getJSON := func(t *testing.T, token, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apiDo(application, http.MethodGet, target, "Bearer "+token)
	}

	// /me reports instance roles fresh from the database.
	meAlice := getJSON(t, tokens["apialice"], "/api/v1/me")
	var me struct {
		InstanceRoles []string `json:"instance_roles"`
		Organizations []struct {
			PublicID string `json:"public_id"`
			Role     string `json:"role"`
		} `json:"organizations"`
	}
	decodeJSONBody(t, meAlice, &me)
	if len(me.InstanceRoles) != 0 || len(me.Organizations) != 1 || me.Organizations[0].PublicID != org.PublicID || me.Organizations[0].Role != "owner" {
		t.Fatalf("unexpected alice /me: %#v", me)
	}

	// /orgs returns only actual memberships.
	orgsFor := func(token string) []string {
		response := getJSON(t, token, "/api/v1/orgs")
		if response.Code != http.StatusOK {
			t.Fatalf("/orgs status=%d %s", response.Code, response.Body.String())
		}
		var payload struct {
			Orgs []struct {
				PublicID string `json:"public_id"`
				Slug     string `json:"slug"`
				Name     string `json:"name"`
				Role     string `json:"role"`
			} `json:"orgs"`
		}
		decodeJSONBody(t, response, &payload)
		if payload.Orgs == nil {
			t.Fatal("/orgs returned null instead of an array")
		}
		var ids []string
		for _, item := range payload.Orgs {
			ids = append(ids, item.PublicID+"="+item.Role)
		}
		return ids
	}
	if got := orgsFor(tokens["apialice"]); len(got) != 1 || got[0] != org.PublicID+"=owner" {
		t.Fatalf("alice orgs=%v", got)
	}
	if got := orgsFor(tokens["apierin"]); len(got) != 0 {
		t.Fatalf("outsider orgs=%v", got)
	}
	if got := orgsFor(tokens["instance_owner"]); len(got) != 1 || got[0] != "org_owner=owner" {
		t.Fatalf("instance owner orgs=%v", got)
	}

	type campaignList struct {
		Campaigns []struct {
			PublicID             string  `json:"public_id"`
			OrganizationPublicID string  `json:"organization_public_id"`
			Name                 string  `json:"name"`
			Slug                 string  `json:"slug"`
			Status               string  `json:"status"`
			Role                 string  `json:"role"`
			UnreadCount          int64   `json:"unread_count"`
			SubmissionCount      int64   `json:"submission_count"`
			LastSubmissionAt     *string `json:"last_submission_at"`
		} `json:"campaigns"`
	}
	campaignsFor := func(token, query string) map[string]campaignList {
		response := getJSON(t, token, "/api/v1/campaigns"+query)
		if response.Code != http.StatusOK {
			t.Fatalf("/campaigns status=%d %s", response.Code, response.Body.String())
		}
		var payload campaignList
		decodeJSONBody(t, response, &payload)
		return map[string]campaignList{"result": payload}
	}

	aliceCampaigns := campaignsFor(tokens["apialice"], "")["result"]
	if len(aliceCampaigns.Campaigns) != 2 {
		t.Fatalf("alice campaigns=%#v", aliceCampaigns.Campaigns)
	}
	for _, item := range aliceCampaigns.Campaigns {
		if item.Role != "owner" || item.OrganizationPublicID != org.PublicID || item.Status != "draft" {
			t.Fatalf("unexpected alice campaign item: %#v", item)
		}
		if item.PublicID == "camp_api_one" {
			if item.SubmissionCount != 1 || item.UnreadCount != 1 || item.LastSubmissionAt == nil {
				t.Fatalf("unexpected campaign counters: %#v", item)
			}
		}
	}
	// Org admin sees every campaign of the organization with the implicit owner role.
	frankCampaigns := campaignsFor(tokens["apifrank"], "")["result"]
	if len(frankCampaigns.Campaigns) != 2 {
		t.Fatalf("org admin should see all campaigns: %#v", frankCampaigns.Campaigns)
	}
	for _, item := range frankCampaigns.Campaigns {
		if item.Role != "owner" {
			t.Fatalf("org admin effective role=%q", item.Role)
		}
	}
	// A plain org member without campaign membership sees nothing; explicit
	// campaign members see only their campaign with their explicit role.
	if got := campaignsFor(tokens["apibob"], "")["result"].Campaigns; len(got) != 0 {
		t.Fatalf("plain org member saw campaigns: %#v", got)
	}
	if got := campaignsFor(tokens["apicarol"], "")["result"].Campaigns; len(got) != 1 || got[0].PublicID != "camp_api_one" || got[0].Role != "viewer" {
		t.Fatalf("viewer campaigns=%#v", got)
	}
	if got := campaignsFor(tokens["apidave"], "")["result"].Campaigns; len(got) != 1 || got[0].PublicID != "camp_api_one" || got[0].Role != "analyst" {
		t.Fatalf("analyst campaigns=%#v", got)
	}
	if got := campaignsFor(tokens["apierin"], "")["result"].Campaigns; len(got) != 0 {
		t.Fatalf("outsider saw campaigns: %#v", got)
	}
	if got := campaignsFor(tokens["apialice"], "?org="+org.PublicID)["result"].Campaigns; len(got) != 2 {
		t.Fatalf("org filter lost campaigns: %#v", got)
	}
	if got := campaignsFor(tokens["apialice"], "?org=org_unknown")["result"].Campaigns; len(got) != 0 {
		t.Fatalf("unknown org filter returned campaigns: %#v", got)
	}
	for _, item := range campaignsFor(tokens["instance_owner"], "")["result"].Campaigns {
		if item.OrganizationPublicID == org.PublicID {
			t.Fatal("instance owner without membership saw foreign campaigns")
		}
	}

	responsesURL := "/api/v1/campaigns/" + campaignOne.PublicID + "/responses"
	statsURL := "/api/v1/campaigns/" + campaignOne.PublicID + "/stats"
	allowed := []struct {
		name  string
		token string
	}{
		{name: "org owner", token: tokens["apialice"]},
		{name: "analyst member", token: tokens["apidave"]},
		{name: "org admin", token: tokens["apifrank"]},
	}
	for _, tc := range allowed {
		response := getJSON(t, tc.token, responsesURL)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "private reason") {
			t.Fatalf("%s responses=%d %s", tc.name, response.Code, response.Body.String())
		}
		stats := getJSON(t, tc.token, statsURL)
		if stats.Code != http.StatusOK || !strings.Contains(stats.Body.String(), `"submissions":1`) {
			t.Fatalf("%s stats=%d %s", tc.name, stats.Code, stats.Body.String())
		}
	}
	forbidden := []struct {
		name  string
		token string
	}{
		{name: "campaign viewer", token: tokens["apicarol"]},
	}
	for _, tc := range forbidden {
		assertAPIError(t, getJSON(t, tc.token, responsesURL), http.StatusForbidden, "forbidden")
		assertAPIError(t, getJSON(t, tc.token, statsURL), http.StatusForbidden, "forbidden")
	}
	hidden := []struct {
		name  string
		token string
	}{
		{name: "org member without campaign role", token: tokens["apibob"]},
		{name: "outsider", token: tokens["apierin"]},
		{name: "instance owner without org membership", token: tokens["instance_owner"]},
	}
	for _, tc := range hidden {
		assertAPIError(t, getJSON(t, tc.token, responsesURL), http.StatusNotFound, "not_found")
		assertAPIError(t, getJSON(t, tc.token, statsURL), http.StatusNotFound, "not_found")
	}
	assertAPIError(t, getJSON(t, tokens["apialice"], "/api/v1/campaigns/camp_missing/responses"), http.StatusNotFound, "not_found")

	// The web UI denies the same instance owner on the same private responses.
	instanceLogin := login(t, application, instanceOwner.Username, instancePassword)
	webRequest := httptest.NewRequest(http.MethodGet, "/app/orgs/"+org.PublicID+"/campaigns/"+campaignOne.PublicID+"/responses", nil)
	webRequest.AddCookie(instanceLogin.session)
	webResponse := httptest.NewRecorder()
	application.Handler.ServeHTTP(webResponse, webRequest)
	if webResponse.Code != http.StatusForbidden {
		t.Fatalf("web UI parity: instance owner private responses=%d", webResponse.Code)
	}

	// Reading the response as the owner clears only that user's unread count.
	var submissionID int64
	if err := application.Database.QueryRow(`SELECT id FROM campaign_submissions WHERE public_id='sub_api_one'`).Scan(&submissionID); err != nil {
		t.Fatal(err)
	}
	if err := q.MarkSubmissionRead(ctx, submissionID, alice.ID); err != nil {
		t.Fatalf("mark read: %v", err)
	}
	afterRead := campaignsFor(tokens["apialice"], "")["result"]
	for _, item := range afterRead.Campaigns {
		if item.PublicID == "camp_api_one" && (item.UnreadCount != 0 || item.SubmissionCount != 1) {
			t.Fatalf("unread count did not follow read markers: %#v", item)
		}
	}
	if got := campaignsFor(tokens["apidave"], "")["result"].Campaigns; len(got) != 1 || got[0].UnreadCount != 1 {
		t.Fatalf("analyst unread count should be independent: %#v", got)
	}

	// Disabling the organization hides its campaigns from lists and from
	// direct lookups, so responses and stats answer 404.
	if _, err := application.Database.Exec(`UPDATE organizations SET disabled_at=? WHERE id=?`, db.Now(), org.ID); err != nil {
		t.Fatal(err)
	}
	assertAPIError(t, getJSON(t, tokens["apialice"], responsesURL), http.StatusNotFound, "not_found")
	assertAPIError(t, getJSON(t, tokens["apialice"], statsURL), http.StatusNotFound, "not_found")
	if got := campaignsFor(tokens["apialice"], "")["result"].Campaigns; len(got) != 0 {
		t.Fatalf("disabled organization still lists campaigns: %#v", got)
	}
}

type apiResponseItem struct {
	PublicID            string             `json:"public_id"`
	SubmittedAt         string             `json:"submitted_at"`
	TriageStatus        string             `json:"triage_status"`
	Starred             bool               `json:"starred"`
	HasText             bool               `json:"has_text"`
	Tags                []string           `json:"tags"`
	Assignee            *string            `json:"assignee"`
	HasInstallTokenHash bool               `json:"has_install_token_hash"`
	Answers             []apiAnswerItem    `json:"answers"`
	Context             *map[string]string `json:"context,omitempty"`
}

type apiAnswerItem struct {
	FieldPublicID string `json:"field_public_id"`
	Label         string `json:"label"`
	Type          string `json:"type"`
	Value         any    `json:"value"`
}

type apiResponsesPayload struct {
	Items      []apiResponseItem `json:"items"`
	NextCursor *string           `json:"next_cursor"`
	HasMore    bool              `json:"has_more"`
}

func TestAPIResponsesCursorPaginationAndPrivacyBoundary(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	owner, _ := seedOwner(t, application)
	q := db.NewQuerier(application.Database)
	ctx := context.Background()
	orgs, err := q.ListOrganizationsForUser(ctx, owner.ID)
	if err != nil || len(orgs) != 1 {
		t.Fatalf("load org: %v", err)
	}
	org := orgs[0]
	campaign, err := q.CreateCampaign(ctx, db.CreateCampaignInput{
		PublicID: "camp_api_delta", OrganizationID: org.ID, CreatedBy: owner.ID,
		Name: "Delta", Slug: "delta", Language: "en", PrivacyPreset: "balanced",
	})
	if err != nil {
		t.Fatalf("create campaign: %v", err)
	}
	if err := q.CreateFormField(ctx, db.SaveFormFieldInput{PublicID: "field_why", CampaignID: campaign.ID, FieldType: "textarea", Label: "Why?"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	field, err := q.GetFormField(ctx, campaign.ID, "field_why")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	if err := q.RecordCampaignVisit(ctx, db.RecordVisitInput{
		PublicID: "visit_api", CampaignID: campaign.ID, OrganizationID: org.ID, TokenHash: "install-hash-must-not-leak",
		URLContext: map[string]string{"platform": "chrome"}, CountRaw: true, CountUnique: true, CollectToken: true, CreatedAt: base,
	}); err != nil {
		t.Fatalf("record visit: %v", err)
	}
	type seedSubmission struct {
		publicID string
		at       time.Time
		visit    string
	}
	seeds := []seedSubmission{
		{publicID: "sub_a", at: base},
		{publicID: "sub_b", at: base.Add(time.Minute), visit: "visit_api"},
		{publicID: "sub_c", at: base.Add(time.Minute), visit: "visit_api"},
		{publicID: "sub_d", at: base.Add(time.Minute)},
		{publicID: "sub_e", at: base.Add(2 * time.Minute)},
	}
	for _, seed := range seeds {
		answer, _ := json.Marshal("reason " + seed.publicID)
		if err := q.CreateSubmission(ctx, db.CreateSubmissionInput{
			PublicID: seed.publicID, VisitPublicID: seed.visit, CampaignID: campaign.ID, OrgID: org.ID, SubmittedAt: seed.at,
			Answers: []db.SubmissionAnswerInput{{FieldID: field.ID, FieldPublicID: field.PublicID, FieldType: field.FieldType, FieldLabelSnapshot: field.Label, ValueJSON: string(answer)}},
		}); err != nil {
			t.Fatalf("create submission %s: %v", seed.publicID, err)
		}
	}
	// Workflow state that must be visible (tags, assignee) or hidden (readers, notes).
	if _, err := q.BulkUpdateSubmissions(ctx, campaign, owner.ID, "tag_add", "Billing", db.BulkTarget{PublicIDs: []string{"sub_c"}}); err != nil {
		t.Fatalf("tag: %v", err)
	}
	if _, err := q.BulkUpdateSubmissions(ctx, campaign, owner.ID, "assign", owner.PublicID, db.BulkTarget{PublicIDs: []string{"sub_c"}}); err != nil {
		t.Fatalf("assign: %v", err)
	}
	var subCID int64
	if err := application.Database.QueryRow(`SELECT id FROM campaign_submissions WHERE public_id='sub_c'`).Scan(&subCID); err != nil {
		t.Fatal(err)
	}
	if err := q.MarkSubmissionRead(ctx, subCID, owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Database.Exec(`INSERT INTO campaign_submission_notes(public_id,submission_id,author_user_id,body,created_at) VALUES('note_api',?,?,'internal note must not leak',?)`, subCID, owner.ID, db.Now()); err != nil {
		t.Fatal(err)
	}
	token, _ := apiTokenFor(t, application, owner.ID, "delta", "")
	responsesURL := "/api/v1/campaigns/" + campaign.PublicID + "/responses"

	get := func(t *testing.T, query string) apiResponsesPayload {
		t.Helper()
		response := apiDo(application, http.MethodGet, responsesURL+query, "Bearer "+token)
		if response.Code != http.StatusOK {
			t.Fatalf("responses%s=%d %s", query, response.Code, response.Body.String())
		}
		var payload apiResponsesPayload
		decodeJSONBody(t, response, &payload)
		return payload
	}
	publicIDs := func(items []apiResponseItem) []string {
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.PublicID)
		}
		return out
	}

	expectedOrder := []string{"sub_a", "sub_b", "sub_c", "sub_d", "sub_e"}

	// Full sync starts at the beginning and reports no further pages.
	full := get(t, "")
	if got := publicIDs(full.Items); strings.Join(got, ",") != strings.Join(expectedOrder, ",") {
		t.Fatalf("full sync order=%v want %v", got, expectedOrder)
	}
	if full.HasMore || full.NextCursor != nil {
		t.Fatalf("full sync reported more pages: has_more=%v cursor=%v", full.HasMore, full.NextCursor)
	}

	// Walking pages of two yields every row once, in order, without gaps.
	var walked []string
	cursor := ""
	pages := 0
	for {
		query := "?limit=2"
		if cursor != "" {
			query += "&since=" + url.QueryEscape(cursor)
		}
		page := get(t, query)
		pages++
		if len(page.Items) > 2 {
			t.Fatalf("limit not honoured: %d items", len(page.Items))
		}
		walked = append(walked, publicIDs(page.Items)...)
		if !page.HasMore {
			if page.NextCursor != nil {
				t.Fatalf("final page must not carry a cursor: %q", *page.NextCursor)
			}
			break
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			t.Fatal("page with has_more=true is missing next_cursor")
		}
		cursor = *page.NextCursor
		if pages > 10 {
			t.Fatal("pagination did not terminate")
		}
	}
	if strings.Join(walked, ",") != strings.Join(expectedOrder, ",") {
		t.Fatalf("paged walk=%v want %v", walked, expectedOrder)
	}
	if pages != 3 {
		t.Fatalf("expected 3 pages of 2/2/1, got %d", pages)
	}

	// Limit clamping accepts numeric values in range only.
	if clamped := get(t, "?limit=999"); len(clamped.Items) != 5 || clamped.HasMore {
		t.Fatalf("limit clamping failed: %d items has_more=%v", len(clamped.Items), clamped.HasMore)
	}
	if low := get(t, "?limit=0"); len(low.Items) != 1 || !low.HasMore {
		t.Fatalf("limit below range should clamp to 1: %d items has_more=%v", len(low.Items), low.HasMore)
	}
	future := get(t, "?since="+url.QueryEscape(base64RawURL("2999-01-01T00:00:00Z|1")))
	if len(future.Items) != 0 || future.HasMore || future.Items == nil {
		t.Fatalf("future cursor should yield an empty array: %#v", future)
	}
	for _, invalid := range []string{
		"?since=@@@",
		"?since=" + url.QueryEscape(base64RawURL("nonsense")),
		"?since=" + url.QueryEscape(base64RawURL("2026-12-17T10:00:00Z|abc")),
		"?limit=abc",
		"?limit=1.5",
	} {
		assertAPIError(t, apiDo(application, http.MethodGet, responsesURL+invalid, "Bearer "+token), http.StatusBadRequest, "invalid_request")
	}

	// Privacy boundary: exact key sets and no forbidden values.
	response := apiDo(application, http.MethodGet, responsesURL, "Bearer "+token)
	body := response.Body.String()
	for _, forbidden := range []string{
		`"id"`, `"submission_id"`, `"campaign_id"`, `"read_by"`, `"notes"`, `"ip"`, `"user_agent"`,
		`"install_token_hash"`, `"visit_id"`, `"visit_public_id"`, "install-hash-must-not-leak", "internal note must not leak",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("response body exposed forbidden field/value %q: %s", forbidden, body)
		}
	}
	var rawPayload struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	decodeJSONBody(t, response, &rawPayload)
	if len(rawPayload.Items) != 5 {
		t.Fatalf("expected 5 items, got %d", len(rawPayload.Items))
	}
	allowedKeys := map[string]bool{
		"public_id": true, "submitted_at": true, "triage_status": true, "starred": true, "has_text": true,
		"tags": true, "assignee": true, "has_install_token_hash": true, "answers": true, "context": true,
	}
	for index, rawItem := range rawPayload.Items {
		if len(rawItem) != len(allowedKeys) {
			t.Fatalf("item %d key count=%d keys=%v", index, len(rawItem), rawItem)
		}
		for key := range rawItem {
			if !allowedKeys[key] {
				t.Fatalf("item %d exposed unexpected key %q", index, key)
			}
		}
		var answers []map[string]json.RawMessage
		if err := json.Unmarshal(rawItem["answers"], &answers); err != nil {
			t.Fatalf("decode answers: %v", err)
		}
		for _, answer := range answers {
			if len(answer) != 4 {
				t.Fatalf("answer key set unexpected: %v", answer)
			}
			for _, key := range []string{"field_public_id", "label", "type", "value"} {
				if _, ok := answer[key]; !ok {
					t.Fatalf("answer missing %q: %v", key, answer)
				}
			}
		}
		var rawPublicID string
		if err := json.Unmarshal(rawItem["public_id"], &rawPublicID); err != nil {
			t.Fatalf("decode public_id: %v", err)
		}
		var context map[string]string
		if err := json.Unmarshal(rawItem["context"], &context); err != nil {
			t.Fatalf("context missing for collecting campaign: %v", err)
		}
		if rawPublicID == "sub_b" || rawPublicID == "sub_c" {
			if context["platform"] != "chrome" {
				t.Fatalf("context not exposed for %s: %v", rawPublicID, context)
			}
		} else if len(context) != 0 {
			t.Fatalf("unexpected context on %s: %v", rawPublicID, context)
		}
	}
	var detailed apiResponsesPayload
	decodeJSONBody(t, response, &detailed)
	var itemC *apiResponseItem
	for i := range detailed.Items {
		if detailed.Items[i].PublicID == "sub_c" {
			itemC = &detailed.Items[i]
		}
	}
	if itemC == nil {
		t.Fatal("sub_c missing")
	}
	if len(itemC.Tags) != 1 || itemC.Tags[0] != "Billing" || itemC.Assignee == nil || *itemC.Assignee != "Owner" {
		t.Fatalf("workflow metadata wrong: %#v", itemC)
	}
	if !itemC.HasInstallTokenHash || !itemC.HasText || itemC.TriageStatus != "new" {
		t.Fatalf("flags wrong: %#v", itemC)
	}
	if len(itemC.Answers) != 1 || itemC.Answers[0].Label != "Why?" || itemC.Answers[0].Type != "textarea" || itemC.Answers[0].Value != "reason sub_c" {
		t.Fatalf("answer shape wrong: %#v", itemC.Answers)
	}
	for _, item := range detailed.Items {
		if item.Tags == nil || item.Answers == nil {
			t.Fatalf("arrays must be empty, not null: %#v", item)
		}
		if item.PublicID != "sub_b" && item.PublicID != "sub_c" && item.Assignee != nil {
			t.Fatalf("unexpected assignee on %s", item.PublicID)
		}
	}

	// Strict campaigns never expose URL context, even if a visit row carries it.
	strict, err := q.CreateCampaign(ctx, db.CreateCampaignInput{
		PublicID: "camp_api_strict", OrganizationID: org.ID, CreatedBy: owner.ID,
		Name: "Strict", Slug: "strict-api", Language: "en", PrivacyPreset: "strict",
	})
	if err != nil {
		t.Fatalf("create strict campaign: %v", err)
	}
	if err := q.RecordCampaignVisit(ctx, db.RecordVisitInput{
		PublicID: "visit_strict", CampaignID: strict.ID, OrganizationID: org.ID,
		CountRaw: true, CountUnique: true, CreatedAt: base,
	}); err != nil {
		t.Fatalf("record strict visit: %v", err)
	}
	if _, err := application.Database.Exec(`UPDATE campaign_visits SET context_json=? WHERE public_id='visit_strict'`, `{"platform":"firefox"}`); err != nil {
		t.Fatal(err)
	}
	if err := q.CreateSubmission(ctx, db.CreateSubmissionInput{
		PublicID: "sub_strict", VisitPublicID: "visit_strict", CampaignID: strict.ID, OrgID: org.ID, SubmittedAt: base,
	}); err != nil {
		t.Fatalf("create strict submission: %v", err)
	}
	strictResponse := apiDo(application, http.MethodGet, "/api/v1/campaigns/"+strict.PublicID+"/responses", "Bearer "+token)
	if strictResponse.Code != http.StatusOK {
		t.Fatalf("strict responses=%d %s", strictResponse.Code, strictResponse.Body.String())
	}
	if strings.Contains(strictResponse.Body.String(), `"context"`) || strings.Contains(strictResponse.Body.String(), "firefox") {
		t.Fatalf("strict campaign exposed URL context: %s", strictResponse.Body.String())
	}
	var strictPayload struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	decodeJSONBody(t, strictResponse, &strictPayload)
	if len(strictPayload.Items) != 1 || len(strictPayload.Items[0]) != len(allowedKeys)-1 {
		t.Fatalf("strict item should omit only context: %v", strictPayload.Items)
	}
	if _, ok := strictPayload.Items[0]["context"]; ok {
		t.Fatal("strict item contained context")
	}
}

func base64RawURL(value string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

// TestAPICursorMixedFractionPrecisionOrder guards against Go's RFC3339Nano
// trimming trailing zeros: text order of "...00Z", "...00.5Z", "...00.55Z",
// and "...00.123456789Z" is not chronological, so the delta feed orders and
// filters on a normalized fixed-width key instead.
func TestAPICursorMixedFractionPrecisionOrder(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	owner, _ := seedOwner(t, application)
	q := db.NewQuerier(application.Database)
	ctx := context.Background()
	orgs, err := q.ListOrganizationsForUser(ctx, owner.ID)
	if err != nil || len(orgs) != 1 {
		t.Fatalf("load org: %v", err)
	}
	org := orgs[0]
	campaign, err := q.CreateCampaign(ctx, db.CreateCampaignInput{
		PublicID: "camp_api_precision", OrganizationID: org.ID, CreatedBy: owner.ID,
		Name: "Precision", Slug: "precision", Language: "en", PrivacyPreset: "strict",
	})
	if err != nil {
		t.Fatalf("create campaign: %v", err)
	}
	second := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	seeds := []struct {
		publicID string
		at       time.Time
	}{
		// Insertion order deliberately differs from chronological order.
		{publicID: "sub_half", at: second.Add(500 * time.Millisecond)},
		{publicID: "sub_zero", at: second},
		{publicID: "sub_half5", at: second.Add(550 * time.Millisecond)},
		{publicID: "sub_nanos", at: second.Add(123456789 * time.Nanosecond)},
		{publicID: "sub_next", at: second.Add(time.Second)},
	}
	for _, seed := range seeds {
		if err := q.CreateSubmission(ctx, db.CreateSubmissionInput{
			PublicID: seed.publicID, CampaignID: campaign.ID, OrgID: org.ID, SubmittedAt: seed.at,
		}); err != nil {
			t.Fatalf("create submission %s: %v", seed.publicID, err)
		}
	}
	// One legacy row written before the fixed-width normalization (variable
	// fraction width) must sort correctly next to fixed-width rows.
	if _, err := application.Database.Exec(`INSERT INTO campaign_submissions(public_id,campaign_id,submitted_at,has_text,triage_status,starred) VALUES('sub_legacy',?,'2026-12-18T10:00:00.6Z',0,'new',0)`, campaign.ID); err != nil {
		t.Fatalf("insert legacy submission: %v", err)
	}
	token, _ := apiTokenFor(t, application, owner.ID, "precision", "")
	responsesURL := "/api/v1/campaigns/" + campaign.PublicID + "/responses"
	get := func(t *testing.T, query string) apiResponsesPayload {
		t.Helper()
		response := apiDo(application, http.MethodGet, responsesURL+query, "Bearer "+token)
		if response.Code != http.StatusOK {
			t.Fatalf("responses%s=%d %s", query, response.Code, response.Body.String())
		}
		var payload apiResponsesPayload
		decodeJSONBody(t, response, &payload)
		return payload
	}
	order := func(items []apiResponseItem) []string {
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.PublicID)
		}
		return out
	}
	expected := "sub_zero,sub_nanos,sub_half,sub_half5,sub_legacy,sub_next"

	full := get(t, "")
	if got := strings.Join(order(full.Items), ","); got != expected {
		t.Fatalf("chronological order wrong: %s want %s", got, expected)
	}
	// New rows are written in the fixed-width layout (30 chars, 9 fraction
	// digits), so plain text order is chronological.
	var storedHalf, storedHalf5, storedZero string
	if err := application.Database.QueryRow(`SELECT
		(SELECT submitted_at FROM campaign_submissions WHERE public_id='sub_half'),
		(SELECT submitted_at FROM campaign_submissions WHERE public_id='sub_half5'),
		(SELECT submitted_at FROM campaign_submissions WHERE public_id='sub_zero')`).Scan(&storedHalf, &storedHalf5, &storedZero); err != nil {
		t.Fatal(err)
	}
	if storedHalf != "2026-12-18T10:00:00.500000000Z" || storedHalf5 != "2026-12-18T10:00:00.550000000Z" || storedZero != "2026-12-18T10:00:00.000000000Z" {
		t.Fatalf("unexpected stored timestamps: %q %q %q", storedHalf, storedHalf5, storedZero)
	}

	// Walking page by page (limit=1) yields the same chronological order and
	// never skips the later ".55Z" row behind the ".5Z" cursor.
	var walked []string
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		query := "?limit=1"
		if cursor != "" {
			query += "&since=" + url.QueryEscape(cursor)
		}
		page := get(t, query)
		walked = append(walked, order(page.Items)...)
		if !page.HasMore {
			if page.NextCursor != nil {
				t.Fatalf("final page carried a cursor")
			}
			break
		}
		cursor = *page.NextCursor
	}
	if got := strings.Join(walked, ","); got != expected {
		t.Fatalf("paged order wrong: %s want %s", got, expected)
	}

	var halfID int64
	if err := application.Database.QueryRow(`SELECT id FROM campaign_submissions WHERE public_id='sub_half'`).Scan(&halfID); err != nil {
		t.Fatal(err)
	}
	for _, cursorValue := range []string{
		"2026-12-18T10:00:00.5Z|" + strconv.FormatInt(halfID, 10),
		"2026-12-18T12:00:00.5+02:00|" + strconv.FormatInt(halfID, 10),
		"2026-12-18T10:00:00.500000000Z|" + strconv.FormatInt(halfID, 10),
	} {
		after := get(t, "?since="+url.QueryEscape(base64RawURL(cursorValue)))
		if got := strings.Join(order(after.Items), ","); got != "sub_half5,sub_legacy,sub_next" {
			t.Fatalf("cursor %q returned %s", cursorValue, got)
		}
	}
}

func TestAPIRateLimitsAndFailureBudget(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	owner, _ := seedOwner(t, application)
	token, _ := apiTokenFor(t, application, owner.ID, "ratelimited", "")

	for i := 0; i < 120; i++ {
		response := apiDo(application, http.MethodGet, "/api/v1/me", "Bearer "+token)
		if response.Code != http.StatusOK {
			t.Fatalf("request %d unexpectedly failed: %d %s", i+1, response.Code, response.Body.String())
		}
	}
	limited := apiDo(application, http.MethodGet, "/api/v1/me", "Bearer "+token)
	assertAPIError(t, limited, http.StatusTooManyRequests, "rate_limited")
	if limited.Header().Get("Retry-After") != "60" {
		t.Fatalf("missing Retry-After header: %v", limited.Header())
	}

	// Failed authentications are limited separately per client IP.
	failureApp := testApp(t)
	failureOwner, _ := seedOwner(t, failureApp)
	failureToken, _ := apiTokenFor(t, failureApp, failureOwner.ID, "valid-after-failures", "")
	bogus := "Bearer kby_" + strings.Repeat("B", 43)
	for i := 0; i < 10; i++ {
		response := apiDo(failureApp, http.MethodGet, "/api/v1/me", bogus)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d should be 401, got %d", i+1, response.Code)
		}
	}
	blocked := apiDo(failureApp, http.MethodGet, "/api/v1/me", bogus)
	assertAPIError(t, blocked, http.StatusTooManyRequests, "rate_limited")
	if blocked.Header().Get("Retry-After") != "60" || !strings.Contains(blocked.Body.String(), "rate_limited") {
		t.Fatalf("unexpected failure limit response: %d %s", blocked.Code, blocked.Body.String())
	}
	// While the IP budget is exhausted, even a valid key is rejected before
	// any token lookup happens.
	blockedValid := apiDo(failureApp, http.MethodGet, "/api/v1/me", "Bearer "+failureToken)
	assertAPIError(t, blockedValid, http.StatusTooManyRequests, "rate_limited")
}

func TestAPIStatsRangeOverviewTrendAndFields(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	owner, _, campaign := seedActivePublicCampaign(t, application, "camp_api_stats", "api-stats", "en")
	q := db.NewQuerier(application.Database)
	ctx := context.Background()
	orgs, err := q.ListOrganizationsForUser(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	org := orgs[0]
	if err := q.CreateFormField(ctx, db.SaveFormFieldInput{PublicID: "field_stats", CampaignID: campaign.ID, FieldType: "textarea", Label: "What broke?"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	field, err := q.GetFormField(ctx, campaign.ID, "field_stats")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := q.RecordCampaignVisit(ctx, db.RecordVisitInput{
		PublicID: "visit_stats", CampaignID: campaign.ID, OrganizationID: org.ID,
		TokenHash: "stats-token-hash", CountRaw: true, CountUnique: true, CollectToken: true, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal("sync failed")
	if err := q.CreateSubmission(ctx, db.CreateSubmissionInput{
		PublicID: "sub_stats", VisitPublicID: "visit_stats", CampaignID: campaign.ID, OrgID: org.ID, SubmittedAt: now,
		Answers: []db.SubmissionAnswerInput{{FieldID: field.ID, FieldPublicID: field.PublicID, FieldType: field.FieldType, FieldLabelSnapshot: field.Label, ValueJSON: string(raw)}},
	}); err != nil {
		t.Fatal(err)
	}
	token, _ := apiTokenFor(t, application, owner.ID, "stats", "")
	statsURL := "/api/v1/campaigns/" + campaign.PublicID + "/stats"

	type statsPayload struct {
		Range    string `json:"range"`
		Overview struct {
			RawVisits               int64   `json:"raw_visits"`
			UniqueVisits            int64   `json:"unique_visits"`
			CurrentMonthVisits      int64   `json:"current_month_visits"`
			LatestVisitAt           *string `json:"latest_visit_at"`
			Submissions             int64   `json:"submissions"`
			CurrentMonthSubmissions int64   `json:"current_month_submissions"`
			LatestSubmissionAt      *string `json:"latest_submission_at"`
		} `json:"overview"`
		Trend []struct {
			Day          string `json:"day"`
			RawVisits    int64  `json:"raw_visits"`
			UniqueVisits int64  `json:"unique_visits"`
			Submissions  int64  `json:"submissions"`
		} `json:"trend"`
		Fields []struct {
			PublicID        string  `json:"public_id"`
			FieldType       string  `json:"field_type"`
			Label           string  `json:"label"`
			Archived        bool    `json:"archived"`
			Answered        int64   `json:"answered"`
			Skipped         int64   `json:"skipped"`
			TotalSelections int64   `json:"total_selections"`
			Average         float64 `json:"average"`
			Values          []struct {
				Value      string  `json:"value"`
				Label      string  `json:"label"`
				Count      int64   `json:"count"`
				Percentage float64 `json:"percentage"`
			} `json:"values"`
		} `json:"fields"`
	}

	for _, tc := range []struct {
		query string
		want  string
	}{
		{query: "", want: "30d"},
		{query: "?range=7d", want: "7d"},
		{query: "?range=30d", want: "30d"},
		{query: "?range=90d", want: "90d"},
		{query: "?range=all", want: "all"},
		{query: "?range=bogus", want: "30d"},
	} {
		response := apiDo(application, http.MethodGet, statsURL+tc.query, "Bearer "+token)
		if response.Code != http.StatusOK {
			t.Fatalf("stats%s=%d %s", tc.query, response.Code, response.Body.String())
		}
		var payload statsPayload
		decodeJSONBody(t, response, &payload)
		if payload.Range != tc.want {
			t.Fatalf("range%s=%q want %q", tc.query, payload.Range, tc.want)
		}
		if payload.Overview.RawVisits != 1 || payload.Overview.UniqueVisits != 1 || payload.Overview.Submissions != 1 || payload.Overview.CurrentMonthVisits != 1 {
			t.Fatalf("overview counters wrong for %q: %#v", tc.query, payload.Overview)
		}
		if payload.Overview.LatestVisitAt == nil || payload.Overview.LatestSubmissionAt == nil {
			t.Fatalf("latest timestamps missing for %q: %#v", tc.query, payload.Overview)
		}
		if len(payload.Trend) == 0 {
			t.Fatalf("trend is empty for %q", tc.query)
		}
		last := payload.Trend[len(payload.Trend)-1]
		if last.Day != now.Format("2006-01-02") || last.Submissions != 1 || last.RawVisits != 1 {
			t.Fatalf("trend point wrong for %q: %#v", tc.query, last)
		}
		if len(payload.Fields) != 1 {
			t.Fatalf("fields summary wrong for %q: %#v", tc.query, payload.Fields)
		}
		summary := payload.Fields[0]
		if summary.PublicID != "field_stats" || summary.FieldType != "textarea" || summary.Label != "What broke?" || summary.Answered != 1 || summary.Skipped != 0 || summary.Values == nil {
			t.Fatalf("field summary wrong for %q: %#v", tc.query, summary)
		}
	}
}

func TestAPILastUsedThrottleAndNoAuditOnReads(t *testing.T) {
	t.Parallel()
	application := testApp(t)
	owner, _ := seedOwner(t, application)
	token, tokenPublicID := apiTokenFor(t, application, owner.ID, "throttle", "")

	var auditBefore, auditAfter int
	if err := application.Database.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&auditBefore); err != nil {
		t.Fatal(err)
	}
	first := apiDo(application, http.MethodGet, "/api/v1/me", "Bearer "+token)
	if first.Code != http.StatusOK {
		t.Fatalf("/me=%d", first.Code)
	}
	var lastUsed sql.NullString
	if err := application.Database.QueryRow(`SELECT last_used_at FROM api_tokens WHERE public_id=?`, tokenPublicID).Scan(&lastUsed); err != nil || !lastUsed.Valid {
		t.Fatalf("last_used_at was not written on first use: %#v %v", lastUsed, err)
	}
	// A second request inside the throttle interval must not write again.
	if _, err := application.Database.Exec(`UPDATE api_tokens SET last_used_at='2001-01-01T00:00:00Z' WHERE public_id=?`, tokenPublicID); err != nil {
		t.Fatal(err)
	}
	second := apiDo(application, http.MethodGet, "/api/v1/me", "Bearer "+token)
	if second.Code != http.StatusOK {
		t.Fatalf("second /me=%d", second.Code)
	}
	var throttled sql.NullString
	if err := application.Database.QueryRow(`SELECT last_used_at FROM api_tokens WHERE public_id=?`, tokenPublicID).Scan(&throttled); err != nil || throttled.String != "2001-01-01T00:00:00Z" {
		t.Fatalf("last_used_at was rewritten inside the throttle interval: %#v %v", throttled, err)
	}
	if err := application.Database.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&auditAfter); err != nil {
		t.Fatal(err)
	}
	if auditBefore != auditAfter {
		t.Fatalf("API reads created audit events: before=%d after=%d", auditBefore, auditAfter)
	}

	// Revocation takes effect immediately.
	if _, _, err := db.NewQuerier(application.Database).RevokeAPIToken(context.Background(), owner.ID, tokenPublicID); err != nil {
		t.Fatal(err)
	}
	assertAPIError(t, apiDo(application, http.MethodGet, "/api/v1/me", "Bearer "+token), http.StatusUnauthorized, "unauthorized")
}
