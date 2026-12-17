package idgen

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	crockfordBase32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	snowflakeEpoch  = int64(1704067200000) // 2024-01-01T00:00:00Z in ms
	workerIDBits    = 10
	sequenceBits    = 12
	maxWorkerID     = (1 << workerIDBits) - 1
	maxSequence     = (1 << sequenceBits) - 1
)

// NewUUIDv7 generates an RFC 9562 time-ordered UUIDv7 via github.com/google/uuid.
func NewUUIDv7() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}

var (
	ulidMu       sync.Mutex
	ulidLastMS   uint64
	ulidLastRand [10]byte
)

// NewULID generates a monotonically ordered 26-character Crockford Base32 ULID.
func NewULID() string {
	ulidMu.Lock()
	defer ulidMu.Unlock()

	nowMS := uint64(time.Now().UTC().UnixMilli())
	var r [10]byte
	if nowMS <= ulidLastMS {
		nowMS = ulidLastMS
		r = ulidLastRand
		// Increment 80-bit random payload by 1 for strict monotonicity within the same ms.
		for i := len(r) - 1; i >= 0; i-- {
			r[i]++
			if r[i] != 0 {
				break
			}
		}
	} else {
		_, _ = rand.Read(r[:])
	}
	ulidLastMS = nowMS
	ulidLastRand = r

	var buf [16]byte
	buf[0] = byte(nowMS >> 40)
	buf[1] = byte(nowMS >> 32)
	buf[2] = byte(nowMS >> 24)
	buf[3] = byte(nowMS >> 16)
	buf[4] = byte(nowMS >> 8)
	buf[5] = byte(nowMS)
	copy(buf[6:], r[:])

	var out [26]byte
	// Timestamp (48 bits -> 10 chars)
	out[0] = crockfordBase32[(buf[0]&224)>>5]
	out[1] = crockfordBase32[buf[0]&31]
	out[2] = crockfordBase32[(buf[1]&248)>>3]
	out[3] = crockfordBase32[((buf[1]&7)<<2)|((buf[2]&192)>>6)]
	out[4] = crockfordBase32[(buf[2]&62)>>1]
	out[5] = crockfordBase32[((buf[2]&1)<<4)|((buf[3]&240)>>4)]
	out[6] = crockfordBase32[((buf[3]&15)<<1)|((buf[4]&128)>>7)]
	out[7] = crockfordBase32[(buf[4]&124)>>2]
	out[8] = crockfordBase32[((buf[4]&3)<<3)|((buf[5]&224)>>5)]
	out[9] = crockfordBase32[buf[5]&31]
	// Randomness (80 bits -> 16 chars)
	out[10] = crockfordBase32[(buf[6]&248)>>3]
	out[11] = crockfordBase32[((buf[6]&7)<<2)|((buf[7]&192)>>6)]
	out[12] = crockfordBase32[(buf[7]&62)>>1]
	out[13] = crockfordBase32[((buf[7]&1)<<4)|((buf[8]&240)>>4)]
	out[14] = crockfordBase32[((buf[8]&15)<<1)|((buf[9]&128)>>7)]
	out[15] = crockfordBase32[(buf[9]&124)>>2]
	out[16] = crockfordBase32[((buf[9]&3)<<3)|((buf[10]&224)>>5)]
	out[17] = crockfordBase32[buf[10]&31]
	out[18] = crockfordBase32[(buf[11]&248)>>3]
	out[19] = crockfordBase32[((buf[11]&7)<<2)|((buf[12]&192)>>6)]
	out[20] = crockfordBase32[(buf[12]&62)>>1]
	out[21] = crockfordBase32[((buf[12]&1)<<4)|((buf[13]&240)>>4)]
	out[22] = crockfordBase32[((buf[13]&15)<<1)|((buf[14]&128)>>7)]
	out[23] = crockfordBase32[(buf[14]&124)>>2]
	out[24] = crockfordBase32[((buf[14]&3)<<3)|((buf[15]&224)>>5)]
	out[25] = crockfordBase32[buf[15]&31]
	return string(out[:])
}

// SnowflakeGenerator produces time-ordered 64-bit positive integer IDs.
type SnowflakeGenerator struct {
	mu       sync.Mutex
	workerID int64
	lastMS   int64
	seq      int64
}

// NewSnowflakeGenerator creates a Snowflake generator with workerID masked to 10 bits.
func NewSnowflakeGenerator(workerID int64) *SnowflakeGenerator {
	return &SnowflakeGenerator{workerID: workerID & maxWorkerID}
}

var defaultSnowflake = NewSnowflakeGenerator(int64(os.Getpid()) & maxWorkerID)

// Next produces the next strictly increasing 64-bit Snowflake ID.
func (g *SnowflakeGenerator) Next() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now().UTC().UnixMilli()
	if now < g.lastMS {
		now = g.lastMS
	}
	if now == g.lastMS {
		g.seq = (g.seq + 1) & maxSequence
		if g.seq == 0 {
			for now <= g.lastMS {
				now = time.Now().UTC().UnixMilli()
			}
		}
	} else {
		g.seq = 0
	}
	g.lastMS = now
	return ((now - snowflakeEpoch) << (workerIDBits + sequenceBits)) |
		(g.workerID << sequenceBits) |
		g.seq
}

// NewSnowflake produces a 64-bit time-ordered Snowflake ID using the process-default worker.
func NewSnowflake() int64 {
	return defaultSnowflake.Next()
}

// DraftPlaceholder builds a deterministic-prefix temporary placeholder used inside
// Copy-on-Write scenarios before formal sequence allocation upon scenario commit.
func DraftPlaceholder(prefix string) string {
	clean := sanitizeCodeToken(prefix)
	if clean == "" {
		clean = "OBJ"
	}
	if len(clean) > 8 {
		clean = clean[:8]
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s%s-%s", DraftPrefix, strings.ToUpper(clean), strings.ToUpper(hex.EncodeToString(b[:])))
}

// IsDraftPlaceholder reports whether val is a CoW scenario temporary code placeholder.
func IsDraftPlaceholder(val string) bool {
	return strings.HasPrefix(val, DraftPrefix)
}

func randomAlphaNum(n int) string {
	if n <= 0 {
		n = 4
	}
	const alphabet = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	raw := make([]byte, n)
	_, _ = rand.Read(raw)
	var b strings.Builder
	b.Grow(n)
	for _, x := range raw {
		b.WriteByte(alphabet[int(x)%len(alphabet)])
	}
	return b.String()
}

func computeCheckChar(prefix string) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	sum := 0
	weight := 1
	for i := 0; i < len(prefix); i++ {
		c := prefix[i]
		if c == '-' || c == '_' || c == '/' {
			continue
		}
		sum += int(c) * weight
		weight = (weight % 7) + 1
	}
	return string(alphabet[sum%len(alphabet)])
}

func sanitizeCodeToken(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}
