package main

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
)

var (
	mobileRe = regexp.MustCompile(`^[6-9][0-9]{9}$`) // Indian 10-digit mobile
	otpRe    = regexp.MustCompile(`^[0-9]{6}$`)
)

// normalizeMobile strips spaces/dashes and a leading +91 / 91 / 0.
func normalizeMobile(raw string) (string, error) {
	m := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(raw)
	m = strings.TrimPrefix(m, "+")
	if len(m) == 12 && strings.HasPrefix(m, "91") {
		m = m[2:]
	} else if len(m) == 11 && strings.HasPrefix(m, "0") {
		m = m[1:]
	}
	if !mobileRe.MatchString(m) {
		return "", errors.New("invalid mobile number: enter a valid 10-digit number")
	}
	return m, nil
}

func validatePassword(p string) error {
	// bcrypt only uses the first 72 bytes, so cap the length
	if len(p) < 8 || len(p) > 72 {
		return errors.New("password must be 8 to 72 characters long")
	}
	var upper, lower, digit, special bool
	for _, r := range p {
		switch {
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsLower(r):
			lower = true
		case unicode.IsDigit(r):
			digit = true
		case unicode.IsPunct(r) || unicode.IsSymbol(r):
			special = true
		}
	}
	if !(upper && lower && digit && special) {
		return errors.New("password must include an uppercase letter, a lowercase letter, a digit and a special character")
	}
	return nil
}
