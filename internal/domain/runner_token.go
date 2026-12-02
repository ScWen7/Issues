package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RunnerToken stores the display prefix and digest of a credential owned by a User.
type RunnerToken struct {
	TokenSHA256 string     `json:"-"`
	TokenPrefix string     `json:"tokenPrefix"`
	UserID      string     `json:"userId"`
	Label       string     `json:"label"`
	CreatedAt   time.Time  `json:"createdAt"`
	RevokedAt   *time.Time `json:"revokedAt,omitempty"`
}

func RunnerTokenDigest(raw string) string {
	hash := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(hash[:])
}

// NewRunnerToken returns the plaintext once, separately from the persistable token.
func NewRunnerToken(userID, label string) (raw string, tok RunnerToken, err error) {
	if strings.TrimSpace(userID) == "" {
		return "", RunnerToken{}, errors.New("Runner 令牌缺少所属用户")
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", RunnerToken{}, err
	}
	raw = "aprun_" + base64.RawURLEncoding.EncodeToString(secret[:])
	return raw, RunnerToken{
		TokenSHA256: RunnerTokenDigest(raw), TokenPrefix: raw[:10],
		UserID: userID, Label: label, CreatedAt: time.Now().UTC(),
	}, nil
}

// ParsePublicBaseURL accepts the HTTP(S) origin advertised to members.
func ParsePublicBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return nil, errors.New("public URL 须为 HTTP 或 HTTPS 服务地址")
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() {
			return nil, errors.New("public URL 的 IPv6 地址不合法")
		}
	} else if strings.ContainsAny(host, ":[]") {
		return nil, errors.New("public URL 的主机地址不合法")
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("public URL 的端口不能为空")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("public URL 的端口不合法")
		}
	}
	u.Path = ""
	return u, nil
}
