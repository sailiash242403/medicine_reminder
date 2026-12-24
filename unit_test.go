package main

// The tests in this file need NO database. Plain `go test` runs them, and the
// database tests in api_test.go skip themselves unless TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// ======================================================================
// Shared test helpers (also used by api_test.go)
// ======================================================================

type sentSMS struct{ Mobile, Message string }

// captureSender records every SMS instead of sending it.
type captureSender struct {
	mu   sync.Mutex
	msgs []sentSMS
	fail bool
}

func (c *captureSender) Send(_ context.Context, mobile, message string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail {
		return errors.New("simulated SMS failure")
	}
	c.msgs = append(c.msgs, sentSMS{mobile, message})
	return nil
}

func (c *captureSender) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.msgs)
}

func (c *captureSender) setFail(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail = v
}

// lastTo returns the most recent message sent to a mobile number ("" if none).
func (c *captureSender) lastTo(mobile string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.msgs) - 1; i >= 0; i-- {
		if c.msgs[i].Mobile == mobile {
			return c.msgs[i].Message
		}
	}
	return ""
}

var sixDigits = regexp.MustCompile(`\b[0-9]{6}\b`)

// testLimiters returns limiters so generous they never trigger.
func testLimiters() Limiters {
	gen := func() *IPLimiter { return NewIPLimiter(time.Millisecond, 100000) }
	return Limiters{OTP: gen(), Verify: gen(), Login: gen(), API: gen(), Search: gen()}
}

// newNoDBHandler builds the real router with a nil store. Only requests that
// are rejected BEFORE touching the database may be sent to it.
func newNoDBHandler() http.Handler {
	app := &App{sms: &captureSender{}, secret: []byte("test-secret")}
	return app.routes(testLimiters())
}

func doRequest(h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errorOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("response is not an error JSON: %q", rec.Body.String())
	}
	return e.Error
}

// ======================================================================
// Pure function tests
// ======================================================================

func TestNormalizeMobile(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{"9876543210", "9876543210", true},
		{"+91 98765 43210", "9876543210", true},
		{"+919876543210", "9876543210", true},
		{"919876543210", "9876543210", true},
		{"09876543210", "9876543210", true},
		{"98765-43210", "9876543210", true},
		{"(98765) 43210", "9876543210", true},
		{"6000000000", "6000000000", true},
		{"5876543210", "", false}, // must start with 6-9
		{"12345", "", false},
		{"98765432100", "", false}, // 11 digits
		{"abcdefghij", "", false},
		{"", "", false},
	}
	for _, tc := range tests {
		got, err := normalizeMobile(tc.in)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("normalizeMobile(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("normalizeMobile(%q) = %q; want an error", tc.in, got)
		}
	}
}

func TestValidatePassword(t *testing.T) {
	tests := []struct {
		name string
		pw   string
		ok   bool
	}{
		{"valid", "Secret@123", true},
		{"valid, exactly 8 chars", "short1A!", true},
		{"valid, exactly 72 chars", strings.Repeat("Aa1!", 18), true},
		{"no uppercase", "alllowercase1!", false},
		{"no lowercase", "ALLUPPERCASE1!", false},
		{"no digit", "NoDigits@@@@", false},
		{"no special character", "NoSpecial1234", false},
		{"too short", "Ab1!", false},
		{"too long (73 chars)", strings.Repeat("Aa1!", 18) + "A", false},
		{"empty", "", false},
	}
	for _, tc := range tests {
		err := validatePassword(tc.pw)
		if tc.ok && err != nil {
			t.Errorf("%s: unexpected error: %v", tc.name, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: expected an error", tc.name)
		}
	}
}

func TestValidateMedicineName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"plain", "Paracetamol", "Paracetamol", true},
		{"trims and collapses spaces", "  Paracetamol   500mg  ", "Paracetamol 500mg", true},
		{"unicode", "पैरासिटामोल", "पैरासिटामोल", true},
		{"100 characters", strings.Repeat("a", 100), strings.Repeat("a", 100), true},
		{"empty", "", "", false},
		{"only spaces", "    ", "", false},
		{"101 characters", strings.Repeat("a", 101), "", false},
		{"control character", "bad\x00name", "", false},
	}
	for _, tc := range tests {
		got, err := validateMedicineName(tc.in)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("%s: got %q, %v; want %q", tc.name, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: expected an error, got %q", tc.name, got)
		}
	}
}

func TestValidateNote(t *testing.T) {
	if got, err := validateNote(""); err != nil || got != "" {
		t.Errorf("empty note should be allowed, got %q, %v", got, err)
	}
	if got, err := validateNote("  after   food "); err != nil || got != "after food" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := validateNote(strings.Repeat("n", 100)); err != nil {
		t.Errorf("100 chars should be allowed: %v", err)
	}
	if _, err := validateNote(strings.Repeat("n", 101)); err == nil {
		t.Error("101 chars should be rejected")
	}
	if _, err := validateNote("bad\x07note"); err == nil {
		t.Error("control characters should be rejected")
	}
}

