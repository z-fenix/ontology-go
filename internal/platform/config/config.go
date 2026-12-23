// Package config loads an optional YAML configuration file and exposes its values as the
// environment variables the services already read (ONTO_*, VAULT_*).
//
// Every service keeps reading its settings with os.Getenv, so a deployment can use a file, plain
// environment variables, or both. Precedence, highest first:
//
//  1. variables already present in the process environment;
//  2. the services.<service> section of the file;
//  3. the rest of the file.
//
// Mapping from YAML keys to variable names:
//
//   - nested keys are joined with "_", converted to UPPER_SNAKE_CASE and prefixed with ONTO_:
//     server.addr -> ONTO_SERVER_ADDR, fga.storeId -> ONTO_FGA_STORE_ID;
//   - lists become comma-separated values: audit.groups: [a, b] -> ONTO_AUDIT_GROUPS=a,b;
//   - the variables in isKVVar (e.g. function.runtimes, rateLimitActions) may be written as maps and
//     become "k=v,k=v" (sorted by key);
//   - vault.* maps to VAULT_* (vault.roleId -> VAULT_ROLE_ID);
//   - sources.<connector>.dsn maps to ONTO_SOURCE_<CONNECTOR>_DSN;
//   - env.<NAME> sets NAME verbatim, for anything else;
//   - empty and null values leave the variable unset.
//
// Secrets (DSNs with passwords, tokens) belong in the environment (a Kubernetes Secret), not in
// the file.
package config

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	ontocrypto "github.com/acme/ontology/internal/crypto"
)

// EnvVar is the environment variable naming the config file when --config is not given.
const EnvVar = "ONTO_CONFIG"

// isKVVar reports whether a variable may be written as a YAML map, encoded as "k=v,k=v".
func isKVVar(name string) bool {
	switch name {
	case "ONTO_FUNCTION_RUNTIMES", "ONTO_RATE_LIMIT_ACTIONS", "ONTO_CLEARANCE_GROUPS":
		return true
	}
	return false
}

// Result describes what Load did. Values are deliberately not recorded (they may be secrets).
type Result struct {
	// Path is the file that was read ("" when there was none).
	Path string
	// Applied lists the variables taken from the file, sorted.
	Applied []string
	// Overridden lists variables in the file that the environment already set, sorted.
	Overridden []string
	// Unknown lists ONTO_* variables in the file that no service reads (probably typos), sorted.
	Unknown []string
}

// Flag registers --config on fs and returns its value.
func Flag(fs *flag.FlagSet) *string {
	return fs.String("config", "", "YAML configuration file (default $"+EnvVar+"); environment variables override it")
}

