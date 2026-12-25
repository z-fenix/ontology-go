package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// NewConnectorResolver builds a least-privilege per-job ConnectorResolver using internal/connector.Addresses.
// Vault master keys never leave the control plane; only credentials for connectors explicitly referenced by a
// pipeline are resolved and passed for temporary in-memory DuckDB session registration. pipeline-runner makes the
// connections, so it is also the one that has the egress policy checked, for every address that is not the operator's.
func NewConnectorResolver(addr connector.Addresses) ConnectorResolver {
	return func(ctx context.Context, ont *spec.CompiledOntology, name string) (RunnerConnectorSecret, error) {
		if ont == nil {
			return RunnerConnectorSecret{}, fmt.Errorf("ontology is nil while resolving connector %q", name)
		}
		conn, ok := ont.Connectors[name]
		if !ok {
			return RunnerConnectorSecret{}, fmt.Errorf("connector %q not declared in ontology %q", name, ont.APIName)
		}
		kind := strings.ToLower(strings.TrimSpace(conn.Kind))
		if kind == "" {
			kind = "postgres"
		}
		sec := RunnerConnectorSecret{Name: name, Kind: kind}
		switch kind {
		case "postgres", "mysql":
			dsn, dial, err := addr.DSN(ctx, name, conn)
			if err != nil {
				return sec, err
			}
			sec.DSN, sec.DeploymentAddress = dsn, dial == nil
		case "s3_parquet":
			sec.S3Bucket = strings.TrimSpace(conn.Bucket)
			sec.S3Prefix = strings.TrimSpace(conn.Prefix)
			sec.S3Region = strings.TrimSpace(conn.Region)
			if sec.S3Region == "" {
				sec.S3Region = envOr("ONTO_S3_REGION", "us-east-1")
			}
			sec.S3Endpoint = strings.TrimSpace(conn.BaseURL)
			sec.S3PathStyle = strings.EqualFold(envOr("ONTO_S3_PATH_STYLE", "true"), "true")
			// The default organization may inherit the bucket of the deployment, and its S3 credentials if no dedicated
			// authSecretRef is set.
			if tenant.OrgFrom(ctx) == tenant.DefaultOrgID {
				if sec.S3Bucket == "" {
					sec.S3Bucket = strings.TrimSpace(os.Getenv("ONTO_S3_BUCKET"))
				}
				envPrefix := "ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
				if v := strings.TrimSpace(os.Getenv(envPrefix + "_ENDPOINT")); v != "" {
					sec.S3Endpoint, sec.DeploymentAddress = v, true
				} else if v := strings.TrimSpace(os.Getenv("ONTO_S3_ENDPOINT")); v != "" && sec.S3Endpoint == "" {
					sec.S3Endpoint, sec.DeploymentAddress = v, true
				}
				if v := strings.TrimSpace(os.Getenv(envPrefix + "_ACCESS_KEY")); v != "" {
					sec.S3AccessKey = v
				} else {
					sec.S3AccessKey = strings.TrimSpace(os.Getenv("ONTO_S3_ACCESS_KEY"))
				}
				if v := strings.TrimSpace(os.Getenv(envPrefix + "_SECRET_KEY")); v != "" {
					sec.S3SecretKey = v
				} else {
					sec.S3SecretKey = strings.TrimSpace(os.Getenv("ONTO_S3_SECRET_KEY"))
				}
			}
			raw, err := addr.Credentials(ctx, conn)
			if err != nil {
				return sec, err
			}
			applyS3AuthSecret(&sec, raw)
		case "rest":
			base, err := addr.BaseURL(ctx, name, conn)
			if err != nil {
				return sec, err
			}
			joined, err := base.Join("")
			if err != nil {
				return sec, err
			}
			sec.BaseURL, sec.DeploymentAddress = joined.String(), base.Deployment
			authHdr, err := addr.Authorization(ctx, conn)
			if err != nil {
				return sec, err
			}
			sec.AuthHeader = authHdr
			if len(conn.Headers) > 0 {
				sec.Headers = make(map[string]string, len(conn.Headers))
				for k, v := range conn.Headers {
					sec.Headers[k] = v
				}
			}
		default:
			return sec, fmt.Errorf("connector %q has unsupported batch pipeline kind %q", name, kind)
		}
		return sec, nil
	}
}

func applyS3AuthSecret(sec *RunnerConnectorSecret, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	var parsed struct {
		AccessKey string `json:"accessKey"`
		SecretKey string `json:"secretKey"`
		Endpoint  string `json:"endpoint"`
		Region    string `json:"region"`
		PathStyle *bool  `json:"pathStyle"`
	}
	if strings.HasPrefix(raw, "{") && json.Unmarshal([]byte(raw), &parsed) == nil {
		if parsed.AccessKey != "" {
			sec.S3AccessKey = parsed.AccessKey
		}
		if parsed.SecretKey != "" {
			sec.S3SecretKey = parsed.SecretKey
		}
		if parsed.Endpoint != "" {
			sec.S3Endpoint, sec.DeploymentAddress = parsed.Endpoint, false
		}
		if parsed.Region != "" {
			sec.S3Region = parsed.Region
		}
		if parsed.PathStyle != nil {
			sec.S3PathStyle = *parsed.PathStyle
		}
		return
	}
	if ak, sk, ok := strings.Cut(raw, ":"); ok {
		sec.S3AccessKey = strings.TrimSpace(ak)
		sec.S3SecretKey = strings.TrimSpace(sk)
	}
}

// ParseStaticPythonTargets parses ONTO_FUNCTION_RUNTIMES ("ont:name=url,name=url") for fallback resolution.
func ParseStaticPythonTargets(raw, defaultToken string) map[string]RunnerPythonTarget {
	out := map[string]RunnerPythonTarget{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		lhs, baseURL, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		lhs = strings.TrimSpace(lhs)
		baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if lhs == "" || baseURL == "" {
			continue
		}
		name := lhs
		if _, n, scoped := strings.Cut(lhs, ":"); scoped {
			name = strings.TrimSpace(n)
		}
		out[lhs] = RunnerPythonTarget{RuntimeName: name, BaseURL: baseURL, Token: defaultToken}
	}
	return out
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}