func TestGenerateOTP(t *testing.T) {
	for i := 0; i < 200; i++ {
		code, err := generateOTP()
		if err != nil {
			t.Fatal(err)
		}
		if !otpRe.MatchString(code) {
			t.Fatalf("OTP %q is not 6 digits", code)
		}
	}
}

func TestHashOTP(t *testing.T) {
	secret := []byte("secret")
	base := hashOTP(secret, "9876543210", "123456")

	if len(base) != 64 {
		t.Errorf("expected 64 hex characters, got %d", len(base))
	}
	if base != hashOTP(secret, "9876543210", "123456") {
		t.Error("hash must be deterministic")
	}
	if base == hashOTP(secret, "9876543210", "123457") {
		t.Error("different code must give a different hash")
	}
	if base == hashOTP(secret, "9876543211", "123456") {
		t.Error("different mobile must give a different hash")
	}
	if base == hashOTP([]byte("other"), "9876543210", "123456") {
		t.Error("different secret must give a different hash")
	}
}

func TestNewTokenAndHashToken(t *testing.T) {
	t1, h1, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	t2, h2, _ := newToken()

	if t1 == t2 || h1 == h2 {
		t.Error("tokens must be unique")
	}
	if len(t1) < 43 { // 32 random bytes, base64 without padding
		t.Errorf("token too short: %d chars", len(t1))
	}
	if h1 != hashToken(t1) {
		t.Error("returned hash must equal hashToken(token)")
	}
	if h1 == t1 {
		t.Error("stored hash must differ from the token")
	}
}

func TestDaysMask(t *testing.T) {
	if got := daysToMask([]int{0, 6}); got != 65 {
		t.Errorf("daysToMask([0 6]) = %d, want 65", got)
	}
	if got := maskToDays(65); !reflect.DeepEqual(got, []int{0, 6}) {
		t.Errorf("maskToDays(65) = %v", got)
	}
	if got := daysToMask([]int{1, 1, 1}); got != 2 {
		t.Errorf("duplicates should collapse, got %d", got)
	}
	all := []int{0, 1, 2, 3, 4, 5, 6}
	if got := daysToMask(all); got != 127 {
		t.Errorf("all days = %d, want 127", got)
	}
	if got := maskToDays(127); !reflect.DeepEqual(got, all) {
		t.Errorf("maskToDays(127) = %v", got)
	}
}

func TestFmtMinute(t *testing.T) {
	for in, want := range map[int]string{0: "00:00", 485: "08:05", 720: "12:00", 1439: "23:59"} {
		if got := fmtMinute(in); got != want {
			t.Errorf("fmtMinute(%d) = %q, want %q", in, got, want)
		}
	}
}

// ======================================================================
// Rate limiter
// ======================================================================

func TestIPLimiter_BurstThenBlocks(t *testing.T) {
	l := NewIPLimiter(time.Hour, 3) // 3 requests, then practically no refill
	h := l.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	send := func(addr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec
	}

	for i := 1; i <= 3; i++ {
		if rec := send("203.0.113.1:1111"); rec.Code != http.StatusOK {
			t.Fatalf("request %d: got %d, want 200", i, rec.Code)
		}
	}
	rec := send("203.0.113.1:2222") // same IP, different port
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("4th request: got %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 response should carry a Retry-After header")
	}
	if rec := send("203.0.113.2:1111"); rec.Code != http.StatusOK {
		t.Errorf("a different IP must have its own bucket, got %d", rec.Code)
	}
}

func TestClientIP(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "203.0.113.9:4321"
	if got := clientIP(req); got != "203.0.113.9" {
		t.Errorf("got %q", got)
	}
	req.RemoteAddr = "not-an-address"
	if got := clientIP(req); got != "not-an-address" {
		t.Errorf("got %q", got)
	}
}

// ======================================================================
// Handler tests that are rejected before the database is reached
// ======================================================================

func TestHandlers_MethodNotAllowed(t *testing.T) {
	h := newNoDBHandler()
	for _, path := range []string{"/register/request-otp", "/register/verify", "/api/login"} {
		rec := doRequest(h, "GET", path, "", nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: got %d, want 405", path, rec.Code)
		}
	}
}

func TestRequestOTP_InputValidation(t *testing.T) {
	h := newNoDBHandler()
	tests := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{"malformed JSON", `{bad`, "invalid JSON"},
		{"unknown field", `{"mobile":"9876543210","extra":1}`, "invalid JSON"},
		{"invalid mobile", `{"mobile":"123"}`, "invalid mobile"},
		{"missing mobile", `{}`, "invalid mobile"},
	}
	for _, tc := range tests {
		rec := doRequest(h, "POST", "/register/request-otp", tc.body, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", tc.name, rec.Code)
		}
		if msg := errorOf(t, rec); !strings.Contains(msg, tc.wantMsg) {
			t.Errorf("%s: error %q should contain %q", tc.name, msg, tc.wantMsg)
		}
	}
}

