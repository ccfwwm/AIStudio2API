package camoufoxnative

import (
	"testing"
	"time"
)

func TestTOTPAtRFC6238SHA1(t *testing.T) {
	got := totpAt("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", time.Unix(59, 0))
	if got != "287082" {
		t.Fatalf("totpAt() = %q, want 287082", got)
	}
}

func TestTOTPAtRejectsInvalidSecret(t *testing.T) {
	if got := totpAt("invalid!", time.Unix(59, 0)); got != "" {
		t.Fatalf("totpAt() = %q for invalid secret", got)
	}
}

func TestPreferredVerificationOptionChoosesAuthenticatorFirst(t *testing.T) {
	body := "Choose how to sign in. Get a verification code from the Google Authenticator app. Try another way."
	if got := preferredVerificationOption(body, true); got != `authenticator|身份验证器` {
		t.Fatalf("preferredVerificationOption() = %q, want authenticator", got)
	}
}

func TestPreferredVerificationOptionMatchesShortAuthenticatorLabel(t *testing.T) {
	body := "Choose how to sign in. Use your Google Authenticator app to get a code."
	if got := preferredVerificationOption(body, true); got != `authenticator|身份验证器` {
		t.Fatalf("preferredVerificationOption() = %q, want authenticator", got)
	}
}

func TestPreferredVerificationOptionDoesNotAssumeTOTP(t *testing.T) {
	body := "Choose how to sign in. Get a verification code from Google Authenticator. Try another way."
	if got := preferredVerificationOption(body, false); got != `^(try another way|试试其他方式|尝试其他方式)$` {
		t.Fatalf("preferredVerificationOption() = %q, want fallback option", got)
	}
}
