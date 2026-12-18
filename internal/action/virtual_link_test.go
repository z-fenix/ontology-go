package action

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

// The object store cannot join virtual tables: that is a limit of the platform, not a failure of it.
func TestActionsReportUnsupportedVirtualTables(t *testing.T) {
	err := mapCommitErr(fmt.Errorf("%w: Sensor is a virtual table", objstore.ErrUnsupported))
	if ae := apperr.As(err); ae.HTTPStatus != http.StatusNotImplemented || ae.Code != "VIRTUAL_TABLE_UNSUPPORTED" {
		t.Errorf("%v, want 501 VIRTUAL_TABLE_UNSUPPORTED", err)
	}
}
