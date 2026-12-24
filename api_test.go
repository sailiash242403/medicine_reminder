package main

// Integration tests: they start the real router in an httptest server and talk
// to a real Postgres database.
//
// They are SKIPPED unless TEST_DATABASE_URL is set. The database name must
// contain "test" because every test TRUNCATES all tables.
//
//   docker compose exec db psql -U app -d postgres -c "CREATE DATABASE registerdb_test;"
//   export TEST_DATABASE_URL="postgres://app:app_password@localhost:5432/registerdb_test?sslmode=disable"
//   go test -v

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	mobileA      = "9876543210"
	mobileB      = "9123456780"
	goodPassword = "Secret@123"
)

// ======================================================================
// Test environment
// ======================================================================

type env struct {
	t     *testing.T
	store *Store
	app   *App
	sms   *captureSender
	srv   *httptest.Server
	plain *http.Client // no cookie jar
}

func newEnv(t *testing.T) *env {
	t.Helper()

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping database tests")
	}
	if !strings.Contains(dsn, "test") {
		t.Fatal("refusing to run: TEST_DATABASE_URL must point to a database whose name contains 'test' (the tests wipe all tables)")
	}

	ctx := context.Background()
	store, err := NewStore(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	if err := store.migrateAuth(ctx); err != nil {
		t.Fatalf("migrateAuth: %v", err)
	}
	if err := store.migrateReminders(ctx); err != nil {
		t.Fatalf("migrateReminders: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`TRUNCATE users, otps, sessions, medicines, reminders RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	sms := &captureSender{}
	app := &App{store: store, sms: sms, secret: []byte("test-secret")}
	srv := httptest.NewServer(securityHeaders(app.routes(testLimiters()), false))

	t.Cleanup(func() {
		srv.Close()
		store.Close()
	})

	return &env{
		t: t, store: store, app: app, sms: sms, srv: srv,
		plain: &http.Client{Timeout: 10 * time.Second},
	}
}

// ---------- direct database helpers ----------

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.store.db.ExecContext(context.Background(), q, args...); err != nil {
		e.t.Fatalf("exec %q: %v", q, err)
	}
}

func (e *env) queryString(q string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.store.db.QueryRowContext(context.Background(), q, args...).Scan(&s); err != nil {
		e.t.Fatalf("query %q: %v", q, err)
	}
	return s
}

func (e *env) queryInt(q string, args ...any) int64 {
	e.t.Helper()
	var n int64
	if err := e.store.db.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		e.t.Fatalf("query %q: %v", q, err)
	}
	return n
}

func (e *env) queryBool(q string, args ...any) bool {
	e.t.Helper()
	var b bool
	if err := e.store.db.QueryRowContext(context.Background(), q, args...).Scan(&b); err != nil {
		e.t.Fatalf("query %q: %v", q, err)
	}
	return b
}

// ---------- HTTP helpers ----------

func (e *env) roundTrip(hc *http.Client, method, path, token string, csrf bool, body any) (int, map[string]any, []*http.Cookie) {
	e.t.Helper()

	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf {
		req.Header.Set("X-Requested-With", "fetch")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	}

	resp, err := hc.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	data := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&data)
	return resp.StatusCode, data, resp.Cookies()
}

// client is a browser-like HTTP client with its own cookie jar.
type client struct {
	e  *env
	hc *http.Client
}

func (e *env) newClient() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

// call sends a request including the CSRF header (like the real UI does).
func (c *client) call(method, path string, body any) (int, map[string]any) {
	c.e.t.Helper()
	s, d, _ := c.e.roundTrip(c.hc, method, path, "", true, body)
	return s, d
}

func (c *client) send(method, path string, body any, csrf bool) (int, map[string]any) {
	c.e.t.Helper()
	s, d, _ := c.e.roundTrip(c.hc, method, path, "", csrf, body)
	return s, d
}

// rawLogin logs in WITHOUT a cookie jar and returns the session cookie.
func (e *env) rawLogin(mobile, password string) (int, string, *http.Cookie) {
	e.t.Helper()
	status, _, cookies := e.roundTrip(e.plain, "POST", "/api/login", "", true,
		map[string]string{"mobile": mobile, "password": password})
	for _, c := range cookies {
		if c.Name == sessionCookie {
			return status, c.Value, c
		}
	}
	return status, "", nil
}

func (e *env) expect(got, want int, data map[string]any) {
	e.t.Helper()
	if got != want {
		e.t.Fatalf("status = %d, want %d (body: %v)", got, want, data)
	}
}

func msgOf(data map[string]any) string { s, _ := data["error"].(string); return s }
func idOf(data map[string]any) int64   { f, _ := data["id"].(float64); return int64(f) }
func listOf(data map[string]any, key string) []any {
	l, _ := data[key].([]any)
	return l
}

func wrongOTP(real string) string {
	if real == "000000" {
		return "111111"
	}
	return "000000"
}

// ---------- scenario helpers ----------

// register runs the full OTP registration flow for a mobile number.
func (e *env) register(c *client, mobile, password string) {
	e.t.Helper()
	status, data := c.call("POST", "/register/request-otp", map[string]string{"mobile": mobile})
	e.expect(status, http.StatusOK, data)

	norm, _ := normalizeMobile(mobile)
	otp := sixDigits.FindString(e.sms.lastTo(norm))
	if otp == "" {
		e.t.Fatal("no OTP was sent")
	}
	status, data = c.call("POST", "/register/verify", map[string]string{
		"mobile": mobile, "otp": otp, "password": password, "confirm_password": password,
	})
	e.expect(status, http.StatusCreated, data)
}

