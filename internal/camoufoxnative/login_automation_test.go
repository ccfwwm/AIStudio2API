package camoufoxnative

import (
	"regexp"
	"testing"
	"time"
)

func TestOptionalLoginSkipOnlyUsesOfficialHTTPSHosts(t *testing.T) {
	for _, address := range []string{
		"https://accounts.google.com/v3/signin/speedbump/passkeyenrollment",
		"https://myaccount.google.com/verification/selfie/precollection",
		"https://aistudio.google.com/onboarding",
	} {
		if optionalLoginSkipForURL(address) == "" {
			t.Errorf("skip not available on %q", address)
		}
	}
	for _, address := range []string{
		"http://myaccount.google.com/", "https://accounts.google.com.attacker.invalid/",
		"https://user@accounts.google.com/", "https://example.invalid/",
	} {
		if optionalLoginSkipForURL(address) != "" {
			t.Errorf("skip allowed on %q", address)
		}
	}
}

func TestOptionalLoginSkipDoesNotAcceptRequiredActions(t *testing.T) {
	pattern := regexp.MustCompile("(?i)" + optionalLoginSkipPattern)
	for _, label := range []string{"Not now", "Skip", "跳过", "以后再说"} {
		if !pattern.MatchString(label) {
			t.Errorf("explicit deferral %q not recognized", label)
		}
	}
	for _, label := range []string{"Continue", "Allow", "Verify", "Skip to main content", "Not now Continue"} {
		if pattern.MatchString(label) {
			t.Errorf("required or unrelated action %q matched", label)
		}
	}
}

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