func TestVerify_InputValidation(t *testing.T) {
	h := newNoDBHandler()
	tests := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{"invalid mobile",
			`{"mobile":"123","otp":"123456","password":"Secret@123","confirm_password":"Secret@123"}`,
			"invalid mobile"},
		{"OTP with letters",
			`{"mobile":"9876543210","otp":"12ab56","password":"Secret@123","confirm_password":"Secret@123"}`,
			"OTP must be 6 digits"},
		{"OTP too short",
			`{"mobile":"9876543210","otp":"123","password":"Secret@123","confirm_password":"Secret@123"}`,
			"OTP must be 6 digits"},
		{"weak password",
			`{"mobile":"9876543210","otp":"123456","password":"password","confirm_password":"password"}`,
			"password must"},
		{"passwords differ",
			`{"mobile":"9876543210","otp":"123456","password":"Secret@123","confirm_password":"Secret@124"}`,
			"do not match"},
		{"malformed JSON", `nope`, "invalid JSON"},
	}
	for _, tc := range tests {
		rec := doRequest(h, "POST", "/register/verify", tc.body, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", tc.name, rec.Code)
		}
		if msg := errorOf(t, rec); !strings.Contains(msg, tc.wantMsg) {
			t.Errorf("%s: error %q should contain %q", tc.name, msg, tc.wantMsg)
		}
	}
}

func TestLogin_BadInputGetsGenericUnauthorized(t *testing.T) {
	h := newNoDBHandler()
	bodies := map[string]string{
		"invalid mobile": `{"mobile":"123","password":"Secret@123"}`,
		"empty password": `{"mobile":"9876543210","password":""}`,
		"password > 72":  `{"mobile":"9876543210","password":"` + strings.Repeat("a", 73) + `"}`,
	}
	for name, body := range bodies {
		rec := doRequest(h, "POST", "/api/login", body, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, rec.Code)
		}
		if msg := errorOf(t, rec); msg != "invalid mobile number or password" {
			t.Errorf("%s: unexpected message %q", name, msg)
		}
	}
}

func TestRequireAuth_WithoutSession(t *testing.T) {
	h := newNoDBHandler()
	csrf := map[string]string{"X-Requested-With": "fetch"}

	// GET without a cookie -> 401
	for _, path := range []string{"/api/me", "/api/medicines", "/api/reminders", "/api/users/search?mobile=9876543210"} {
		if rec := doRequest(h, "GET", path, "", nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without login: got %d, want 401", path, rec.Code)
		}
	}

	// state-changing request without the CSRF header -> 403 (checked first)
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/medicines", `{"name":"x"}`},
		{"DELETE", "/api/medicines?id=1", ""},
		{"POST", "/api/reminders", `{}`},
		{"POST", "/api/logout", ""},
	} {
		if rec := doRequest(h, tc.method, tc.path, tc.body, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without header: got %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// with the header but no cookie -> 401
	if rec := doRequest(h, "POST", "/api/medicines", `{"name":"x"}`, csrf); rec.Code != http.StatusUnauthorized {
		t.Errorf("POST with header but no session: got %d, want 401", rec.Code)
	}
	if rec := doRequest(h, "POST", "/api/logout", "", csrf); rec.Code != http.StatusUnauthorized {
		t.Errorf("logout with no session: got %d, want 401", rec.Code)
	}
}

func TestLogin_IsRateLimited(t *testing.T) {
	l := testLimiters()
	l.Login = NewIPLimiter(time.Hour, 3)
	app := &App{sms: &captureSender{}, secret: []byte("x")}
	h := app.routes(l)

	body := `{"mobile":"123","password":"whatever"}` // rejected before the DB
	for i := 1; i <= 3; i++ {
		if rec := doRequest(h, "POST", "/api/login", body, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i, rec.Code)
		}
	}
	rec := doRequest(h, "POST", "/api/login", body, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt 4: got %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("missing Retry-After header")
	}
}

func TestIndexPage(t *testing.T) {
	h := newNoDBHandler()

	rec := doRequest(h, "GET", "/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "Medicine Reminder") {
		t.Error("page body does not look like index.html")
	}

	if rec := doRequest(h, "GET", "/does-not-exist", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path: got %d, want 404", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	inner := newNoDBHandler()

	rec := doRequest(securityHeaders(inner, false), "GET", "/", "", nil)
	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
		"Cache-Control":          "no-store",
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if rec.Header().Get("Strict-Transport-Security") != "" {
		t.Error("HSTS must not be sent over plain HTTP")
	}

	rec = doRequest(securityHeaders(inner, true), "GET", "/", "", nil)
	if rec.Header().Get("Strict-Transport-Security") == "" {
		t.Error("HSTS should be sent when TLS is enabled")
	}
}

func TestMaskMobile(t *testing.T) {
	tests := map[string]string{
		"9876543210": "98******10",
		"9123456780": "91******80",
		"123":        "123", // too short to mask
	}
	for in, want := range tests {
		if got := maskMobile(in); got != want {
			t.Errorf("maskMobile(%q) = %q, want %q", in, got, want)
		}
	}
}