// registerAndLogin returns a client that is logged in.
func (e *env) registerAndLogin(mobile string) *client {
	e.t.Helper()
	c := e.newClient()
	e.register(c, mobile, goodPassword)
	status, data := c.call("POST", "/api/login", map[string]string{"mobile": mobile, "password": goodPassword})
	e.expect(status, http.StatusOK, data)
	return c
}

func (e *env) addMedicine(c *client, name string) int64 {
	e.t.Helper()
	status, data := c.call("POST", "/api/medicines", map[string]string{"name": name})
	e.expect(status, http.StatusCreated, data)
	return idOf(data)
}

func reminderBody(medID int64) map[string]any {
	return map[string]any{
		"medicine_id": medID,
		"time":        "08:00",
		"days":        []int{0, 1, 2, 3, 4, 5, 6},
		"timezone":    "Asia/Kolkata",
		"sms":         true,
		"note":        "after food",
	}
}

// ======================================================================
// Registration (OTP) flow
// ======================================================================

func TestRegister_Success(t *testing.T) {
	e := newEnv(t)
	c := e.newClient()

	status, data := c.call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	e.expect(status, http.StatusOK, data)
	if e.sms.count() != 1 {
		t.Fatalf("expected 1 SMS, got %d", e.sms.count())
	}
	otp := sixDigits.FindString(e.sms.lastTo(mobileA))
	if otp == "" {
		t.Fatal("SMS did not contain a 6-digit code")
	}

	status, data = c.call("POST", "/register/verify", map[string]string{
		"mobile": mobileA, "otp": otp, "password": goodPassword, "confirm_password": goodPassword,
	})
	e.expect(status, http.StatusCreated, data)
	if data["mobile"] != mobileA {
		t.Errorf("mobile = %v, want %s", data["mobile"], mobileA)
	}
	if idOf(data) <= 0 {
		t.Errorf("expected a positive user id, got %v", data["id"])
	}

	// the password must be stored as a bcrypt hash, never as plain text
	hash := e.queryString(`SELECT password_hash FROM users WHERE mobile = $1`, mobileA)
	if hash == goodPassword || !strings.HasPrefix(hash, "$2") {
		t.Errorf("password not stored as a bcrypt hash: %q", hash)
	}
}

func TestRegister_NormalizesMobileNumber(t *testing.T) {
	e := newEnv(t)
	c := e.newClient()
	e.register(c, "+91 98765 43210", goodPassword)

	// stored in the normalized 10-digit form, so plain login works
	status, data := c.call("POST", "/api/login", map[string]string{"mobile": "9876543210", "password": goodPassword})
	e.expect(status, http.StatusOK, data)
}

func TestRegister_AlreadyRegisteredNumber(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileA, goodPassword)

	status, data := e.newClient().call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	e.expect(status, http.StatusConflict, data)
	if !strings.Contains(msgOf(data), "already registered") {
		t.Errorf("unexpected message: %q", msgOf(data))
	}
}

func TestRegister_OTPResendCooldown(t *testing.T) {
	e := newEnv(t)
	c := e.newClient()

	status, data := c.call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	e.expect(status, http.StatusOK, data)

	status, data = c.call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	e.expect(status, http.StatusTooManyRequests, data)
	if e.sms.count() != 1 {
		t.Errorf("second request must not send another SMS, total sent = %d", e.sms.count())
	}
}

func TestRegister_SMSFailureReturns502(t *testing.T) {
	e := newEnv(t)
	e.sms.setFail(true)

	status, data := e.newClient().call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	e.expect(status, http.StatusBadGateway, data)
}

func TestRegister_WrongOTPThenCorrectOTP(t *testing.T) {
	e := newEnv(t)
	c := e.newClient()
	c.call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	otp := sixDigits.FindString(e.sms.lastTo(mobileA))

	verify := func(code string) (int, map[string]any) {
		return c.call("POST", "/register/verify", map[string]string{
			"mobile": mobileA, "otp": code, "password": goodPassword, "confirm_password": goodPassword,
		})
	}

	status, data := verify(wrongOTP(otp))
	e.expect(status, http.StatusBadRequest, data)
	if msgOf(data) != "invalid or expired OTP" {
		t.Errorf("unexpected message: %q", msgOf(data))
	}

	// one wrong guess must not burn the OTP
	status, data = verify(otp)
	e.expect(status, http.StatusCreated, data)
}

func TestRegister_LockedAfterFiveWrongGuesses(t *testing.T) {
	e := newEnv(t)
	c := e.newClient()
	c.call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	otp := sixDigits.FindString(e.sms.lastTo(mobileA))

	verify := func(code string) (int, map[string]any) {
		return c.call("POST", "/register/verify", map[string]string{
			"mobile": mobileA, "otp": code, "password": goodPassword, "confirm_password": goodPassword,
		})
	}

	for i := 1; i <= maxOTPAttempts; i++ {
		status, data := verify(wrongOTP(otp))
		e.expect(status, http.StatusBadRequest, data)
	}

	// even the correct OTP is refused now, and the OTP is destroyed
	status, data := verify(otp)
	e.expect(status, http.StatusTooManyRequests, data)
	if n := e.queryInt(`SELECT count(*) FROM otps WHERE mobile = $1`, mobileA); n != 0 {
		t.Errorf("OTP row should be deleted after lockout, found %d", n)
	}
}

