package secrets

import (
	"context"
	"strings"
	"testing"

	ontocrypto "github.com/acme/ontology/internal/crypto"
)

func TestCipherEnvelopeSealOpenMaskAndDualModeCrypto(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	prevKey := []byte("fedcba9876543210fedcba9876543210")

	if got := FormatCipherMask("last4", "310101199001015678"); got != "****5678" {
		t.Fatalf("last4 mask = %q, want ****5678", got)
	}
	if got := FormatCipherMask("last4", "12345"); got != "********" {
		t.Fatalf("short last4 mask = %q, want ********", got)
	}
	if got := FormatCipherMask("email", "alice.chen@acme.example"); got != "a***@acme.example" {
		t.Fatalf("email mask = %q, want a***@acme.example", got)
	}
	if got := FormatCipherMask("full", "top-secret"); got != "********" {
		t.Fatalf("full mask = %q, want ********", got)
	}

	for _, profile := range []ontocrypto.Profile{ontocrypto.ProfileStandard, ontocrypto.ProfileGM} {
		t.Run(string(profile), func(t *testing.T) {
			st, err := NewStoreWithPrevious(nil, key, [][]byte{prevKey})
			if err != nil {
				t.Fatal(err)
			}
			st.Profile = profile

			env, mask, err := st.SealCipherValue(context.Background(), "piiVault", "last4", "ID-9988776655")
			if err != nil {
				t.Fatalf("SealCipherValue: %v", err)
			}
			if mask != "****6655" {
				t.Fatalf("mask = %q, want ****6655", mask)
			}
			if !strings.HasPrefix(env, CipherEnvelopePrefix+"piiVault::") {
				t.Fatalf("unexpected envelope prefix: %q", env)
			}
			if strings.Contains(env, "998877") {
				t.Fatalf("envelope leaked plaintext substring: %q", env)
			}
			if !IsCipherEnvelopeForChannel(env, "piiVault") {
				t.Fatal("expected IsCipherEnvelopeForChannel=true")
			}
			if IsCipherEnvelopeForChannel(env, "otherChan") {
				t.Fatal("expected IsCipherEnvelopeForChannel=false for wrong channel")
			}

			// Zero-key parse extracts mask without touching keys
			ch, parsedMask, _, _, ok := ParseCipherEnvelope(env)
			if !ok || ch != "piiVault" || parsedMask != "****6655" {
				t.Fatalf("ParseCipherEnvelope = (%q, %q, %v)", ch, parsedMask, ok)
			}

			// Valid decrypt recovers exact plaintext
			pt, m2, err := st.OpenCipherValue(context.Background(), "piiVault", env)
			if err != nil || pt != "ID-9988776655" || m2 != "****6655" {
				t.Fatalf("OpenCipherValue = (%q, %q, %v)", pt, m2, err)
			}

			// Cross-channel transplant attack must fail closed
			if _, _, err := st.OpenCipherValue(context.Background(), "financeVault", env); err == nil {
				t.Fatal("expected cross-channel decrypt to fail")
			}
			// Even rewriting the outer channel prefix cannot bypass inner channel-bound AEAD payload
			tampered := strings.Replace(env, "piiVault::", "financeVault::", 1)
			if _, _, err := st.OpenCipherValue(context.Background(), "financeVault", tampered); err == nil {
				t.Fatal("expected tampered outer channel prefix to fail inner channel check")
			}
		})
	}
}

func TestSealCipherUpdateKeepsWhatIsStored(t *testing.T) {
	ctx := context.Background()
	oldKey, newKey := []byte("0123456789abcdef0123456789abcdef"), []byte("fedcba9876543210fedcba9876543210")
	store, err := NewStore(nil, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := NewStoreWithPrevious(nil, newKey, [][]byte{oldKey})
	if err != nil {
		t.Fatal(err)
	}
	lost, err := NewStore(nil, newKey)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := store.SealCipherUpdate(ctx, "piiVault", "last4", "13800135678", "")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		store                           *Store
		channel, pattern, text, current string
		keep                            bool
	}{
		"same":                  {store, "piiVault", "last4", "13800135678", stored, true},
		"other text":            {store, "piiVault", "last4", "13900135678", stored, false},
		"other mask":            {store, "piiVault", "full", "13800135678", stored, false},
		"other channel":         {store, "hrVault", "last4", "13800135678", stored, false},
		"retired key":           {rotated, "piiVault", "last4", "13800135678", stored, false},
		"unknown key":           {lost, "piiVault", "last4", "13800135678", stored, false},
		"stored in the clear":   {store, "piiVault", "last4", "13800135678", "13800135678", false},
		"damaged":               {store, "piiVault", "last4", "13800135678", stored[:len(stored)-2], false},
		"nothing stored so far": {store, "piiVault", "last4", "13800135678", "", false},
	} {
		got, err := tc.store.SealCipherUpdate(ctx, tc.channel, tc.pattern, tc.text, tc.current)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if (got == tc.current) != tc.keep {
			t.Errorf("%s: kept = %t, want %t", name, got == tc.current, tc.keep)
		}
		if text, mask, err := tc.store.OpenCipherValue(ctx, tc.channel, got); err != nil || text != tc.text || mask != FormatCipherMask(tc.pattern, tc.text) {
			t.Errorf("%s: holds (%q, %q, %v)", name, text, mask, err)
		}
	}
}
