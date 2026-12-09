package gettoken

import (
	"context"
	"fmt"
	"testing"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/openshift/oc/pkg/cli/gettoken/tokencache"
)

type fakeAuthenticator struct {
	verifyTokenErr error
	verifyExpiry   time.Time

	refreshIDToken      string
	refreshRefreshToken string
	refreshExpiry       time.Time
	refreshErr          error
	refreshCalled       bool

	authCodeIDToken      string
	authCodeRefreshToken string
	authCodeExpiry       time.Time
	authCodeErr          error
	authCodeCalled       bool
}

func (f *fakeAuthenticator) GetTokenByAuthCode(ctx context.Context, callbackAddress string, localServerReadyChan chan<- string) (string, string, time.Time, error) {
	f.authCodeCalled = true
	return f.authCodeIDToken, f.authCodeRefreshToken, f.authCodeExpiry, f.authCodeErr
}

func (f *fakeAuthenticator) Refresh(ctx context.Context, refreshToken string) (string, string, time.Time, error) {
	f.refreshCalled = true
	return f.refreshIDToken, f.refreshRefreshToken, f.refreshExpiry, f.refreshErr
}

func (f *fakeAuthenticator) VerifyToken(ctx context.Context, token *oauth2.Token, nonce string) (string, time.Time, error) {
	return "", f.verifyExpiry, f.verifyTokenErr
}

func TestGetTokenCachedTokenVerificationFallsThroughToRefresh(t *testing.T) {
	tests := []struct {
		name            string
		verifyTokenErr  error
		cache           *tokencache.Set
		wantRefreshCall bool
	}{
		{
			name:            "expired cached token falls through to refresh",
			verifyTokenErr:  &gooidc.TokenExpiredError{},
			cache:           &tokencache.Set{IDToken: "cached-id-token", RefreshToken: "cached-refresh-token"},
			wantRefreshCall: true,
		},
		{
			name:            "signature verification failure falls through to refresh",
			verifyTokenErr:  fmt.Errorf("failed to verify signature: failed to verify id token signature"),
			cache:           &tokencache.Set{IDToken: "cached-id-token", RefreshToken: "cached-refresh-token"},
			wantRefreshCall: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeAuthenticator{
				verifyTokenErr:      tc.verifyTokenErr,
				refreshIDToken:      "new-id-token",
				refreshRefreshToken: "new-refresh-token",
				refreshExpiry:       time.Now().Add(time.Hour),
			}

			o := &GetTokenOptions{authenticator: fake}

			alreadyValid, idToken, refreshToken, _, err := o.getToken(context.Background(), tc.cache)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !fake.refreshCalled {
				t.Fatalf("expected refresh to be attempted after cached token verification failure")
			}
			if fake.authCodeCalled {
				t.Fatalf("auth code flow should not be attempted when refresh succeeds")
			}
			if alreadyValid {
				t.Fatalf("expected alreadyValid to be false when token was refreshed")
			}
			if idToken != "new-id-token" || refreshToken != "new-refresh-token" {
				t.Fatalf("expected refreshed tokens to be returned, got idToken=%q refreshToken=%q", idToken, refreshToken)
			}
		})
	}
}

func TestGetTokenCachedTokenVerificationSuccess(t *testing.T) {
	expiry := time.Now().Add(time.Hour)
	fake := &fakeAuthenticator{verifyExpiry: expiry}
	o := &GetTokenOptions{authenticator: fake}

	cache := &tokencache.Set{IDToken: "cached-id-token", RefreshToken: "cached-refresh-token"}
	alreadyValid, idToken, refreshToken, gotExpiry, err := o.getToken(context.Background(), cache)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !alreadyValid {
		t.Fatalf("expected alreadyValid to be true")
	}
	if idToken != cache.IDToken || refreshToken != cache.RefreshToken || !gotExpiry.Equal(expiry) {
		t.Fatalf("expected cached token to be returned unchanged")
	}
	if fake.refreshCalled || fake.authCodeCalled {
		t.Fatalf("refresh and auth code flow should not be attempted when cached token verifies")
	}
}

func TestGetTokenFallsBackToAuthCodeWhenRefreshFails(t *testing.T) {
	fake := &fakeAuthenticator{
		verifyTokenErr:  fmt.Errorf("failed to verify signature: failed to verify id token signature"),
		refreshErr:      fmt.Errorf("refresh token is invalid"),
		authCodeIDToken: "auth-code-id-token",
	}
	o := &GetTokenOptions{authenticator: fake, authenticationTimeout: time.Minute}

	cache := &tokencache.Set{IDToken: "cached-id-token", RefreshToken: "cached-refresh-token"}
	_, idToken, _, _, err := o.getToken(context.Background(), cache)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !fake.authCodeCalled {
		t.Fatalf("expected auth code flow to be attempted after refresh failure")
	}
	if idToken != "auth-code-id-token" {
		t.Fatalf("expected auth code id token to be returned, got %q", idToken)
	}
}