func TestRegister_OTPIsSingleUse(t *testing.T) {
	e := newEnv(t)
	c := e.newClient()
	c.call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	otp := sixDigits.FindString(e.sms.lastTo(mobileA))

	body := map[string]string{"mobile": mobileA, "otp": otp, "password": goodPassword, "confirm_password": goodPassword}
	status, data := c.call("POST", "/register/verify", body)
	e.expect(status, http.StatusCreated, data)

	status, data = c.call("POST", "/register/verify", body) // replay
	e.expect(status, http.StatusBadRequest, data)
}

func TestRegister_ExpiredOTP(t *testing.T) {
	e := newEnv(t)
	c := e.newClient()
	c.call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	otp := sixDigits.FindString(e.sms.lastTo(mobileA))

	e.exec(`UPDATE otps SET expires_at = now() - interval '1 minute' WHERE mobile = $1`, mobileA)

	status, data := c.call("POST", "/register/verify", map[string]string{
		"mobile": mobileA, "otp": otp, "password": goodPassword, "confirm_password": goodPassword,
	})
	e.expect(status, http.StatusBadRequest, data)
}

func TestRegister_OTPForAnotherNumberIsRejected(t *testing.T) {
	e := newEnv(t)
	c := e.newClient()
	c.call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	otpForA := sixDigits.FindString(e.sms.lastTo(mobileA))

	status, data := c.call("POST", "/register/verify", map[string]string{
		"mobile": mobileB, "otp": otpForA, "password": goodPassword, "confirm_password": goodPassword,
	})
	e.expect(status, http.StatusBadRequest, data)
	if n := e.queryInt(`SELECT count(*) FROM users`); n != 0 {
		t.Errorf("no user should have been created, found %d", n)
	}
}

func TestRegister_VerifyWithoutRequestingOTP(t *testing.T) {
	e := newEnv(t)
	status, data := e.newClient().call("POST", "/register/verify", map[string]string{
		"mobile": mobileA, "otp": "123456", "password": goodPassword, "confirm_password": goodPassword,
	})
	e.expect(status, http.StatusBadRequest, data)
}

func TestRegister_OTPStoredHashedNotPlain(t *testing.T) {
	e := newEnv(t)
	e.newClient().call("POST", "/register/request-otp", map[string]string{"mobile": mobileA})
	otp := sixDigits.FindString(e.sms.lastTo(mobileA))

	stored := e.queryString(`SELECT code_hash FROM otps WHERE mobile = $1`, mobileA)
	if stored == otp {
		t.Error("OTP must not be stored in plain text")
	}
	if len(stored) != 64 {
		t.Errorf("expected a 64-character HMAC hash, got %q", stored)
	}
}

// ======================================================================
// Login, sessions, logout
// ======================================================================

func TestLogin_SuccessSetsSecureSessionCookie(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileA, goodPassword)

	status, token, cookie := e.rawLogin(mobileA, goodPassword)
	if status != http.StatusOK || cookie == nil {
		t.Fatalf("login failed: status %d, cookie %v", status, cookie)
	}
	if !cookie.HttpOnly {
		t.Error("session cookie must be HttpOnly")
	}
	if cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("session cookie SameSite = %v, want Strict", cookie.SameSite)
	}
	if cookie.MaxAge <= 0 {
		t.Errorf("session cookie should have a lifetime, MaxAge = %d", cookie.MaxAge)
	}
	if len(token) < 43 {
		t.Errorf("session token looks too short: %d chars", len(token))
	}
}

func TestLogin_WrongPasswordAndUnknownUserLookIdentical(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileA, goodPassword)
	c := e.newClient()

	s1, d1 := c.call("POST", "/api/login", map[string]string{"mobile": mobileA, "password": "Wrong@Pass1"})
	s2, d2 := c.call("POST", "/api/login", map[string]string{"mobile": mobileB, "password": goodPassword})

	e.expect(s1, http.StatusUnauthorized, d1)
	e.expect(s2, http.StatusUnauthorized, d2)
	if msgOf(d1) != msgOf(d2) {
		t.Errorf("messages differ (user enumeration): %q vs %q", msgOf(d1), msgOf(d2))
	}
}

func TestMe_RequiresLoginAndReturnsMobile(t *testing.T) {
	e := newEnv(t)
	anon := e.newClient()
	status, data := anon.call("GET", "/api/me", nil)
	e.expect(status, http.StatusUnauthorized, data)

	c := e.registerAndLogin(mobileA)
	status, data = c.call("GET", "/api/me", nil)
	e.expect(status, http.StatusOK, data)
	if data["mobile"] != mobileA {
		t.Errorf("mobile = %v, want %s", data["mobile"], mobileA)
	}
}

func TestSession_TokenIsStoredHashed(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileA, goodPassword)
	_, token, _ := e.rawLogin(mobileA, goodPassword)

	if n := e.queryInt(`SELECT count(*) FROM sessions WHERE token_hash = $1`, token); n != 0 {
		t.Error("the raw session token must not be stored in the database")
	}
	if n := e.queryInt(`SELECT count(*) FROM sessions WHERE token_hash = $1`, hashToken(token)); n != 1 {
		t.Errorf("expected the hashed token to be stored once, found %d", n)
	}
}

