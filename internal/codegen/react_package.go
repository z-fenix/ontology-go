package codegen

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
)

var nonPkgCharRe = regexp.MustCompile(`[^a-z0-9-]+`)

func npmPackageName(ont *spec.CompiledOntology, opts Options) string {
	base := opts.AppID
	if strings.TrimSpace(base) == "" {
		base = ont.APIName + "-sdk"
	}
	slug := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(base), "_", "-"))
	slug = nonPkgCharRe.ReplaceAllString(slug, "-")
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "ontology-sdk"
	}
	return "@ontology-sdk/" + slug
}

// ReactPackage builds a complete deterministic .tar.gz npm package containing the subsetted
// TypeScript client, React 18/19 Hooks, package.json, tsconfig.json, index barrel, and README.md.
func ReactPackage(ont *spec.CompiledOntology, opts Options) ([]byte, error) {
	sub, err := resolveSubset(ont, &opts)
	if err != nil {
		return nil, err
	}
	ont = sub

	sdkVer := strings.TrimSpace(opts.SDKVersion)
	if sdkVer == "" {
		sdkVer = fmt.Sprintf("1.0.%d", ont.Version)
	}
	pkgName := npmPackageName(ont, opts)

	clientOpts := opts
	clientOpts.Subset = nil
	clientOpts.ClientImportPath = ""
	clientSrc, err := TypeScript(ont, clientOpts)
	if err != nil {
		return nil, fmt.Errorf("generate client.ts: %w", err)
	}

	reactOpts := opts
	reactOpts.Subset = nil
	reactOpts.ClientImportPath = "./client"
	reactSrc, err := React(ont, reactOpts)
	if err != nil {
		return nil, fmt.Errorf("generate react.ts: %w", err)
	}

	indexSrc := []byte(`export * from "./client";
export * from "./react";
`)

	pkgJSONObj := map[string]any{
		"name":        pkgName,
		"version":     sdkVer,
		"description": fmt.Sprintf("Scoped Ontology SDK and React Hooks for %s (%s)", ont.APIName, opts.AppID),
		"type":        "module",
		"main":        "./src/index.ts",
		"types":       "./src/index.ts",
		"exports": map[string]any{
			".":        "./src/index.ts",
			"./client": "./src/client.ts",
			"./react":  "./src/react.ts",
		},
		"peerDependencies": map[string]string{
			"react": ">=18.0.0",
		},
		"sideEffects": false,
		"ontology": map[string]any{
			"apiName":       ont.APIName,
			"version":       ont.Version,
			"checksum":      ont.Checksum,
			"appId":         opts.AppID,
			"oauthClientId": opts.OAuthClientID,
		},
	}
	pkgJSON, err := json.MarshalIndent(pkgJSONObj, "", "  ")
	if err != nil {
		return nil, err
	}
	pkgJSON = append(pkgJSON, '\n')

	tsConfig := []byte(`{
  "compilerOptions": {
    "target": "ES2022",
    "module": "ESNext",
    "moduleResolution": "bundler",
    "jsx": "react-jsx",
    "strict": true,
    "noEmit": true,
    "skipLibCheck": true
  },
  "include": ["src"]
}
`)

	readme := buildReactPackageREADME(ont, pkgName, sdkVer, opts)

	type tarFile struct {
		path string
		body []byte
	}
	files := []tarFile{
		{"package/package.json", pkgJSON},
		{"package/tsconfig.json", tsConfig},
		{"package/README.md", readme},
		{"package/src/index.ts", indexSrc},
		{"package/src/client.ts", clientSrc},
		{"package/src/react.ts", reactSrc},
	}

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	fixedTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, f := range files {
		hdr := &tar.Header{
			Name:    f.path,
			Mode:    0o644,
			Size:    int64(len(f.body)),
			ModTime: fixedTime,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.body); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildReactPackageREADME(ont *spec.CompiledOntology, pkgName, sdkVer string, opts Options) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# %s (`%s`)\n\n", pkgName, sdkVer)
	fmt.Fprintf(&b, "Generated scoped Ontology SDK & React 18/19 Hooks for ontology `%s` (v%d).\n\n", ont.APIName, ont.Version)
	if opts.OAuthClientID != "" {
		fmt.Fprintf(&b, "- **OAuth Client ID**: `%s` (OIDC PKCE)\n", opts.OAuthClientID)
	}
	fmt.Fprintf(&b, "- **Object Types**: %d\n", len(ont.ObjectTypes))
	fmt.Fprintf(&b, "- **Interfaces**: %d\n", len(ont.InterfaceTypes))
	fmt.Fprintf(&b, "- **Actions**: %d\n", len(ont.ActionTypes))
	fmt.Fprintf(&b, "- **Functions**: %d\n", len(ont.FunctionTypes))
	if len(ont.AgentTypes) > 0 {
		fmt.Fprintf(&b, "- **AI Agents**: %d\n", len(ont.AgentTypes))
	}
	if mediaSetsEnabled(opts) {
		fmt.Fprintf(&b, "- **Media Sets**: enabled\n")
	}
	b.WriteString("\n")

	sampleObj := ""
	if ks := sortedKeys(ont.ObjectTypes); len(ks) > 0 {
		sampleObj = typeName(ks[0])
	}
	sampleAct := ""
	if ks := sortedKeys(ont.ActionTypes); len(ks) > 0 {
		sampleAct = typeName(strings.ToUpper(ks[0][:1]) + ks[0][1:])
	}

	b.WriteString("## Quick Start\n\n```tsx\n")
	fmt.Fprintf(&b, "import { createClient, OntologyProvider")
	if sampleObj != "" {
		fmt.Fprintf(&b, ", use%sSearch", sampleObj)
	}
	if sampleAct != "" {
		fmt.Fprintf(&b, ", use%s", sampleAct)
	}
	fmt.Fprintf(&b, " } from %q;\n\n", pkgName)
	b.WriteString(`const client = createClient({
  queryUrl: "http://127.0.0.1:8082",
  actionUrl: "http://127.0.0.1:8081",
  token: () => window.localStorage.getItem("access_token") ?? "",
});

export function App() {
  return (
    <OntologyProvider client={client}>
      <Dashboard />
    </OntologyProvider>
  );
}
`)
	b.WriteString("```\n")
	return b.Bytes()
}
