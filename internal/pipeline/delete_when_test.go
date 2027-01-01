package pipeline

import (
	"errors"
	"testing"
)

func TestValidateDeleteWhenAST(t *testing.T) {
	valid := []string{
		"",
		`_op = 'DELETE'`,
		`status IN ('CANCELLED', 'VOID') AND archived IS TRUE`,
		`(deleted_at IS NOT NULL OR is_deleted = true) AND region <> 'KEEP'`,
		`note = 'it''s deleted'`,
	}
	for _, expr := range valid {
		if err := ValidateDeleteWhen(expr); err != nil {
			t.Errorf("ValidateDeleteWhen(%q) unexpected error: %v", expr, err)
		}
	}

	invalid := []string{
		`_op = 'DELETE'; DROP TABLE x`,
		`status = NULL`,
		`status IN ()`,
		`status = 'unterminated`,
		`(status = 'DEL'`,
		`status = 'DEL' )`,
		`EXISTS (SELECT 1 FROM other)`,
		`status LIKE '%DEL%'`,
		`123 = 'DEL'`,
		`AND status = 'DEL'`,
		`status IS NOT TRUE`,
	}
	for _, expr := range invalid {
		err := ValidateDeleteWhen(expr)
		if err == nil {
			t.Errorf("ValidateDeleteWhen(%q) = nil, want InvalidDeleteWhenError", expr)
			continue
		}
		var dwErr *InvalidDeleteWhenError
		if !errors.As(err, &dwErr) {
			t.Errorf("ValidateDeleteWhen(%q) returned %T (%v), want *InvalidDeleteWhenError", expr, err, err)
		}
	}
}