func TestLogout_InvalidatesSessionOnServer(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileA, goodPassword)
	_, token, _ := e.rawLogin(mobileA, goodPassword)

	status, data, _ := e.roundTrip(e.plain, "GET", "/api/me", token, true, nil)
	e.expect(status, http.StatusOK, data)

	status, data, _ = e.roundTrip(e.plain, "POST", "/api/logout", token, true, nil)
	e.expect(status, http.StatusOK, data)

	// the old token must be dead even if someone kept a copy of it
	status, data, _ = e.roundTrip(e.plain, "GET", "/api/me", token, true, nil)
	e.expect(status, http.StatusUnauthorized, data)
}

func TestSession_ExpiredIsRejected(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)

	e.exec(`UPDATE sessions SET expires_at = now() - interval '1 minute'`)

	status, data := c.call("GET", "/api/me", nil)
	e.expect(status, http.StatusUnauthorized, data)
}

func TestSession_RandomTokenIsRejected(t *testing.T) {
	e := newEnv(t)
	status, data, _ := e.roundTrip(e.plain, "GET", "/api/me", "not-a-real-token", true, nil)
	e.expect(status, http.StatusUnauthorized, data)
}

func TestCSRF_StateChangingRequestsNeedHeader(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)

	status, data := c.send("POST", "/api/medicines", map[string]string{"name": "Aspirin"}, false)
	e.expect(status, http.StatusForbidden, data)

	id := e.addMedicine(c, "Ibuprofen")
	status, data = c.send("DELETE", fmt.Sprintf("/api/medicines?id=%d", id), nil, false)
	e.expect(status, http.StatusForbidden, data)

	// reading does not need the header
	status, data = c.send("GET", "/api/medicines", nil, false)
	e.expect(status, http.StatusOK, data)
	if n := len(listOf(data, "medicines")); n != 1 {
		t.Errorf("only the Ibuprofen added with the header should exist, got %d medicines", n)
	}
}

// ======================================================================
// Medicines
// ======================================================================

func TestMedicines_RequireLogin(t *testing.T) {
	e := newEnv(t)
	status, data := e.newClient().call("GET", "/api/medicines", nil)
	e.expect(status, http.StatusUnauthorized, data)
}

func TestMedicines_AddListDelete(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)

	// starts empty and returns [] (not null)
	status, data := c.call("GET", "/api/medicines", nil)
	e.expect(status, http.StatusOK, data)
	if _, ok := data["medicines"].([]any); !ok {
		t.Fatalf("medicines should be an empty JSON array, got %v", data["medicines"])
	}

	id := e.addMedicine(c, "Paracetamol")
	status, data = c.call("GET", "/api/medicines", nil)
	e.expect(status, http.StatusOK, data)
	list := listOf(data, "medicines")
	if len(list) != 1 {
		t.Fatalf("expected 1 medicine, got %d", len(list))
	}
	if name := list[0].(map[string]any)["name"]; name != "Paracetamol" {
		t.Errorf("name = %v", name)
	}

	status, data = c.call("DELETE", fmt.Sprintf("/api/medicines?id=%d", id), nil)
	e.expect(status, http.StatusOK, data)

	status, data = c.call("GET", "/api/medicines", nil)
	e.expect(status, http.StatusOK, data)
	if n := len(listOf(data, "medicines")); n != 0 {
		t.Errorf("expected empty list after delete, got %d", n)
	}
}

func TestMedicines_NameIsNormalizedAndValidated(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)

	status, data := c.call("POST", "/api/medicines", map[string]string{"name": "  Paracetamol    500mg "})
	e.expect(status, http.StatusCreated, data)
	if data["name"] != "Paracetamol 500mg" {
		t.Errorf("name = %q, want trimmed and collapsed", data["name"])
	}

	bad := map[string]string{
		"empty":       "",
		"only spaces": "   ",
		"too long":    strings.Repeat("a", 101),
		"control":     "bad\u0000name",
	}
	for label, name := range bad {
		status, data := c.call("POST", "/api/medicines", map[string]string{"name": name})
		if status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%v)", label, status, data)
		}
	}
}

func TestMedicines_DuplicateIsCaseInsensitive(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)
	e.addMedicine(c, "Aspirin")

	for _, name := range []string{"aspirin", "ASPIRIN ", "  Aspirin"} {
		status, data := c.call("POST", "/api/medicines", map[string]string{"name": name})
		if status != http.StatusConflict {
			t.Errorf("%q: status = %d, want 409 (%v)", name, status, data)
		}
	}
}

func TestMedicines_PerUserLimit(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)
	uid := e.queryInt(`SELECT id FROM users WHERE mobile = $1`, mobileA)

	e.exec(`INSERT INTO medicines (user_id, name)
	        SELECT $1::bigint, 'med ' || g FROM generate_series(1, $2::int) g`, uid, maxMedicines)

	status, data := c.call("POST", "/api/medicines", map[string]string{"name": "one too many"})
	e.expect(status, http.StatusBadRequest, data)
	if !strings.Contains(msgOf(data), "limit") {
		t.Errorf("unexpected message: %q", msgOf(data))
	}
}

