package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestPublishSignedReceipt(t *testing.T) {
	const secret = "test-only"
	ref := domain.ExternalRef{Adapter: "gitlab", ExternalKey: "acme/tools!3"}
	receipt := domain.DeliveryReceipt{AgreementVersion: 2, HeadCommit: "abc", ChangeScope: []string{"a.md"}, CheckerPassed: true}
	start := time.Now()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("expected a JSON POST")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		sig, ok := strings.CutPrefix(r.Header.Get("X-AgentPlatform-Signature"), "sha256=")
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(raw)
		digest, err := hex.DecodeString(sig)
		if err != nil || !ok || !hmac.Equal(mac.Sum(nil), digest) {
			t.Error("incorrect signature")
		}
		var data struct {
			Ref     domain.ExternalRef
			Receipt domain.DeliveryReceipt
			SentAt  time.Time
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Error(err)
		}
		if data.Ref != ref || !reflect.DeepEqual(data.Receipt, receipt) || data.SentAt.Before(start) || data.SentAt.After(time.Now()) {
			t.Errorf("unexpected payload %+v", data)
		}
		w.WriteHeader(204)
	}))
	defer s.Close()
	a := Adapter{EndpointURL: s.URL, Secret: secret, HTTPClient: s.Client()}
	if err := a.PublishDeliveryReceipt(t.Context(), ref, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := a.FetchIssue(t.Context(), "anything"); err == nil || err.Error() != "webhook 仅支持回执推送" {
		t.Errorf("fetch error: %v", err)
	}
}

func TestPublishErrors(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/success", http.StatusTemporaryRedirect)
		case "/success":
			t.Error("redirect followed")
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer s.Close()
	for _, tc := range []struct{ endpoint, secret, want string }{{s.URL, "test", "502"}, {s.URL + "/redirect", "test", "307"}, {s.URL, "", "secret"}} {
		a := Adapter{EndpointURL: tc.endpoint, Secret: tc.secret}
		if err := a.PublishDeliveryReceipt(t.Context(), domain.ExternalRef{}, domain.DeliveryReceipt{}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("expected %s: %v", tc.want, err)
		}
	}
}