// Load reads path (or $ONTO_CONFIG when path is empty) and exports its values for service.
// A missing path is not an error: the service then runs on environment variables alone.
func Load(service, path string) (*Result, error) {
	if path == "" {
		path = os.Getenv(EnvVar)
	}
	res := &Result{Path: path}
	if path == "" {
		return res, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	vars, err := Parse(raw, service)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	names := make([]string, 0, len(vars))
	for name := range vars {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if vars[name] == "" {
			continue // empty means "not set", as for environment variables
		}
		if strings.HasPrefix(name, "ONTO_") && !isKnown(name) {
			res.Unknown = append(res.Unknown, name)
		}
		if _, set := os.LookupEnv(name); set {
			res.Overridden = append(res.Overridden, name)
			continue
		}
		if err := os.Setenv(name, vars[name]); err != nil {
			return nil, fmt.Errorf("set %s: %w", name, err)
		}
		res.Applied = append(res.Applied, name)
	}
	return res, nil
}

// MustLoad calls Load, logs the outcome and exits on error.
// It also validates ONTO_CRYPTO_PROFILE (fail-closed on unrecognized values) and runs GM self-tests when enabled.
func MustLoad(service, path string) *Result {
	res, err := Load(service, path)
	if err != nil {
		slog.Error("configuration", "err", err)
		os.Exit(2)
	}
	profile, err := ontocrypto.ValidateEnv()
	if err != nil {
		slog.Error("cryptographic profile initialization failed", "err", err)
		os.Exit(2)
	}
	if res.Path != "" {
		slog.Info("configuration loaded", "file", res.Path, "applied", len(res.Applied), "overriddenByEnv", len(res.Overridden), "cryptoProfile", string(profile))
	}
	for _, name := range res.Unknown {
		slog.Warn("configuration key maps to a variable no service reads; check the spelling", "variable", name)
	}
	return res
}

// Parse converts a YAML document to variables for service (file values only; the environment is
// not consulted). The services.<service> section overrides the shared keys.
func Parse(raw []byte, service string) (map[string]string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	out := map[string]string{}
	var overlay map[string]any
	for key, v := range doc {
		if key == "services" {
			m, ok := v.(map[string]any)
			if !ok {
				return nil, errors.New("services must be a map of service name to settings")
			}
			if s, ok := m[service]; ok && s != nil {
				if overlay, ok = s.(map[string]any); !ok {
					return nil, fmt.Errorf("services.%s must be a map", service)
				}
			}
			continue
		}
		if err := flattenTop(out, key, v); err != nil {
			return nil, err
		}
	}
	for key, v := range overlay {
		if key == "services" {
			return nil, fmt.Errorf("services.%s cannot contain services", service)
		}
		if err := flattenTop(out, key, v); err != nil {
			return nil, fmt.Errorf("services.%s: %w", service, err)
		}
	}
	return out, nil
}

func flattenTop(out map[string]string, key string, v any) error {
	switch key {
	case "env":
		m, ok := v.(map[string]any)
		if !ok {
			return errors.New("env must be a map of variable name to value")
		}
		for name, val := range m {
			if val == nil {
				continue
			}
			s, err := scalar(val)
			if err != nil {
				return fmt.Errorf("env.%s: %w", name, err)
			}
			out[name] = s
		}
		return nil
	case "vault":
		return flatten(out, "VAULT", "vault", v)
	case "sources":
		m, ok := v.(map[string]any)
		if !ok {
			return errors.New("sources must be a map of connector name to {dsn: ...}")
		}
		for conn, sv := range m {
			sm, ok := sv.(map[string]any)
			if !ok {
				return fmt.Errorf("sources.%s must be a map", conn)
			}
			for k, val := range sm {
				if k != "dsn" {
					return fmt.Errorf("sources.%s.%s: only dsn is supported", conn, k)
				}
				s, err := scalar(val)
				if err != nil {
					return fmt.Errorf("sources.%s.dsn: %w", conn, err)
				}
				out["ONTO_SOURCE_"+strings.ToUpper(strings.ReplaceAll(conn, "-", "_"))+"_DSN"] = s
			}
		}
		return nil
	}
	return flatten(out, "ONTO_"+snake(key), key, v)
}

func flatten(out map[string]string, name, path string, v any) error {
	switch x := v.(type) {
	case nil:
		return nil // "key:" with no value leaves the variable unset
	case map[string]any:
		if isKVVar(name) {
			s, err := kvList(x)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			out[name] = s
			return nil
		}
		for k, child := range x {
			if err := flatten(out, name+"_"+snake(k), path+"."+k, child); err != nil {
				return err
			}
		}
		return nil
	case []any:
		parts := make([]string, 0, len(x))
		for i, item := range x {
			s, err := scalar(item)
			if err != nil {
				return fmt.Errorf("%s[%d]: %w", path, i, err)
			}
			parts = append(parts, s)
		}
		out[name] = strings.Join(parts, ",")
		return nil
	}
	s, err := scalar(v)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	out[name] = s
	return nil
}

func kvList(m map[string]any) (string, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		s, err := scalar(m[k])
		if err != nil {
			return "", fmt.Errorf("%s: %w", k, err)
		}
		parts = append(parts, k+"="+s)
	}
	return strings.Join(parts, ","), nil
}

func scalar(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	case bool:
		return strconv.FormatBool(x), nil
	case int:
		return strconv.Itoa(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case uint64:
		return strconv.FormatUint(x, 10), nil
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64), nil
	}
	return "", fmt.Errorf("expected a scalar value, got %T", v)
}

// snake converts camelCase, kebab-case or snake_case to UPPER_SNAKE_CASE.
func snake(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case r == '-' || r == '_' || r == '.' || r == ' ':
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "_") {
				b.WriteByte('_')
			}
			continue
		case unicode.IsUpper(r) && i > 0:
			prev := rs[i-1]
			nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if (unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower)) &&
				!strings.HasSuffix(b.String(), "_") {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}
