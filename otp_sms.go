package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ---------- OTP helpers ----------

// generateOTP returns a cryptographically random 6-digit code.
func generateOTP() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// hashOTP returns HMAC-SHA256(secret, mobile:code). Only the hash is stored,
// so a database leak does not reveal live OTPs.
func hashOTP(secret []byte, mobile, code string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(mobile + ":" + code))
	return hex.EncodeToString(mac.Sum(nil))
}

// ---------- SMS senders ----------

type Sender interface {
	Send(ctx context.Context, mobile, message string) error
}

// LogSender prints the message instead of sending it. DEVELOPMENT ONLY.
type LogSender struct{}

func (LogSender) Send(_ context.Context, mobile, message string) error {
	log.Printf("[DEV SMS] to %s: %s", mobile, message)
	return nil
}

// TwilioSender sends SMS through Twilio's REST API.
type TwilioSender struct {
	AccountSID string
	AuthToken  string
	From       string
	client     *http.Client
}

func NewTwilioSender(sid, token, from string) *TwilioSender {
	return &TwilioSender{
		AccountSID: sid,
		AuthToken:  token,
		From:       from,
		client:     &http.Client{Timeout: 10 * time.Second},
	}
}

func (t *TwilioSender) Send(ctx context.Context, mobile, message string) error {
	endpoint := fmt.Sprintf("https://api.twilio.com/2010-04-01/Accounts/%s/Messages.json", t.AccountSID)

	form := url.Values{}
	form.Set("To", "+91"+mobile)
	form.Set("From", t.From)
	form.Set("Body", message)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.SetBasicAuth(t.AccountSID, t.AuthToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return fmt.Errorf("twilio returned status %d", resp.StatusCode)
	}
	return nil
}