func TestMedicines_DeleteWithBadIds(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)

	for _, path := range []string{"/api/medicines", "/api/medicines?id=abc", "/api/medicines?id=0", "/api/medicines?id=-5"} {
		status, data := c.call("DELETE", path, nil)
		if status != http.StatusBadRequest {
			t.Errorf("DELETE %s: status = %d, want 400 (%v)", path, status, data)
		}
	}
	status, data := c.call("DELETE", "/api/medicines?id=999999", nil)
	e.expect(status, http.StatusNotFound, data)
}

func TestMedicines_UsersAreIsolated(t *testing.T) {
	e := newEnv(t)
	a := e.registerAndLogin(mobileA)
	b := e.registerAndLogin(mobileB)
	medID := e.addMedicine(a, "Private medicine")

	// B sees nothing
	status, data := b.call("GET", "/api/medicines", nil)
	e.expect(status, http.StatusOK, data)
	if n := len(listOf(data, "medicines")); n != 0 {
		t.Errorf("user B can see %d of user A's medicines", n)
	}

	// B cannot delete A's medicine
	status, data = b.call("DELETE", fmt.Sprintf("/api/medicines?id=%d", medID), nil)
	e.expect(status, http.StatusNotFound, data)

	// and it is still there for A
	status, data = a.call("GET", "/api/medicines", nil)
	e.expect(status, http.StatusOK, data)
	if n := len(listOf(data, "medicines")); n != 1 {
		t.Errorf("user A's medicine should still exist, got %d", n)
	}

	// the same medicine name is allowed for different users
	e.addMedicine(b, "Private medicine")
}

// ======================================================================
// Reminders
// ======================================================================

func TestReminders_RequireLogin(t *testing.T) {
	e := newEnv(t)
	status, data := e.newClient().call("GET", "/api/reminders", nil)
	e.expect(status, http.StatusUnauthorized, data)
}

func TestReminders_CreateListDelete(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)
	medID := e.addMedicine(c, "Paracetamol")

	status, data := c.call("GET", "/api/reminders", nil)
	e.expect(status, http.StatusOK, data)
	if _, ok := data["reminders"].([]any); !ok {
		t.Fatalf("reminders should be an empty JSON array, got %v", data["reminders"])
	}

	status, data = c.call("POST", "/api/reminders", reminderBody(medID))
	e.expect(status, http.StatusCreated, data)
	remID := idOf(data)
	if remID <= 0 {
		t.Fatalf("expected a reminder id, got %v", data["id"])
	}

	status, data = c.call("GET", "/api/reminders", nil)
	e.expect(status, http.StatusOK, data)
	list := listOf(data, "reminders")
	if len(list) != 1 {
		t.Fatalf("expected 1 reminder, got %d", len(list))
	}
	r := list[0].(map[string]any)
	if r["medicine_name"] != "Paracetamol" || r["time"] != "08:00" ||
		r["timezone"] != "Asia/Kolkata" || r["sms"] != true || r["note"] != "after food" {
		t.Errorf("unexpected reminder: %v", r)
	}
	if days, _ := r["days"].([]any); len(days) != 7 {
		t.Errorf("expected 7 days, got %v", r["days"])
	}

	status, data = c.call("DELETE", fmt.Sprintf("/api/reminders?id=%d", remID), nil)
	e.expect(status, http.StatusOK, data)
	status, data = c.call("DELETE", fmt.Sprintf("/api/reminders?id=%d", remID), nil)
	e.expect(status, http.StatusNotFound, data) // already gone

	status, data = c.call("GET", "/api/reminders", nil)
	e.expect(status, http.StatusOK, data)
	if n := len(listOf(data, "reminders")); n != 0 {
		t.Errorf("expected no reminders, got %d", n)
	}
}

func TestReminders_InputValidation(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)
	medID := e.addMedicine(c, "Paracetamol")

	cases := []struct {
		name   string
		mutate func(m map[string]any)
	}{
		{"hour out of range", func(m map[string]any) { m["time"] = "25:00" }},
		{"minute out of range", func(m map[string]any) { m["time"] = "08:75" }},
		{"not a time", func(m map[string]any) { m["time"] = "8am" }},
		{"empty time", func(m map[string]any) { m["time"] = "" }},
		{"no days", func(m map[string]any) { m["days"] = []int{} }},
		{"day 7", func(m map[string]any) { m["days"] = []int{7} }},
		{"negative day", func(m map[string]any) { m["days"] = []int{-1} }},
		{"more than 7 days", func(m map[string]any) { m["days"] = []int{0, 1, 2, 3, 4, 5, 6, 0} }},
		{"unknown time zone", func(m map[string]any) { m["timezone"] = "Mars/Phobos" }},
		{"Local time zone", func(m map[string]any) { m["timezone"] = "Local" }},
		{"empty time zone", func(m map[string]any) { m["timezone"] = "" }},
		{"note too long", func(m map[string]any) { m["note"] = strings.Repeat("n", 101) }},
		{"medicine id 0", func(m map[string]any) { m["medicine_id"] = 0 }},
		{"medicine id missing", func(m map[string]any) { delete(m, "medicine_id") }},
	}
	for _, tc := range cases {
		body := reminderBody(medID)
		tc.mutate(body)
		status, data := c.call("POST", "/api/reminders", body)
		if status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%v)", tc.name, status, data)
		}
	}
}

