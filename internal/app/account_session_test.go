package app

import (
	"context"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/api"
	"github.com/Mag1cFall/AIStudio2API/internal/chromeauth"
)

func TestAccountSessionRejectsDifferentGoogleIdentity(t *testing.T) {
	account := &aistudio.Account{ID: "target@example.invalid", Config: aistudio.DefaultAccountConfig("target@example.invalid")}
	account.Config.Proxy = "http://127.0.0.1:8080"
	requestedProxy := "http://127.0.0.1:8081"
	called := false
	admin := &runtimeAdmin{
		pool: aistudio.NewAccountPool([]*aistudio.Account{account}, 1),
		verifySession: func(_ context.Context, _ *aistudio.StorageState, proxy string, authUser int) (chromeauth.Verification, error) {
			called = true
			if proxy != requestedProxy {
				t.Fatalf("verification proxy = %q, want supplied account proxy", proxy)
			}
			if authUser != 2 {
				t.Fatal("verification did not use the supplied Google session index")
			}
			return chromeauth.Verification{Email: "different@example.invalid", ModelCount: 46}, nil
		},
	}
	// No worker manager or backing files: identity rejection must happen before any
	// worker reset, file write or account status change can occur.
	_, err := admin.UpdateAccountSession(t.Context(), account.ID, api.AccountStateInput{AuthUser: 2, Proxy: requestedProxy})
	if err == nil || !called {
		t.Fatal("session with a different Google identity was accepted")
	}
	if len(account.StorageState.Cookies) != 0 {
		t.Fatal("rejected session changed the account")
	}
}
