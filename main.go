package main

import (
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	otpTTLSecs        = 300 // OTP valid for 5 minutes
	otpResendCooldown = 60  // seconds between OTP requests for one number
)

// index.html must sit in the same folder as main.go; it is compiled into the binary.
//
//go:embed index.html
var indexHTML []byte

type ErrorResponse struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MB limit
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{"invalid JSON body"})
		return false
	}
	return true
}

type App struct {
	store         *Store
	sms           Sender
	secret        []byte // HMAC key for OTP hashes
	secureCookies bool   // true when serving over HTTPS
}

// Serves the browser page at "/".
func (a *App) indexPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

// Step 1: POST /register/request-otp  {"mobile": "..."}
func (a *App) requestOTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, ErrorResponse{"method not allowed"})
		return
	}
	var req struct {
		Mobile string `json:"mobile"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	mobile, err := normalizeMobile(req.Mobile)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
		return
	}

	exists, err := a.store.UserExists(r.Context(), mobile)
	if err != nil {
		log.Printf("UserExists: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}
	if exists {
		writeJSON(w, http.StatusConflict, ErrorResponse{ErrMobileExists.Error()})
		return
	}

	code, err := generateOTP()
	if err != nil {
		log.Printf("generateOTP: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}

	err = a.store.SaveOTP(r.Context(), mobile, hashOTP(a.secret, mobile, code), otpTTLSecs, otpResendCooldown)
	if errors.Is(err, ErrOTPTooSoon) {
		writeJSON(w, http.StatusTooManyRequests, ErrorResponse{err.Error()})
		return
	}
	if err != nil {
		log.Printf("SaveOTP: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}

	msg := "Your verification code is " + code + ". It is valid for 5 minutes. Do not share it with anyone."
	if err := a.sms.Send(r.Context(), mobile, msg); err != nil {
		log.Printf("sms send: %v", err)
		writeJSON(w, http.StatusBadGateway, ErrorResponse{"could not send OTP, try again shortly"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"message":            "OTP sent",
		"expires_in_seconds": otpTTLSecs,
	})
}

// Step 2: POST /register/verify
// {"mobile":"...","otp":"123456","password":"...","confirm_password":"..."}
func (a *App) verifyAndRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, ErrorResponse{"method not allowed"})
		return
	}
	var req struct {
		Mobile          string `json:"mobile"`
		OTP             string `json:"otp"`
		Password        string `json:"password"`
		ConfirmPassword string `json:"confirm_password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	// Cheap checks first, before touching the database or bcrypt.
	mobile, err := normalizeMobile(req.Mobile)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
		return
	}
	if !otpRe.MatchString(req.OTP) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{"OTP must be 6 digits"})
		return
	}
	if err := validatePassword(req.Password); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
		return
	}
	if req.Password != req.ConfirmPassword {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{"passwords do not match"})
		return
	}

	// Prove ownership of the number.
	err = a.store.VerifyOTP(r.Context(), mobile, hashOTP(a.secret, mobile, req.OTP))
	switch {
	case errors.Is(err, ErrOTPInvalid):
		writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
		return
	case errors.Is(err, ErrTooManyAttempts):
		writeJSON(w, http.StatusTooManyRequests, ErrorResponse{err.Error()})
		return
	case err != nil:
		log.Printf("VerifyOTP: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("bcrypt: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}

	id, err := a.store.CreateUser(r.Context(), mobile, hash)
	if errors.Is(err, ErrMobileExists) {
		writeJSON(w, http.StatusConflict, ErrorResponse{err.Error()})
		return
	}
	if err != nil {
		log.Printf("CreateUser: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":      id,
		"mobile":  mobile,
		"message": "registration successful",
	})
}

// securityHeaders adds basic hardening headers to every response.
func securityHeaders(next http.Handler, hsts bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if hsts {
			w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("missing required environment variable %s", key)
	}
	return v
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Limiters holds the per-IP rate limiters used by the routes.
type Limiters struct {
	OTP, Verify, Login, API, Search *IPLimiter
}

// routes wires every URL to its handler. Keeping this separate from main()
// lets the tests build exactly the same router.
func (a *App) routes(l Limiters) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.indexPage)

	// registration
	mux.HandleFunc("/register/request-otp", l.OTP.Middleware(a.requestOTP))
	mux.HandleFunc("/register/verify", l.Verify.Middleware(a.verifyAndRegister))

	// login + logged-in features
	mux.HandleFunc("/api/login", l.Login.Middleware(a.login))
	mux.HandleFunc("/api/logout", l.API.Middleware(a.requireAuth(a.logout)))
	mux.HandleFunc("/api/me", l.API.Middleware(a.requireAuth(a.me)))
	mux.HandleFunc("/api/medicines", l.API.Middleware(a.requireAuth(a.medicines)))
	mux.HandleFunc("/api/reminders", l.API.Middleware(a.requireAuth(a.reminders)))
	mux.HandleFunc("/api/users/search", l.Search.Middleware(a.requireAuth(a.searchUser)))
	return mux
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// ---- config ----
	dsn := mustEnv("DATABASE_URL")
	secret := []byte(mustEnv("OTP_HMAC_SECRET")) // long random string
	addr := envOr("ADDR", ":8443")
	certFile, keyFile := os.Getenv("TLS_CERT_FILE"), os.Getenv("TLS_KEY_FILE")
	useTLS := certFile != "" && keyFile != ""

	var sms Sender
	switch envOr("SMS_PROVIDER", "log") {
	case "twilio":
		sms = NewTwilioSender(mustEnv("TWILIO_SID"), mustEnv("TWILIO_TOKEN"), mustEnv("TWILIO_FROM"))
	default:
		log.Println("WARNING: SMS_PROVIDER=log, SMS messages are printed to the log. Development only!")
		sms = LogSender{}
	}

	// ---- database ----
	store, err := NewStore(ctx, dsn)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer store.Close()
	if err := store.migrateAuth(ctx); err != nil { // sessions + medicines tables
		log.Fatalf("database migration (auth): %v", err)
	}
	if err := store.migrateReminders(ctx); err != nil { // reminders table
		log.Fatalf("database migration (reminders): %v", err)
	}

	app := &App{store: store, sms: sms, secret: secret, secureCookies: useTLS}

	// ---- rate limits (per client IP) ----
	mux := app.routes(Limiters{
		OTP:    NewIPLimiter(12*time.Second, 5),  // SMS costs money: burst 5, then 1 per 12s
		Verify: NewIPLimiter(6*time.Second, 10),  // OTP guesses
		Login:  NewIPLimiter(12*time.Second, 5),  // password guessing
		API:    NewIPLimiter(time.Second, 30),    // everything else after login
		Search: NewIPLimiter(6*time.Second, 10), // user lookups: burst 10, then 1 per 6s
	})

	// background job that sends the SMS reminders
	go app.runScheduler(ctx)

	srv := &http.Server{
		Addr:              addr,
		Handler:           securityHeaders(mux, useTLS),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if useTLS {
		log.Printf("HTTPS server listening on %s", addr)
		err = srv.ListenAndServeTLS(certFile, keyFile)
	} else {
		log.Printf("WARNING: TLS_CERT_FILE / TLS_KEY_FILE not set, serving plain HTTP on %s (development only!)", addr)
		err = srv.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
