package api

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCursorEncodeDecode(t *testing.T) {
	t.Parallel()
	const timestamp = "2026-12-17T10:11:12.123456789Z"
	cursor := encodeCursor(timestamp, 42)
	gotTime, gotID, err := decodeCursor(cursor)
	if err != nil || gotTime != timestamp || gotID != 42 {
		t.Fatalf("round trip failed: %q %d %v", gotTime, gotID, err)
	}
	tests := []struct {
		name   string
		cursor string
	}{
		{name: "not base64", cursor: "!!!not-base64!!!"},
		{name: "padded", cursor: base64.URLEncoding.EncodeToString([]byte("2026-12-17T10:11:12Z|1"))},
		{name: "no separator", cursor: base64.RawURLEncoding.EncodeToString([]byte("abc"))},
		{name: "empty timestamp", cursor: base64.RawURLEncoding.EncodeToString([]byte("|5"))},
		{name: "empty id", cursor: base64.RawURLEncoding.EncodeToString([]byte("2026-12-17T10:11:12Z|"))},
		{name: "non numeric id", cursor: base64.RawURLEncoding.EncodeToString([]byte("2026-12-17T10:11:12Z|abc"))},
		{name: "zero id", cursor: base64.RawURLEncoding.EncodeToString([]byte("2026-12-17T10:11:12Z|0"))},
		{name: "negative id", cursor: base64.RawURLEncoding.EncodeToString([]byte("2026-12-17T10:11:12Z|-3"))},
		{name: "bad timestamp", cursor: base64.RawURLEncoding.EncodeToString([]byte("not-a-time|5"))},
		{name: "sql injection timestamp", cursor: base64.RawURLEncoding.EncodeToString([]byte("2026-12-17' OR 1=1|5"))},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := decodeCursor(test.cursor); err == nil {
				t.Fatalf("expected invalid cursor error for %q", test.cursor)
			}
		})
	}

	// Offsets and trimmed fractions normalize to a fixed-width UTC timestamp.
	normalized := []struct {
		name     string
		cursor   string
		wantTime string
		wantID   int64
	}{
		{name: "offset", cursor: base64.RawURLEncoding.EncodeToString([]byte("2026-12-17T12:11:12.5+02:00|7")), wantTime: "2026-12-17T10:11:12.500000000Z", wantID: 7},
		{name: "trimmed fraction", cursor: base64.RawURLEncoding.EncodeToString([]byte("2026-12-17T10:11:12.5Z|1")), wantTime: "2026-12-17T10:11:12.500000000Z", wantID: 1},
		{name: "whole second", cursor: base64.RawURLEncoding.EncodeToString([]byte("2026-12-17T10:11:12Z|2")), wantTime: "2026-12-17T10:11:12.000000000Z", wantID: 2},
	}
	for _, test := range normalized {
		test := test
		t.Run(test.name, func(t *testing.T) {
			gotTime, gotID, err := decodeCursor(test.cursor)
			if err != nil || gotTime != test.wantTime || gotID != test.wantID {
				t.Fatalf("decodeCursor=%q,%d,%v want %q,%d", gotTime, gotID, err, test.wantTime, test.wantID)
			}
		})
	}
}

func TestParseLimit(t *testing.T) {
	t.Parallel()
	valid := []struct {
		value string
		want  int
	}{
		{value: "", want: 100},
		{value: "1", want: 1},
		{value: "100", want: 100},
		{value: "200", want: 200},
		{value: "0", want: 1},
		{value: "-5", want: 1},
		{value: "500", want: 200},
	}
	for _, test := range valid {
		got, err := parseLimit(test.value)
		if err != nil || got != test.want {
			t.Fatalf("parseLimit(%q)=%d,%v want %d", test.value, got, err, test.want)
		}
	}
	for _, invalid := range []string{"abc", "1.5", "100x", "1e3"} {
		if _, err := parseLimit(invalid); err == nil {
			t.Fatalf("parseLimit(%q) should fail", invalid)
		}
	}
}

func TestAPIAnalyticsRange(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 15, 30, 0, 0, time.UTC)
	tests := []struct {
		value     string
		wantKey   string
		wantStart string
	}{
		{value: "7d", wantKey: "7d", wantStart: "2026-12-11T00:00:00Z"},
		{value: "30d", wantKey: "30d", wantStart: "2026-11-18T00:00:00Z"},
		{value: "90d", wantKey: "90d", wantStart: "2026-09-19T00:00:00Z"},
		{value: "all", wantKey: "all"},
		{value: "", wantKey: "30d", wantStart: "2026-11-18T00:00:00Z"},
		{value: "bogus", wantKey: "30d", wantStart: "2026-11-18T00:00:00Z"},
	}
	for _, test := range tests {
		key, start := apiAnalyticsRange(test.value, now)
		if key != test.wantKey {
			t.Fatalf("range(%q) key=%q want %q", test.value, key, test.wantKey)
		}
		if test.wantStart == "" {
			if start != nil {
				t.Fatalf("range(%q) should start at nil", test.value)
			}
			continue
		}
		if start == nil || start.Format(time.RFC3339) != test.wantStart {
			t.Fatalf("range(%q) start=%v want %s", test.value, start, test.wantStart)
		}
	}
}

