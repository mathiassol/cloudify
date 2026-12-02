package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// signedToken is a stateless, MAC-protected token. Being self-validating lets
// any node accept a session minted on another node before replication lands.
type signedToken struct {
	Kind    string          `json:"k"`
	Subject string          `json:"s,omitempty"`
	UserID  string          `json:"u,omitempty"`
	Issued  int64           `json:"i"`
	Expires int64           `json:"e"`
	Data    json.RawMessage `json:"d,omitempty"`
}

var errBadToken = errors.New("invalid or expired token")

func (m *Module) sign(t signedToken) string {
	t.Issued = time.Now().Unix()
	body, _ := json.Marshal(t)
	b := base64.RawURLEncoding.EncodeToString(body)
	mac := base64.RawURLEncoding.EncodeToString(m.keys.MAC([]byte("tok:" + b)))
	return "cfy_" + t.Kind + "_" + b + "." + mac
}

func (m *Module) verify(kind, tok string) (signedToken, error) {
	var t signedToken
	prefix := "cfy_" + kind + "_"
	if !strings.HasPrefix(tok, prefix) {
		return t, errBadToken
	}
	rest := tok[len(prefix):]
	dot := strings.LastIndexByte(rest, '.')
	if dot < 0 {
		return t, errBadToken
	}
	mac, err := base64.RawURLEncoding.DecodeString(rest[dot+1:])
	if err != nil || !m.keys.Verify([]byte("tok:"+rest[:dot]), mac) {
		return t, errBadToken
	}
	body, err := base64.RawURLEncoding.DecodeString(rest[:dot])
	if err != nil || json.Unmarshal(body, &t) != nil || t.Kind != kind {
		return t, errBadToken
	}
	if time.Now().Unix() > t.Expires {
		return t, errBadToken
	}
	return t, nil
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
