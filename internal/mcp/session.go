package mcp

import (
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/acme/ontology/internal/auth"
	ontocrypto "github.com/acme/ontology/internal/crypto"
)

// DefaultSessionTTL bounds how long a stateless HMAC-signed Mcp-Session-Id remains valid.
const DefaultSessionTTL = 12 * time.Hour

const maxRevokedSessionEntries = 4096

var (
	errSessionInvalid       = errors.New("MCP session is invalid, expired, or has been closed")
	errSessionCallerInvalid = errors.New("MCP session does not belong to the authenticated principal")
)

// sessionState is encoded inside the stateless Mcp-Session-Id token so any horizontally scaled
// replica can verify protocol version, negotiated client capabilities, and caller binding without
// sticky sessions or database round-trips.
type sessionState struct {
	Version      string                     `json:"v"`
	CallerDigest string                     `json:"c"`
	Capabilities map[string]json.RawMessage `json:"cap,omitempty"`
	Alg          string                     `json:"alg"`
	Issued       int64                      `json:"iat"`
	Expires      int64                      `json:"exp"`
	Nonce        string                     `json:"n"`
}

func (s *Server) sessionTTL() time.Duration {
	if s.SessionTTL > 0 {
		return s.SessionTTL
	}
	return DefaultSessionTTL
}

// sessionSecret returns ConfirmSecret (ONTO_MCP_CONFIRM_SECRET) when configured, falling back to
// a per-process ephemeral 32-byte random key when omitted in local tests.
func (s *Server) sessionSecret() []byte {
	if len(s.ConfirmSecret) >= 16 {
		return s.ConfirmSecret
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if len(s.ephemeralKey) == 0 {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		s.ephemeralKey = key
	}
	return s.ephemeralKey
}

func callerSessionDigest(alg string, p auth.Principal) string {
	org := p.OrgID
	if org == "" {
		org = "default"
	}
	return ontocrypto.HashHex(alg, []byte(org+":"+p.ID))
}

func (s *Server) issueSessionToken(version string, caps map[string]json.RawMessage, p auth.Principal, now time.Time) string {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	alg := ontocrypto.DefaultHashAlg()
	st := sessionState{
		Version:      version,
		CallerDigest: callerSessionDigest(alg, p),
		Capabilities: caps,
		Alg:          alg,
		Issued:       now.Unix(),
		Expires:      now.Add(s.sessionTTL()).Unix(),
		Nonce:        hex.EncodeToString(nonce[:]),
	}
	raw, _ := json.Marshal(st)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	tag := signWithAlg(s.sessionSecret(), alg, "mcp-session:"+payload)
	return payload + "." + tag
}

func (s *Server) parseSessionToken(token string, now time.Time) (*sessionState, error) {
	payload, tag, ok := strings.Cut(strings.TrimSpace(token), ".")
	if !ok || payload == "" || tag == "" {
		return nil, errSessionInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, errSessionInvalid
	}
	var st sessionState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, errSessionInvalid
	}
	if !IsSupportedProtocolVersion(st.Version) || st.Nonce == "" {
		return nil, errSessionInvalid
	}
	alg := ontocrypto.NormalizeHashAlg(st.Alg)
	wantTag := signWithAlg(s.sessionSecret(), alg, "mcp-session:"+payload)
	if !hmac.Equal([]byte(wantTag), []byte(tag)) {
		return nil, errSessionInvalid
	}
	if now.Unix() > st.Expires {
		return nil, errSessionInvalid
	}
	if s.isSessionRevoked(st.Nonce, now) {
		return nil, errSessionInvalid
	}
	return &st, nil
}

func (s *Server) verifySessionToken(token string, p auth.Principal, now time.Time) (*sessionState, error) {
	st, err := s.parseSessionToken(token, now)
	if err != nil {
		return nil, err
	}
	alg := ontocrypto.NormalizeHashAlg(st.Alg)
	if !hmac.Equal([]byte(st.CallerDigest), []byte(callerSessionDigest(alg, p))) {
		return nil, errSessionCallerInvalid
	}
	return st, nil
}

func (s *Server) revokeSession(nonce string, expires int64, now time.Time) {
	if nonce == "" {
		return
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if s.revokedSessions == nil {
		s.revokedSessions = make(map[string]int64)
	}
	nowUnix := now.Unix()
	if len(s.revokedSessions) >= maxRevokedSessionEntries {
		for k, exp := range s.revokedSessions {
			if exp < nowUnix {
				delete(s.revokedSessions, k)
			}
		}
		// If still full, evict oldest entries to remain strictly bounded.
		if len(s.revokedSessions) >= maxRevokedSessionEntries {
			for k := range s.revokedSessions {
				delete(s.revokedSessions, k)
				if len(s.revokedSessions) < maxRevokedSessionEntries/2 {
					break
				}
			}
		}
	}
	s.revokedSessions[nonce] = expires
}

func (s *Server) isSessionRevoked(nonce string, now time.Time) bool {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	exp, ok := s.revokedSessions[nonce]
	if !ok {
		return false
	}
	if exp < now.Unix() {
		delete(s.revokedSessions, nonce)
		return false
	}
	return true
}
