package multicaplugin

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func signTestHook(timestamp string, body []byte) (string, string) {
	key := []byte("0123456789abcdef0123456789abcdef")
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s.", timestamp)
	mac.Write(body)
	return "whsec_" + hex.EncodeToString(key), "v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyHookSignature(t *testing.T) {
	now := time.Unix(1800000000, 0)
	body := []byte("{}")
	for _, tc := range []struct {
		name, stamp string
		ok          bool
	}{
		{"valid", "1800000000", true}, {"old limit", "1799999700", true},
		{"future limit", "1800000300", true}, {"expired", "1799999699", false},
		{"future", "1800000301", false}, {"far future", "9223372036854775807", false},
		{"invalid timestamp", "invalid", false}, {"missing timestamp", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, sig := signTestHook(tc.stamp, body)
			err := VerifyHookSignature(key, tc.stamp, body, sig, now)
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
	stamp := strconv.FormatInt(now.Unix(), 10)
	key, sig := signTestHook(stamp, body)
	for _, tc := range []struct{ name, key, sig string }{
		{"empty key", "", sig}, {"blank key", " ", sig}, {"empty key bytes", "whsec_", sig},
		{"invalid key", "whsec_bad!", sig}, {"missing signature", key, ""},
		{"invalid signature", key, "v1=xyz"}, {"wrong signature", key, strings.Repeat("00", sha256.Size)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := VerifyHookSignature(tc.key, stamp, body, tc.sig, now); err == nil {
				t.Fatal("accepted invalid signature or key")
			}
		})
	}
}

func TestResolveAuth(t *testing.T) {
	const configured = "https://API.example.test/v1"
	c := NewMulticaClient("", Credentials{PluginAPIURL: configured, InstallToken: "installation"})
	for _, tc := range []struct{ base, token, want string }{
		{"", "", "installation"}, {"https://api.example.test:443/v2/", "", "installation"},
		{configured, "callback", "callback"}, {"http://other.example.test", "callback", "callback"},
		{"https://other.example.test", "", ""}, {"http://api.example.test", "", ""},
		{"https://api.example.test:444", "", ""}, {"relative/path", "callback", ""},
		{"file://example.test", "callback", ""}, {"http://:80", "callback", ""}, {"%%%", "callback", ""},
	} {
		base, token, err := c.resolveAuth(tc.base, tc.token)
		if (err == nil) != (tc.want != "") || token != tc.want || (err != nil && base != "") {
			t.Errorf("unexpected resolution for %q: err=%v", tc.base, err)
		}
	}
}

func TestClientSendsOnlyExplicitTokenToOtherOrigin(t *testing.T) {
	var calls atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer callback" {
			t.Error("unexpected credential at callback origin")
		}
		fmt.Fprint(w, "{}")
	}))
	defer other.Close()
	configured := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer configured.Close()
	c := NewMulticaClient("", Credentials{PluginAPIURL: configured.URL, InstallToken: "installation"})
	for _, base := range []string{other.URL, configured.URL} {
		if _, err := c.FetchIssue(t.Context(), base, "", "test"); err == nil {
			t.Fatal("expected origin refusal or redirect error")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("unexpected request at callback origin")
	}
	if _, err := c.FetchIssue(t.Context(), other.URL, "callback", "test"); err != nil || calls.Load() != 1 {
		t.Fatalf("explicit callback failed: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type observedBody struct {
	*strings.Reader
	closed bool
}

func (b *observedBody) Close() error { b.closed = true; return nil }

func TestClientBoundsResponsesAndSanitizesErrors(t *testing.T) {
	ctx := context.Background()
	c := NewMulticaClient("", Credentials{PluginAPIURL: "https://api.example.test", InstallToken: "private-install", SigningSecret: "private-signing"})
	const private = "private-install private-callback private-signing"
	var body *observedBody
	status, response := http.StatusInternalServerError, private
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body = &observedBody{Reader: strings.NewReader(response)}
		return &http.Response{StatusCode: status, Body: body}, nil
	})
	for _, call := range []func() error{
		func() error { _, err := c.FetchIssue(ctx, "", "", "i"); return err },
		func() error { _, err := c.ListComments(ctx, "", "private-callback", "i"); return err },
		func() error { _, err := c.TransitionIssue(ctx, "", "", "i", "coding", nil, ""); return err },
		func() error { return c.PostComment(ctx, "", "", "i", "note") },
		func() error { return c.PutWorkspaceStorage(ctx, "key", "value") },
	} {
		if err := call(); err == nil || strings.Contains(err.Error(), "private-") || !body.closed {
			t.Fatal("expected a sanitized error and closed body")
		}
	}
	status, response = http.StatusOK, "{}"+strings.Repeat(" ", (1<<20)+32)
	if _, err := c.FetchIssue(ctx, "", "", "i"); err == nil || !body.closed || body.Len() == 0 {
		t.Fatal("oversized response was accepted, read to EOF, or left open")
	}
}

func TestCredentialsReloadConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte("{\"install_token\":\"test-install\",\"signing_secret\":\"test-signing\"}"), 0600); err != nil {
		t.Fatal(err)
	}
	c := NewMulticaClient(path, Credentials{PluginAPIURL: "https://configured.test"})
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			c.Reload()
			if creds := c.Credentials(); creds.InstallToken != "test-install" || creds.SigningSecret != "test-signing" {
				t.Error("credentials did not reload together")
			}
		})
	}
	wg.Wait()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if creds := c.Credentials(); creds.SigningSecret != "" || creds.InstallToken != "" {
		t.Fatal("deleted credential file still active")
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if creds := c.Credentials(); creds.SigningSecret != "" || creds.InstallToken != "" {
		t.Fatal("removed credentials still active")
	}
}