func TestBearerTokenParsing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		header string
		token  string
		ok     bool
	}{
		{header: "Bearer kby_abc", token: "kby_abc", ok: true},
		{header: "bearer kby_abc", token: "kby_abc", ok: true},
		{header: "BEARER kby_abc", token: "kby_abc", ok: true},
		{header: "", ok: false},
		{header: "Bearer", ok: false},
		{header: "Bearer ", ok: false},
		{header: "Basic kby_abc", ok: false},
		{header: "Bearer kby_abc extra", ok: false},
		{header: "kby_abc", ok: false},
	}
	for _, test := range tests {
		token, ok := bearerToken(test.header)
		if ok != test.ok || token != test.token {
			t.Fatalf("bearerToken(%q)=(%q,%v) want (%q,%v)", test.header, token, ok, test.token, test.ok)
		}
	}
}

func TestTokenExpired(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		expiresAt sql.NullString
		expired   bool
	}{
		{name: "never expires", expiresAt: sql.NullString{}, expired: false},
		{name: "future", expiresAt: sql.NullString{String: "2026-12-18T00:00:00Z", Valid: true}, expired: false},
		{name: "past", expiresAt: sql.NullString{String: "2026-12-17T11:59:59Z", Valid: true}, expired: true},
		{name: "exact now", expiresAt: sql.NullString{String: "2026-12-17T12:00:00Z", Valid: true}, expired: true},
		{name: "unparsable denies", expiresAt: sql.NullString{String: "not-a-time", Valid: true}, expired: true},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			if got := tokenExpired(test.expiresAt, now); got != test.expired {
				t.Fatalf("tokenExpired=%v want %v", got, test.expired)
			}
		})
	}
}

func TestShouldTouchThrottlesLastUsedWrites(t *testing.T) {
	t.Parallel()
	authenticator := NewAuthenticator(nil, nil)
	start := time.Now()
	if !authenticator.shouldTouch("tok_a", start) {
		t.Fatal("first use should write last_used_at")
	}
	if authenticator.shouldTouch("tok_a", start.Add(30*time.Minute)) {
		t.Fatal("second use inside the interval must not write")
	}
	if !authenticator.shouldTouch("tok_b", start.Add(30*time.Minute)) {
		t.Fatal("other keys are tracked independently")
	}
	if !authenticator.shouldTouch("tok_a", start.Add(61*time.Minute)) {
		t.Fatal("use after the interval should write again")
	}
	// A failed write is retried on the next request instead of being suppressed.
	if !authenticator.shouldTouch("tok_c", start) {
		t.Fatal("first use of tok_c should return true")
	}
	authenticator.forgetTouch("tok_c")
	if !authenticator.shouldTouch("tok_c", start.Add(time.Second)) {
		t.Fatal("forgot touch should be retried")
	}
}

func TestRecovererReturnsJSONEnvelope(t *testing.T) {
	t.Parallel()
	handler := Recoverer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("panic status=%d", recorder.Code)
	}
	if recorder.Header().Get("Content-Type") != "application/json; charset=utf-8" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("panic headers=%v", recorder.Header())
	}
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil || envelope.Error.Code != "internal" {
		t.Fatalf("panic body=%s err=%v", recorder.Body.String(), err)
	}
}

func TestErrorEnvelopeShape(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	writeUnauthorized(recorder)
	if recorder.Code != 401 || recorder.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("unexpected 401 response: %d %v", recorder.Code, recorder.Header())
	}
	if recorder.Header().Get("Content-Type") != "application/json; charset=utf-8" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected headers: %v", recorder.Header())
	}
	body := recorder.Body.String()
	if body != "{\"error\":{\"code\":\"unauthorized\",\"message\":\"Authentication required.\"}}\n" {
		t.Fatalf("unexpected error body: %s", body)
	}
	rateLimited := httptest.NewRecorder()
	writeRateLimited(rateLimited)
	if rateLimited.Code != 429 || rateLimited.Header().Get("Retry-After") != "60" {
		t.Fatalf("unexpected 429 response: %d %v", rateLimited.Code, rateLimited.Header())
	}
}
