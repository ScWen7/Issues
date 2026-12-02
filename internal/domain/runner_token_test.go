package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestParsePublicBaseURL(t *testing.T) {
	for raw, want := range map[string]string{
		" HTTPS://team.example/ ":     "https://team.example",
		"http://localhost:8080":       "http://localhost:8080",
		"http://127.0.0.1/":           "http://127.0.0.1",
		"https://[2001:db8::1]:8443/": "https://[2001:db8::1]:8443",
		"http://[fe80::1%25en0]":      "http://[fe80::1%25en0]",
	} {
		u, err := ParsePublicBaseURL(raw)
		if err != nil || u.String() != want {
			t.Errorf("origin %q = %v, %v; want %q", raw, u, err, want)
		}
	}
	for _, raw := range []string{
		"", "   ", "team.example", "//team.example", "ftp://team.example", "http:///path", "https://:80",
		"http://@team.example", "https://name:example@team.example", "https://team.example/path",
		"https://team.example//", "https://team.example/%2f", "https://team.example/%2e",
		"https://team.example?", "https://team.example?q=1", "https://team.example#frag", "https://team.example/#",
		"https://team.example:", "https://[::1]:", "https://team.example:0", "https://team.example:abc", "https://team.example:65536", "https://2001:db8::1",
		"https://[invalid]", "https://[::1", "http://te am.example", "http://test\n.example",
	} {
		if u, err := ParsePublicBaseURL(raw); err == nil || u != nil {
			t.Errorf("invalid origin %q accepted", raw)
		}
	}
}

func TestRunnerToken(t *testing.T) {
	raw, tok, err := NewRunnerToken("user", "本地构建")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, "aprun_") || len(tok.TokenPrefix) != 10 || !strings.HasPrefix(raw, tok.TokenPrefix) {
		t.Fatal("incorrect credential prefix")
	}
	secret, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(raw, "aprun_"))
	if err != nil || len(secret) != 32 {
		t.Fatal("incorrect secret encoding")
	}
	hash := sha256.Sum256([]byte(raw))
	if tok.TokenSHA256 != hex.EncodeToString(hash[:]) || tok.UserID != "user" || tok.Label != "本地构建" || tok.CreatedAt.IsZero() || tok.RevokedAt != nil {
		t.Fatal("incorrect issued token metadata")
	}
	data, err := json.Marshal(tok)
	if err != nil || bytes.Contains(data, []byte(raw[len(tok.TokenPrefix):])) || bytes.Contains(data, []byte(tok.TokenSHA256)) || !bytes.Contains(data, []byte(tok.TokenPrefix)) {
		t.Fatal("incorrect public token metadata")
	}
	second, _, err := NewRunnerToken("user", "本地构建")
	if err != nil || raw == second {
		t.Fatal("expected an independent token")
	}
	if _, _, err := NewRunnerToken("", ""); err == nil {
		t.Fatal("issued token without an owner")
	}
}
