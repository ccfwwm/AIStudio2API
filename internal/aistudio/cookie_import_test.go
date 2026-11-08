package aistudio

import (
	"encoding/json"
	"testing"
)

func TestCookieImportPreservesRenewalMaterial(t *testing.T) {
	state := StorageState{Origins: []StorageOrigin{{Origin: aiStudioOrigin}}}
	for _, name := range []string{"__Secure-1PSID", "SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID"} {
		state.Cookies = append(state.Cookies, StateCookie{Name: name, Value: "fixture", Domain: ".google.com", Path: "/", Expires: -1, SameSite: "None", Secure: true})
	}
	state.Cookies[0].PartitionKey = aiStudioOrigin
	state.SetAuthExtension(AuthExtension{Source: AuthSource{Browser: "chrome", Email: "fixture@example.invalid"}, OAuth: &ChromeOAuthMaterial{GaiaID: "fixture", RefreshToken: "fixture-token"}})
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseCookieText(string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	extension, exists, err := parsed.AuthExtension()
	if err != nil || !exists || extension.OAuth == nil || extension.OAuth.RefreshToken != "fixture-token" || extension.Source.Email != "fixture@example.invalid" {
		t.Fatal("storage-state import lost renewal credentials or account source")
	}
	if parsed.Cookies[0].PartitionKey != aiStudioOrigin {
		t.Fatal("storage-state import lost cookie partition")
	}
}

func TestDeviceBoundSessionMarkers(t *testing.T) {
	for _, test := range []struct {
		name, domain string
		want         bool
	}{
		{"__Secure-1PSIDRTS", ".google.com", true},
		{"__Secure-3PSIDRTS", ".google.com", true},
		{"__Secure-1PSIDRTS", ".youtube.com", false},
		{"__Secure-1PSID", ".google.com", false},
	} {
		state := StorageState{Cookies: []StateCookie{{Name: test.name, Domain: test.domain, Value: "fixture", Expires: 1}}}
		if state.DeviceBoundSession() != test.want {
			t.Errorf("device-bound marker %s on %s", test.name, test.domain)
		}
	}
}