func TestReminders_CannotUseAnotherUsersMedicine(t *testing.T) {
	e := newEnv(t)
	a := e.registerAndLogin(mobileA)
	b := e.registerAndLogin(mobileB)
	medOfA := e.addMedicine(a, "Paracetamol")

	status, data := b.call("POST", "/api/reminders", reminderBody(medOfA))
	e.expect(status, http.StatusNotFound, data)

	status, data = b.call("POST", "/api/reminders", reminderBody(999999))
	e.expect(status, http.StatusNotFound, data)
}

func TestReminders_Duplicates(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)
	medID := e.addMedicine(c, "Paracetamol")

	status, data := c.call("POST", "/api/reminders", reminderBody(medID))
	e.expect(status, http.StatusCreated, data)

	// identical reminder -> conflict
	status, data = c.call("POST", "/api/reminders", reminderBody(medID))
	e.expect(status, http.StatusConflict, data)

	// same time but different days is a different reminder
	other := reminderBody(medID)
	other["days"] = []int{1, 2, 3, 4, 5}
	status, data = c.call("POST", "/api/reminders", other)
	e.expect(status, http.StatusCreated, data)
}

func TestReminders_PerUserLimit(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)
	medID := e.addMedicine(c, "Paracetamol")

	for i := 0; i < maxReminders; i++ {
		body := reminderBody(medID)
		body["time"] = fmt.Sprintf("%02d:00", i)
		status, data := c.call("POST", "/api/reminders", body)
		e.expect(status, http.StatusCreated, data)
	}

	body := reminderBody(medID)
	body["time"] = "23:30"
	status, data := c.call("POST", "/api/reminders", body)
	e.expect(status, http.StatusBadRequest, data)
	if !strings.Contains(msgOf(data), "limit") {
		t.Errorf("unexpected message: %q", msgOf(data))
	}
}

func TestReminders_DeletedWhenMedicineIsDeleted(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)
	medID := e.addMedicine(c, "Paracetamol")
	status, data := c.call("POST", "/api/reminders", reminderBody(medID))
	e.expect(status, http.StatusCreated, data)

	status, data = c.call("DELETE", fmt.Sprintf("/api/medicines?id=%d", medID), nil)
	e.expect(status, http.StatusOK, data)

	status, data = c.call("GET", "/api/reminders", nil)
	e.expect(status, http.StatusOK, data)
	if n := len(listOf(data, "reminders")); n != 0 {
		t.Errorf("reminders should be removed with their medicine, found %d", n)
	}
}

func TestReminders_UsersAreIsolated(t *testing.T) {
	e := newEnv(t)
	a := e.registerAndLogin(mobileA)
	b := e.registerAndLogin(mobileB)
	medID := e.addMedicine(a, "Paracetamol")
	status, data := a.call("POST", "/api/reminders", reminderBody(medID))
	e.expect(status, http.StatusCreated, data)
	remID := idOf(data)

	status, data = b.call("GET", "/api/reminders", nil)
	e.expect(status, http.StatusOK, data)
	if n := len(listOf(data, "reminders")); n != 0 {
		t.Errorf("user B can see %d of user A's reminders", n)
	}

	status, data = b.call("DELETE", fmt.Sprintf("/api/reminders?id=%d", remID), nil)
	e.expect(status, http.StatusNotFound, data)

	status, data = a.call("GET", "/api/reminders", nil)
	e.expect(status, http.StatusOK, data)
	if n := len(listOf(data, "reminders")); n != 1 {
		t.Errorf("user A's reminder should still exist, got %d", n)
	}
}

func TestReminders_DeleteWithBadIds(t *testing.T) {
	e := newEnv(t)
	c := e.registerAndLogin(mobileA)
	for _, path := range []string{"/api/reminders", "/api/reminders?id=abc", "/api/reminders?id=0"} {
		status, data := c.call("DELETE", path, nil)
		if status != http.StatusBadRequest {
			t.Errorf("DELETE %s: status = %d, want 400 (%v)", path, status, data)
		}
	}
}

// ======================================================================
// Background scheduler (SMS reminders)
// ======================================================================

// seedUserAndMedicine creates a user and one medicine directly in the database.
func (e *env) seedUserAndMedicine(mobile, medicine string) (userID, medID int64) {
	e.t.Helper()
	ctx := context.Background()
	uid, err := e.store.CreateUser(ctx, mobile, []byte("not-a-real-hash"))
	if err != nil {
		e.t.Fatal(err)
	}
	m, err := e.store.AddMedicine(ctx, uid, medicine)
	if err != nil {
		e.t.Fatal(err)
	}
	return uid, m.ID
}

func (e *env) seedReminder(userID, medID int64, minute, mask int, sms bool, tz, note string) int64 {
	e.t.Helper()
	id, err := e.store.AddReminder(context.Background(), userID, medID, minute, mask, tz, sms, note)
	if err != nil {
		e.t.Fatalf("seed reminder: %v", err)
	}
	return id
}

// minuteNow returns the current minute-of-day and weekday in a time zone.
func minuteNow(t *testing.T, tz string) (int, time.Weekday) {
	t.Helper()
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	return now.Hour()*60 + now.Minute(), now.Weekday()
}

// dueMinute is a reminder minute that is "due right now" (2 minutes ago,
// which is inside the 10-minute grace window).
func dueMinute(cur int) int {
	if m := cur - 2; m > 0 {
		return m
	}
	return 0
}

