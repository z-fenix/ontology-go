package pipeline

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/tenant"
)

// CheckPlatformTables refuses the PG_TABLE sources that the organization of ctx may not read. They are tables of the
// platform's own database: those of schema obj have the organization in each row, and pipeline-runner reads only the
// rows of the job's. Those of staging and public have not, so they are for the default organization only, like the
// addresses of the deployment; the others read their sources with connectors. pipeline-runner applies the same rule.
func CheckPlatformTables(ctx context.Context, def *PipelineDefinition) error {
	org := tenant.OrgFrom(ctx)
	if org == tenant.DefaultOrgID {
		return nil
	}
	for _, n := range def.Nodes {
		if n.Kind == NodeSource && strings.EqualFold(strings.TrimSpace(n.Config.SourceKind), "PG_TABLE") && !strings.HasPrefix(n.Config.TableName, "obj.") {
			return &RunnerAPIError{Status: http.StatusForbidden, Code: "PIPELINE_TABLE_NOT_PERMITTED",
				Message: fmt.Sprintf("SOURCE node %q reads table %q, which belongs to the deployment: organization %q reads its sources with connectors of its own",
					n.ID, n.Config.TableName, org)}
		}
	}
	return nil
}
