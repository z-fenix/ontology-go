package recovery

import (
	"context"
	"strings"
	"testing"
)

func TestRotateKeysValidation(t *testing.T) {
	p := &Platform{}
	if _, err := p.RotateKeys(context.Background(), RotateKeysOptions{Scope: "invalid"}); err == nil || !strings.Contains(err.Error(), "invalid --scope") {
		t.Fatalf("expected invalid scope error, got %v", err)
	}
	if _, err := p.RotateKeys(context.Background(), RotateKeysOptions{Scope: "all"}); err == nil || !strings.Contains(err.Error(), "database pool") {
		t.Fatalf("expected missing db pool error, got %v", err)
	}
}