func TestScheduler_SendsDueReminderExactlyOnce(t *testing.T) {
	e := newEnv(t)
	uid, med := e.seedUserAndMedicine(mobileA, "Paracetamol")
	cur, _ := minuteNow(t, "Asia/Kolkata")
	id := e.seedReminder(uid, med, dueMinute(cur), 127, true, "Asia/Kolkata", "after food")

	ctx := context.Background()
	e.app.dispatchDue(ctx)
	if e.sms.count() != 1 {
		t.Fatalf("expected 1 SMS, got %d", e.sms.count())
	}
	msg := e.sms.lastTo(mobileA)
	if !strings.Contains(msg, "Paracetamol") || !strings.Contains(msg, "after food") {
		t.Errorf("unexpected SMS text: %q", msg)
	}

	// the next ticks (every 30s) must not send it again
	e.app.dispatchDue(ctx)
	e.app.dispatchDue(ctx)
	if e.sms.count() != 1 {
		t.Errorf("reminder was sent %d times, want exactly 1", e.sms.count())
	}
	if !e.queryBool(`SELECT last_sent_on IS NOT NULL FROM reminders WHERE id = $1`, id) {
		t.Error("last_sent_on should be recorded")
	}
}

func TestScheduler_SkipsWhenSMSIsOff(t *testing.T) {
	e := newEnv(t)
	uid, med := e.seedUserAndMedicine(mobileA, "Paracetamol")
	cur, _ := minuteNow(t, "Asia/Kolkata")
	e.seedReminder(uid, med, dueMinute(cur), 127, false, "Asia/Kolkata", "")

	e.app.dispatchDue(context.Background())
	if e.sms.count() != 0 {
		t.Errorf("SMS is off for this reminder, but %d were sent", e.sms.count())
	}
}

func TestScheduler_SkipsOtherDaysOfTheWeek(t *testing.T) {
	e := newEnv(t)
	uid, med := e.seedUserAndMedicine(mobileA, "Paracetamol")
	cur, wd := minuteNow(t, "Asia/Kolkata")
	allButToday := 127 &^ (1 << uint(wd))
	e.seedReminder(uid, med, dueMinute(cur), allButToday, true, "Asia/Kolkata", "")

	e.app.dispatchDue(context.Background())
	if e.sms.count() != 0 {
		t.Errorf("today is not a selected day, but %d SMS were sent", e.sms.count())
	}
}

func TestScheduler_SkipsReminderNotYetDue(t *testing.T) {
	e := newEnv(t)
	uid, med := e.seedUserAndMedicine(mobileA, "Paracetamol")
	cur, _ := minuteNow(t, "Asia/Kolkata")
	e.seedReminder(uid, med, (cur+30)%1440, 127, true, "Asia/Kolkata", "")

	e.app.dispatchDue(context.Background())
	if e.sms.count() != 0 {
		t.Errorf("reminder is 30 minutes in the future, but %d SMS were sent", e.sms.count())
	}
}

func TestScheduler_SkipsReminderOutsideGraceWindow(t *testing.T) {
	e := newEnv(t)
	uid, med := e.seedUserAndMedicine(mobileA, "Paracetamol")
	cur, _ := minuteNow(t, "Asia/Kolkata")
	minute := cur - 30 // 30 minutes ago: server "was down", too late to send
	if minute < 0 {
		minute += 1440
	}
	e.seedReminder(uid, med, minute, 127, true, "Asia/Kolkata", "")

	e.app.dispatchDue(context.Background())
	if e.sms.count() != 0 {
		t.Errorf("reminder is outside the grace window, but %d SMS were sent", e.sms.count())
	}
}

func TestScheduler_RetriesAfterSMSFailure(t *testing.T) {
	e := newEnv(t)
	uid, med := e.seedUserAndMedicine(mobileA, "Paracetamol")
	cur, _ := minuteNow(t, "Asia/Kolkata")
	id := e.seedReminder(uid, med, dueMinute(cur), 127, true, "Asia/Kolkata", "")
	ctx := context.Background()

	e.sms.setFail(true)
	e.app.dispatchDue(ctx)
	if e.sms.count() != 0 {
		t.Fatal("SMS provider is failing, nothing should have been delivered")
	}
	if !e.queryBool(`SELECT last_sent_on IS NULL FROM reminders WHERE id = $1`, id) {
		t.Error("a failed send must be released so the next tick can retry")
	}

	e.sms.setFail(false)
	e.app.dispatchDue(ctx)
	if e.sms.count() != 1 {
		t.Errorf("expected the retry to deliver 1 SMS, got %d", e.sms.count())
	}
}

func TestScheduler_UsesEachRemindersOwnTimeZone(t *testing.T) {
	e := newEnv(t)
	uid, medNY := e.seedUserAndMedicine(mobileA, "NewYorkMed")
	medIN, err := e.store.AddMedicine(context.Background(), uid, "IndiaMed")
	if err != nil {
		t.Fatal(err)
	}

	// Both reminders use the SAME clock time, which is "now" in New York.
	// Only the one set in New York's time zone is due; in India that clock
	// time is many hours away.
	nyCur, _ := minuteNow(t, "America/New_York")
	minute := dueMinute(nyCur)
	e.seedReminder(uid, medNY, minute, 127, true, "America/New_York", "")
	e.seedReminder(uid, medIN.ID, minute, 127, true, "Asia/Kolkata", "")

	e.app.dispatchDue(context.Background())
	if e.sms.count() != 1 {
		t.Fatalf("expected exactly 1 SMS, got %d", e.sms.count())
	}
	if msg := e.sms.lastTo(mobileA); !strings.Contains(msg, "NewYorkMed") {
		t.Errorf("wrong reminder was sent: %q", msg)
	}
}

