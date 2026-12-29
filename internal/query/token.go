package query

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

// pageToken is what a page token holds: the object to continue after. It is bound to the query and ontology version
// so that it cannot be replayed against a different filter, order or schema.
type pageToken struct {
	After   *objstore.Position `json:"a"`
	Version int64              `json:"v"`
	Query   string             `json:"q"`
}

// pageTokenPrefix names the format of the tokens, and is authenticated with their content.
const pageTokenPrefix = "p1."

// PageTokens encrypts page tokens. A search that checks objects one by one may stop at one that the caller must not
// see, so the position in the token, with the primary key and sort values of that object, has to stay unreadable.
type PageTokens struct{ aead cipher.AEAD }

// NewPageTokens uses key, which has 32 bytes and is the same for all replicas.
func NewPageTokens(key []byte) (*PageTokens, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("page token key has %d bytes, want 32", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	return &PageTokens{aead: aead}, err
}

// LoadPageTokens reads the key that all replicas share from the database. The first one to start creates it.
func LoadPageTokens(ctx context.Context, db *pgxpool.Pool) (*PageTokens, error) {
	if _, err := db.Exec(ctx, `INSERT INTO query.page_token_key (key) VALUES ($1) ON CONFLICT DO NOTHING`, randomKey()); err != nil {
		return nil, fmt.Errorf("page token key: %w", err)
	}
	var key []byte
	if err := db.QueryRow(ctx, `SELECT key FROM query.page_token_key`).Scan(&key); err != nil {
		return nil, fmt.Errorf("page token key: %w", err)
	}
	return NewPageTokens(key)
}

func randomKey() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	return key
}

// processTokens serve a Service that is not given any. Their tokens are valid in this process only.
var processTokens = sync.OnceValue(func() *PageTokens {
	t, err := NewPageTokens(randomKey())
	if err != nil {
		panic(err)
	}
	return t
})

func (s *Service) pageTokens() *PageTokens {
	if s.PageTokens != nil {
		return s.PageTokens
	}
	return processTokens()
}

func queryHash(typ string, req SearchRequest) string {
	b, _ := json.Marshal(struct {
		T string
		W any
		O any
	}{typ, req.Where, req.OrderBy})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (t *PageTokens) encode(after *objstore.Position, version int64, hash string) string {
	b, _ := json.Marshal(pageToken{After: after, Version: version, Query: hash})
	nonce := make([]byte, t.aead.NonceSize())
	_, _ = rand.Read(nonce) // never fails
	return pageTokenPrefix + base64.RawURLEncoding.EncodeToString(t.aead.Seal(nonce, nonce, b, []byte(pageTokenPrefix)))
}

// decode returns the position to continue after, nil when there is no token.
func (t *PageTokens) decode(tok string, version int64, hash string) (*objstore.Position, error) {
	if tok == "" {
		return nil, nil
	}
	sealed, ok := strings.CutPrefix(tok, pageTokenPrefix)
	if !ok && countsObjects(tok) {
		return nil, apperr.New(http.StatusConflict, "PAGE_TOKEN_EXPIRED",
			"the page token was issued before an upgrade; start the search again")
	}
	malformed := apperr.BadRequest("INVALID_PAGE_TOKEN", "the page token is malformed")
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if !ok || err != nil || len(raw) < t.aead.NonceSize() {
		return nil, malformed
	}
	nonce, box := raw[:t.aead.NonceSize()], raw[t.aead.NonceSize():]
	b, err := t.aead.Open(nil, nonce, box, []byte(pageTokenPrefix))
	var pt pageToken
	if err != nil || json.Unmarshal(b, &pt) != nil || pt.After == nil {
		return nil, malformed
	}
	if pt.Version != version || pt.Query != hash {
		return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "the page token belongs to a different query or ontology version; start over")
	}
	return pt.After, nil
}

// countsObjects recognizes the tokens of earlier releases, which held the number of objects to skip.
func countsObjects(tok string) bool {
	b, err := base64.RawURLEncoding.DecodeString(tok)
	var old struct {
		Offset *int `json:"o"`
	}
	return err == nil && json.Unmarshal(b, &old) == nil && old.Offset != nil
}

// searchTokenPrefix authenticates encrypted search-cursor page tokens.
const searchTokenPrefix = "s1."

type searchCursor struct {
	Score float64 `json:"s"`
	Type  string  `json:"t,omitempty"`
	PK    string  `json:"pk"`
}

type searchPageTokenPayload struct {
	Cursor  searchCursor `json:"c"`
	Version int64        `json:"v"`
	Query   string       `json:"q"`
}

func searchQueryHash(mode, typ, queryText string, where *objstore.Where, rerank bool, rerankTopN int) string {
	b, _ := json.Marshal(struct {
		M string
		T string
		Q string
		W any
		R bool
		N int
	}{mode, typ, queryText, where, rerank, rerankTopN})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (t *PageTokens) encodeSearchCursor(cur searchCursor, version int64, hash string) string {
	b, _ := json.Marshal(searchPageTokenPayload{Cursor: cur, Version: version, Query: hash})
	nonce := make([]byte, t.aead.NonceSize())
	_, _ = rand.Read(nonce) // never fails
	return searchTokenPrefix + base64.RawURLEncoding.EncodeToString(t.aead.Seal(nonce, nonce, b, []byte(searchTokenPrefix)))
}

func (t *PageTokens) decodeSearchCursor(tok string, version int64, hash string) (*searchCursor, error) {
	if tok == "" {
		return nil, nil
	}
	sealed, ok := strings.CutPrefix(tok, searchTokenPrefix)
	malformed := apperr.BadRequest("INVALID_PAGE_TOKEN", "the search page token is malformed")
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if !ok || err != nil || len(raw) < t.aead.NonceSize() {
		return nil, malformed
	}
	nonce, box := raw[:t.aead.NonceSize()], raw[t.aead.NonceSize():]
	b, err := t.aead.Open(nil, nonce, box, []byte(searchTokenPrefix))
	var pt searchPageTokenPayload
	if err != nil || json.Unmarshal(b, &pt) != nil || pt.Cursor.PK == "" {
		return nil, malformed
	}
	if pt.Version != version || pt.Query != hash {
		return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "the search page token belongs to a different query or ontology version; start over")
	}
	return &pt.Cursor, nil
}
