package mcp

import (
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"strings"
	"time"

	ontocrypto "github.com/acme/ontology/internal/crypto"
)

// ConfirmTTL bounds how long a pending human confirmation stays valid.
const ConfirmTTL = 10 * time.Minute

// confirmState is carried by the client between the input_required result and the retry
// (MRTR requestState). It is HMAC-signed, so the client cannot change what was confirmed.
type confirmState struct {
	Tool    string `json:"t"`
	Args    string `json:"a"` // digest of the canonical arguments
	Caller  string `json:"c"`
	Expires int64  `json:"e"`
	Nonce   string `json:"n"` // also the action's idempotency key
	Alg     string `json:"g,omitempty"`
}

var errBadState = errors.New("the confirmation is invalid or has expired; call the tool again")

// argsHash fingerprints arguments; encoding/json sorts map keys, so equal arguments hash equally.
func argsHash(alg string, args map[string]any) string {
	b, _ := json.Marshal(args)
	return ontocrypto.HashHex(alg, b)
}

func signWithAlg(secret []byte, alg, payload string) string {
	norm := ontocrypto.NormalizeHashAlg(alg)
	m := hmac.New(func() hash.Hash { return ontocrypto.NewHash(norm) }, secret)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func newState(secret []byte, tool string, args map[string]any, caller string, now time.Time) (string, confirmState) {
	var n [16]byte
	_, _ = rand.Read(n[:])
	alg := ontocrypto.DefaultHashAlg()
	st := confirmState{
		Tool:    tool,
		Args:    argsHash(alg, args),
		Caller:  caller,
		Expires: now.Add(ConfirmTTL).Unix(),
		Nonce:   hex.EncodeToString(n[:]),
		Alg:     alg,
	}
	b, _ := json.Marshal(st)
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + signWithAlg(secret, alg, payload), st
}

// verifyState checks signature, expiry, and that tool, arguments and caller are unchanged.
func verifyState(secret []byte, token, tool string, args map[string]any, caller string, now time.Time) (*confirmState, error) {
	payload, mac, ok := strings.Cut(token, ".")
	if !ok {
		return nil, errBadState
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, errBadState
	}
	var st confirmState
	if json.Unmarshal(b, &st) != nil {
		return nil, errBadState
	}
	alg := ontocrypto.NormalizeHashAlg(st.Alg)
	if !hmac.Equal([]byte(signWithAlg(secret, alg, payload)), []byte(mac)) {
		return nil, errBadState
	}
	if now.Unix() > st.Expires {
		return nil, errBadState
	}
	if st.Tool != tool || st.Caller != caller || st.Args != argsHash(alg, args) {
		return nil, errBadState
	}
	return &st, nil
}