// ======================================================================
// User search
// ======================================================================

func TestSearchUser_RequiresLogin(t *testing.T) {
	e := newEnv(t)
	status, data := e.newClient().call("GET", "/api/users/search?mobile="+mobileA, nil)
	e.expect(status, http.StatusUnauthorized, data)
}

func TestSearchUser_FindsRegisteredUserWithMinimalInfo(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileB, goodPassword)
	a := e.registerAndLogin(mobileA)

	status, data := a.call("GET", "/api/users/search?mobile="+mobileB, nil)
	e.expect(status, http.StatusOK, data)
	if data["found"] != true {
		t.Fatalf("expected found = true, got %v", data)
	}

	user, _ := data["user"].(map[string]any)
	if user["mobile"] != "91******80" {
		t.Errorf("mobile should be masked, got %v", user["mobile"])
	}
	if user["is_you"] != false {
		t.Errorf("is_you = %v, want false", user["is_you"])
	}
	if s, _ := user["member_since"].(string); s == "" {
		t.Error("member_since should be present")
	}

	// nothing sensitive may leak: only these three keys are allowed
	if len(user) != 3 {
		t.Errorf("user object should have exactly 3 fields, got %v", user)
	}
	for _, forbidden := range []string{"id", "password_hash", "password", "medicines", "reminders"} {
		if _, exists := user[forbidden]; exists {
			t.Errorf("response must not contain %q", forbidden)
		}
	}
}

func TestSearchUser_OwnNumberIsFlagged(t *testing.T) {
	e := newEnv(t)
	a := e.registerAndLogin(mobileA)

	status, data := a.call("GET", "/api/users/search?mobile="+mobileA, nil)
	e.expect(status, http.StatusOK, data)
	user, _ := data["user"].(map[string]any)
	if user["is_you"] != true {
		t.Errorf("is_you = %v, want true", user["is_you"])
	}
}

func TestSearchUser_NotFound(t *testing.T) {
	e := newEnv(t)
	a := e.registerAndLogin(mobileA)

	status, data := a.call("GET", "/api/users/search?mobile="+mobileB, nil)
	e.expect(status, http.StatusOK, data)
	if data["found"] != false {
		t.Errorf("expected found = false, got %v", data)
	}
	if _, has := data["user"]; has {
		t.Error("no user object should be returned when nothing is found")
	}
}

func TestSearchUser_AcceptsOtherNumberFormats(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileB, goodPassword)
	a := e.registerAndLogin(mobileA)

	for _, q := range []string{"919123456780", "09123456780", "91234-56780"} {
		status, data := a.call("GET", "/api/users/search?mobile="+q, nil)
		e.expect(status, http.StatusOK, data)
		if data["found"] != true {
			t.Errorf("searching %q should find the user, got %v", q, data)
		}
	}
}

func TestSearchUser_IsExactMatchOnly(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileB, goodPassword)
	a := e.registerAndLogin(mobileA)

	// partial numbers and wildcards are rejected, never matched
	for _, q := range []string{"91234", "9123456%", "912345678_", "%"} {
		status, data := a.call("GET", "/api/users/search?mobile="+q, nil)
		if status != http.StatusBadRequest {
			t.Errorf("%q: status = %d, want 400 (%v)", q, status, data)
		}
	}
}

func TestSearchUser_InvalidOrMissingMobile(t *testing.T) {
	e := newEnv(t)
	a := e.registerAndLogin(mobileA)

	for _, path := range []string{"/api/users/search", "/api/users/search?mobile=", "/api/users/search?mobile=abc"} {
		status, data := a.call("GET", path, nil)
		if status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%v)", path, status, data)
		}
	}
}

func TestSearchUser_OnlyGetIsAllowed(t *testing.T) {
	e := newEnv(t)
	a := e.registerAndLogin(mobileA)

	status, data := a.call("POST", "/api/users/search?mobile="+mobileB, map[string]string{})
	e.expect(status, http.StatusMethodNotAllowed, data)
}

func TestSearchUser_IsRateLimited(t *testing.T) {
	e := newEnv(t)
	e.register(e.newClient(), mobileA, goodPassword)
	_, token, _ := e.rawLogin(mobileA, goodPassword)

	// same app and database, but a router whose search limiter allows only 2 requests
	l := testLimiters()
	l.Search = NewIPLimiter(time.Hour, 2)
	limited := httptest.NewServer(e.app.routes(l))
	defer limited.Close()

	get := func() int {
		req, _ := http.NewRequest("GET", limited.URL+"/api/users/search?mobile="+mobileB, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		resp, err := e.plain.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	for i := 1; i <= 2; i++ {
		if got := get(); got != http.StatusOK {
			t.Fatalf("search %d: status = %d, want 200", i, got)
		}
	}
	if got := get(); got != http.StatusTooManyRequests {
		t.Fatalf("3rd search: status = %d, want 429", got)
	}
}
