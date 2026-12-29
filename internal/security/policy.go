package security

import (
	"fmt"
	"strings"
)

// DefaultMinPasswordLength is the floor when PASSWORD_MIN_LENGTH is
// unset. Ten, up from the old eight: length is the cheapest strength
// there is, and the common-password list below catches the short
// passwords people actually pick.
const DefaultMinPasswordLength = 10

// MaxPasswordLength caps hashing input. Argon2's cost is fixed by its
// parameters, but there is no reason to hash a megabyte of "password";
// 128 characters is far beyond any real passphrase or manager output.
const MaxPasswordLength = 128

// ValidatePassword checks a NEW password (register / reset) against
// the policy. It is never applied at login, so existing accounts with
// older, shorter passwords keep working — they only meet the policy
// when they next set a password. email and handle may be empty; when
// given, the password may not simply be the account's own identifiers.
func ValidatePassword(password string, minLength int, email, handle string) error {
	if minLength <= 0 {
		minLength = DefaultMinPasswordLength
	}
	if len(password) < minLength {
		return fmt.Errorf("password must be at least %d characters", minLength)
	}
	if len(password) > MaxPasswordLength {
		return fmt.Errorf("password must be at most %d characters", MaxPasswordLength)
	}
	lower := strings.ToLower(password)
	if isCommonPassword(lower) {
		return fmt.Errorf("that password is too common — please choose a less predictable one")
	}
	if handle != "" && lower == strings.ToLower(handle) {
		return fmt.Errorf("password must not be your handle")
	}
	if email != "" {
		local, _, _ := strings.Cut(strings.ToLower(email), "@")
		if local != "" && (lower == local || lower == strings.ToLower(email)) {
			return fmt.Errorf("password must not be your email address")
		}
	}
	// "aaaaaaaaaa" / "1111111111" pass a length check and nothing else.
	if allSameRune(password) {
		return fmt.Errorf("that password is too predictable — please mix it up a little")
	}
	return nil
}

func allSameRune(s string) bool {
	var first rune
	for i, r := range s {
		if i == 0 {
			first = r
		} else if r != first {
			return false
		}
	}
	return len(s) > 0
}

// isCommonPassword checks the password, and the password with trailing
// digits/punctuation stripped ("password123!" -> "password"), against
// the deny list — appending "123" to a banned word does not make it a
// new password.
func isCommonPassword(lower string) bool {
	if commonPasswords[lower] {
		return true
	}
	base := strings.TrimRight(lower, "0123456789!@#$%^&*._-")
	return base != lower && len(base) >= 4 && commonPasswords[base]
}

// commonPasswords is a short deny list of the passwords credential-
// stuffing lists try first (plus obvious Naija Stream / Nigeria
// guesses). It is a floor, not a substitute for a breached-password
// service (e.g. Have I Been Pwned's k-anonymity API) if signups grow.
var commonPasswords = map[string]bool{
	"password": true, "passw0rd": true, "password1": true,
	"123456": true, "1234567": true, "12345678": true, "123456789": true,
	"1234567890": true, "123123123": true, "1111111111": true,
	"qwerty": true, "qwerty123": true, "qwertyuiop": true,
	"abc123456": true, "abcd1234": true, "1q2w3e4r": true,
	"1q2w3e4r5t": true, "qazwsxedc": true, "zxcvbnm123": true,
	"letmein123": true, "welcome123": true, "admin12345": true,
	"administrator": true, "login12345": true, "user123456": true,
	"iloveyou1": true, "iloveyou123": true, "sunshine1": true,
	"princess1": true, "football1": true, "baseball1": true,
	"basketball": true, "superman1": true, "batman1234": true,
	"dragon1234": true, "monkey1234": true, "shadow1234": true,
	"master1234": true, "killer1234": true, "hunter1234": true,
	"charlie123": true, "aa12345678": true, "donald1234": true,
	"freedom123": true, "whatever1": true, "trustno1x": true,
	"starwars1": true, "computer1": true, "internet1": true,
	"michelle1": true, "jessica123": true, "pepper1234": true,
	"123456789a": true, "9876543210": true, "0987654321": true,
	"password123": true, "password1234": true, "p@ssw0rd123": true,
	"changeme123": true, "secret1234": true, "default123": true,
	"naijastream": true, "naija12345": true, "nigeria123": true,
	"lagos12345": true, "abuja12345": true, "africa1234": true,
	"stream1234": true, "creator123": true, "welcome2024": true,
	"welcome2025": true, "welcome2026": true, "password2024": true,
	"password2025": true, "password2026": true, "qwerty2024": true,
	"football123": true, "arsenal123": true, "chelsea123": true,
	"liverpool1": true, "manchester": true, "barcelona1": true,
	"realmadrid": true, "jesus12345": true, "godbless123": true,
	"blessed123": true, "grace12345": true, "faith12345": true,
	"money12345": true, "success123": true, "winner1234": true,
	"king123456": true, "queen12345": true, "prince1234": true,
	"love123456": true, "happy12345": true, "smile12345": true,
	"family1234": true, "friend1234": true, "sunday1234": true,
	"monday1234": true, "january123": true, "december12": true,
}
