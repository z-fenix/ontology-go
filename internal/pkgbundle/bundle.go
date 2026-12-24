// Package pkgbundle builds, verifies, inspects, and renders portable Ontology Packages (.ontopkg.tar.gz).
//
// Archive layout:
//
//	manifest.json          PackageManifest with per-file SHA-256 checksums, overall bundle checksum,
//	                       binding slots (auto-discovered {{binding.<key>}} and connector/runtime slots),
//	                       and ontology artifact counts.
//	files/<rel-path>       Original YAML ontology source files (object-types, link-types, action-types,
//	                       function-types, views, code-rules, evals, etc.).
package pkgbundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/spec"
)

const (
	FormatVersion   = "2"
	FormatVersionV1 = "1"
	ManifestPath    = "manifest.json"
	FilesPrefix     = "files/"
	MaxArchiveBytes = 32 << 20 // 32 MiB decompressed total limit
)

// FileEntry is one source file inside an ontology package.
type FileEntry struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// FileChecksum records the SHA-256 digest and byte size of one packaged source file.
type FileChecksum struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
}

// BindingSlot describes one target-environment parameter that can be bound during package installation.
type BindingSlot struct {
	Key          string `json:"key"`
	Kind         string `json:"kind"` // template | connector | runtime | approver | marking
	Label        string `json:"label"`
	Description  string `json:"description,omitempty"`
	DefaultValue string `json:"defaultValue,omitempty"`
	Required     bool   `json:"required"`
}

// RuntimeSlot captures an optional function runtime declared alongside the source ontology.
type RuntimeSlot struct {
	Name        string `json:"name"`
	Endpoint    string `json:"endpoint,omitempty"`
	Description string `json:"description,omitempty"`
}

// PackageManifest is embedded at manifest.json inside every .ontopkg.tar.gz bundle.
type PackageManifest struct {
	FormatVersion      string              `json:"formatVersion"`
	Name               string              `json:"name"`
	Version            string              `json:"version"`
	SourceOntology     string              `json:"sourceOntology"`
	DisplayName        string              `json:"displayName,omitempty"`
	Description        string              `json:"description,omitempty"`
	MinPlatformVersion string              `json:"minPlatformVersion,omitempty"`
	CreatedAt          time.Time           `json:"createdAt"`
	CreatedBy          string              `json:"createdBy,omitempty"`
	ChecksumSHA256     string              `json:"checksumSha256"`
	Files              []FileChecksum      `json:"files"`
	Bindings           []BindingSlot       `json:"bindings,omitempty"`
	Runtimes           []RuntimeSlot       `json:"runtimes,omitempty"`
	Dependencies       []PackageDependency `json:"dependencies,omitempty"`
	OwnedAssets        AssetOwnership      `json:"ownedAssets,omitempty"`
	Counts             map[string]int      `json:"counts,omitempty"`
}

// BuildOptions controls package metadata during archive creation.
type BuildOptions struct {
	Name               string
	Version            string
	Description        string
	MinPlatformVersion string
	CreatedBy          string
	Compiled           *spec.CompiledOntology
	Runtimes           []RuntimeSlot
	Dependencies       []PackageDependency
	ExtraSlots         []BindingSlot
}

// ParsedPackage is the verified in-memory representation of a .ontopkg.tar.gz archive.
type ParsedPackage struct {
	Manifest  PackageManifest   `json:"manifest"`
	Files     []FileEntry       `json:"files"`
	Signature *PackageSignature `json:"signature,omitempty"`
}

var reBindingPlaceholder = regexp.MustCompile(`\{\{\s*binding\.([a-zA-Z0-9_.-]+)\s*\}\}`)

// CleanRelPath normalizes a package file path and rejects path traversal or absolute paths.
func CleanRelPath(p string) (string, error) {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if p == "" {
		return "", errors.New("empty file path")
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("absolute path not allowed: %q", p)
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("path traversal not allowed: %q", p)
	}
	return cleaned, nil
}

// BuildArchive packs ontology YAML files plus manifest.json into a deterministic .ontopkg.tar.gz archive.
func BuildArchive(opts BuildOptions, files []FileEntry) ([]byte, *PackageManifest, error) {
	if len(files) == 0 {
		return nil, nil, errors.New("cannot build package from empty file list")
	}
	norm := make([]FileEntry, 0, len(files))
	seen := map[string]bool{}
	for _, f := range files {
		clean, err := CleanRelPath(f.Path)
		if err != nil {
			return nil, nil, err
		}
		if seen[clean] {
			return nil, nil, fmt.Errorf("duplicate file path %q", clean)
		}
		seen[clean] = true
		norm = append(norm, FileEntry{Path: clean, Content: f.Content})
	}
	sort.Slice(norm, func(i, j int) bool { return norm[i].Path < norm[j].Path })

	sourceOnt, displayName, description := extractOntologyHeader(norm)
	if opts.Compiled != nil {
		if sourceOnt == "" {
			sourceOnt = opts.Compiled.APIName
		}
		if displayName == "" {
			displayName = opts.Compiled.DisplayName
		}
		if description == "" {
			description = opts.Compiled.Description
		}
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		if sourceOnt != "" {
			name = sourceOnt + "-package"
		} else {
			name = "ontology-package"
		}
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		if opts.Compiled != nil && opts.Compiled.Version > 0 {
			version = fmt.Sprintf("1.0.%d", opts.Compiled.Version)
		} else {
			version = "1.0.0"
		}
	}
	if strings.TrimSpace(opts.Description) != "" {
		description = strings.TrimSpace(opts.Description)
	}

	checksums := make([]FileChecksum, 0, len(norm))
	for _, f := range norm {
		sum := sha256.Sum256([]byte(f.Content))
		checksums = append(checksums, FileChecksum{
			Path:   f.Path,
			SHA256: hex.EncodeToString(sum[:]),
			Size:   len(f.Content),
		})
	}

	bindings := discoverBindings(norm, opts.Compiled, opts.Runtimes, opts.ExtraSlots)
	var counts map[string]int
	if opts.Compiled != nil {
		counts = map[string]int{
			"objectTypes":   len(opts.Compiled.ObjectTypes),
			"linkTypes":     len(opts.Compiled.LinkTypes),
			"actionTypes":   len(opts.Compiled.ActionTypes),
			"functionTypes": len(opts.Compiled.FunctionTypes),
			"objectViews":   len(opts.Compiled.ObjectViews),
			"workshopApps":  len(opts.Compiled.WorkshopApps),
			"codeRules":     len(opts.Compiled.CodeRules),
		}
	}

	deps := append([]PackageDependency(nil), opts.Dependencies...)
	if len(deps) == 0 {
		deps = extractPackageYAMLDeps(norm)
	}
	for _, d := range deps {
		if strings.TrimSpace(d.Name) == "" {
			return nil, nil, errors.New("package dependency name is required")
		}
		if _, err := ParseVersionRange(d.VersionRange); err != nil {
			return nil, nil, fmt.Errorf("dependency %q: %w", d.Name, err)
		}
	}
	owned := ExtractOwnership(opts.Compiled, norm)
	if opts.Compiled == nil {
		owned = ExtractOwnershipFromFiles(norm)
	}

	manifest := PackageManifest{
		FormatVersion:      FormatVersion,
		Name:               name,
		Version:            version,
		SourceOntology:     sourceOnt,
		DisplayName:        displayName,
		Description:        description,
		MinPlatformVersion: strings.TrimSpace(opts.MinPlatformVersion),
		CreatedAt:          time.Now().UTC().Truncate(time.Second),
		CreatedBy:          opts.CreatedBy,
		ChecksumSHA256:     computeBundleChecksum(checksums),
		Files:              checksums,
		Bindings:           bindings,
		Runtimes:           opts.Runtimes,
		Dependencies:       deps,
		OwnedAssets:        owned,
		Counts:             counts,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, nil, err
	}

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	now := manifest.CreatedAt

	writeEntry := func(entryPath string, data []byte) error {
		hdr := &tar.Header{
			Name:    entryPath,
			Mode:    0o644,
			Size:    int64(len(data)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	if err := writeEntry(ManifestPath, manifestBytes); err != nil {
		return nil, nil, err
	}
	for _, f := range norm {
		if err := writeEntry(FilesPrefix+f.Path, []byte(f.Content)); err != nil {
			return nil, nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), &manifest, nil
}

// ReadAndVerifyArchive parses a .ontopkg.tar.gz bundle, validates tar safety, and verifies every SHA-256 digest.
func ReadAndVerifyArchive(data []byte) (*ParsedPackage, error) {
	if len(data) == 0 {
		return nil, errors.New("empty package archive")
	}
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("invalid gzip package: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	var manifestRaw []byte
	var sigRaw []byte
	fileMap := map[string]string{}
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid tar archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return nil, fmt.Errorf("unsupported archive entry type for %q", hdr.Name)
		}
		cleanName, err := CleanRelPath(hdr.Name)
		if err != nil {
			return nil, fmt.Errorf("unsafe archive path %q: %w", hdr.Name, err)
		}
		limited := io.LimitReader(tr, MaxArchiveBytes-totalBytes+1)
		body, err := io.ReadAll(limited)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", cleanName, err)
		}
		totalBytes += int64(len(body))
		if totalBytes > MaxArchiveBytes {
			return nil, fmt.Errorf("archive exceeds max decompressed size (%d bytes)", MaxArchiveBytes)
		}
		switch {
		case cleanName == ManifestPath:
			manifestRaw = body
		case cleanName == SignaturePath:
			sigRaw = body
		case strings.HasPrefix(cleanName, FilesPrefix):
			rel := strings.TrimPrefix(cleanName, FilesPrefix)
			relClean, rerr := CleanRelPath(rel)
			if rerr != nil {
				return nil, rerr
			}
			fileMap[relClean] = string(body)
		default:
			return nil, fmt.Errorf("unexpected archive entry %q", cleanName)
		}
	}

	if len(manifestRaw) == 0 {
		return nil, errors.New("package archive missing manifest.json")
	}
	var manifest PackageManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, fmt.Errorf("invalid manifest.json: %w", err)
	}
	if manifest.FormatVersion != FormatVersion && manifest.FormatVersion != FormatVersionV1 {
		return nil, fmt.Errorf("unsupported package formatVersion %q (expected %q or %q)", manifest.FormatVersion, FormatVersionV1, FormatVersion)
	}
	if len(manifest.Files) == 0 {
		return nil, errors.New("manifest declares no files")
	}

	// Verify exact file set & per-file SHA-256 digests.
	if len(fileMap) != len(manifest.Files) {
		return nil, fmt.Errorf("package file count mismatch: manifest lists %d files, archive contains %d", len(manifest.Files), len(fileMap))
	}
	files := make([]FileEntry, 0, len(manifest.Files))
	actualChecksums := make([]FileChecksum, 0, len(manifest.Files))
	for _, fc := range manifest.Files {
		content, ok := fileMap[fc.Path]
		if !ok {
			return nil, fmt.Errorf("manifest file %q missing from archive", fc.Path)
		}
		sum := sha256.Sum256([]byte(content))
		got := hex.EncodeToString(sum[:])
		if !strings.EqualFold(got, fc.SHA256) {
			return nil, fmt.Errorf("SHA-256 mismatch for %q: expected %s, got %s", fc.Path, fc.SHA256, got)
		}
		actualChecksums = append(actualChecksums, FileChecksum{Path: fc.Path, SHA256: got, Size: len(content)})
		files = append(files, FileEntry{Path: fc.Path, Content: content})
	}
	sort.Slice(actualChecksums, func(i, j int) bool { return actualChecksums[i].Path < actualChecksums[j].Path })
	wantBundleSum := computeBundleChecksum(actualChecksums)
	if !strings.EqualFold(wantBundleSum, manifest.ChecksumSHA256) {
		return nil, fmt.Errorf("bundle SHA-256 checksum mismatch: manifest=%s computed=%s", manifest.ChecksumSHA256, wantBundleSum)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	var sig *PackageSignature
	if len(sigRaw) > 0 {
		var parsedSig PackageSignature
		if err := json.Unmarshal(sigRaw, &parsedSig); err != nil {
			return nil, fmt.Errorf("invalid %s: %w", SignaturePath, err)
		}
		sig = &parsedSig
	}
	return &ParsedPackage{Manifest: manifest, Files: files, Signature: sig}, nil
}

// RenderBindings applies target-environment bindings and optional targetOntology renaming to packaged YAML files.
func RenderBindings(pkg *ParsedPackage, targetOntology string, bindings map[string]string) ([]FileEntry, error) {
	if pkg == nil {
		return nil, errors.New("nil package")
	}
	resolved := map[string]string{}
	for _, slot := range pkg.Manifest.Bindings {
		if slot.DefaultValue != "" {
			resolved[slot.Key] = slot.DefaultValue
		}
	}
	for k, v := range bindings {
		if strings.TrimSpace(v) != "" {
			resolved[k] = v
		}
	}
	var missing []string
	for _, slot := range pkg.Manifest.Bindings {
		if slot.Required && strings.TrimSpace(resolved[slot.Key]) == "" {
			missing = append(missing, slot.Key)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("missing required package bindings: %s", strings.Join(missing, ", "))
	}

	targetOntology = strings.TrimSpace(targetOntology)
	out := make([]FileEntry, 0, len(pkg.Files))
	for _, f := range pkg.Files {
		base := strings.ToLower(path.Base(f.Path))
		if base == "package.yaml" || base == "package.yml" {
			continue
		}
		content := reBindingPlaceholder.ReplaceAllStringFunc(f.Content, func(match string) string {
			m := reBindingPlaceholder.FindStringSubmatch(match)
			if len(m) == 2 {
				if val, ok := resolved[m[1]]; ok {
					return val
				}
			}
			return match
		})

		// Rewrite ontology.apiName and connector overrides cleanly in the ontology root file.
		if isOntologyRootContent(content) {
			rewritten, err := rewriteOntologyRoot(content, targetOntology, resolved)
			if err != nil {
				return nil, fmt.Errorf("rewrite %s: %w", f.Path, err)
			}
			content = rewritten
		}
		out = append(out, FileEntry{Path: f.Path, Content: content})
	}
	return out, nil
}

func computeBundleChecksum(files []FileChecksum) string {
	sorted := append([]FileChecksum(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	h := sha256.New()
	for _, f := range sorted {
		_, _ = fmt.Fprintf(h, "%s:%s\n", f.Path, f.SHA256)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func discoverBindings(files []FileEntry, compiled *spec.CompiledOntology, runtimes []RuntimeSlot, extra []BindingSlot) []BindingSlot {
	slotMap := map[string]BindingSlot{}
	add := func(s BindingSlot) {
		if s.Key == "" {
			return
		}
		if prev, exists := slotMap[s.Key]; exists {
			if s.Required {
				prev.Required = true
			}
			if prev.DefaultValue == "" && s.DefaultValue != "" {
				prev.DefaultValue = s.DefaultValue
			}
			slotMap[s.Key] = prev
			return
		}
		slotMap[s.Key] = s
	}

	// 1. Auto-discover explicit {{binding.<key>}} placeholders in YAML sources.
	for _, f := range files {
		for _, m := range reBindingPlaceholder.FindAllStringSubmatch(f.Content, -1) {
			if len(m) == 2 {
				key := m[1]
				add(BindingSlot{
					Key:         key,
					Kind:        inferSlotKind(key),
					Label:       key,
					Description: fmt.Sprintf("Template placeholder referenced in %s", f.Path),
					Required:    true,
				})
			}
		}
	}

	// 2. Discover connector binding slots from compiled ontology (optional overrides with defaults).
	if compiled != nil {
		connNames := make([]string, 0, len(compiled.Connectors))
		for k := range compiled.Connectors {
			connNames = append(connNames, k)
		}
		sort.Strings(connNames)
		for _, cname := range connNames {
			c := compiled.Connectors[cname]
			if c.DSNRef != "" {
				add(BindingSlot{
					Key:          "connector." + cname + ".dsnRef",
					Kind:         "connector",
					Label:        fmt.Sprintf("Connector %s DSN", cname),
					Description:  fmt.Sprintf("Target DSN/vault ref for %s (%s)", cname, c.Kind),
					DefaultValue: c.DSNRef,
					Required:     false,
				})
			}
			if c.BaseURL != "" {
				add(BindingSlot{
					Key:          "connector." + cname + ".baseUrl",
					Kind:         "connector",
					Label:        fmt.Sprintf("Connector %s Base URL", cname),
					Description:  fmt.Sprintf("Target HTTP/federation endpoint for %s (%s)", cname, c.Kind),
					DefaultValue: c.BaseURL,
					Required:     false,
				})
			}
		}
	}

	// 3. Discover runtime endpoint binding slots.
	for _, rt := range runtimes {
		add(BindingSlot{
			Key:          "runtime." + rt.Name + ".endpoint",
			Kind:         "runtime",
			Label:        fmt.Sprintf("Runtime %s Endpoint", rt.Name),
			Description:  rt.Description,
			DefaultValue: rt.Endpoint,
			Required:     false,
		})
	}
	for _, s := range extra {
		add(s)
	}

	out := make([]BindingSlot, 0, len(slotMap))
	for _, s := range slotMap {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Required != out[j].Required {
			return out[i].Required
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func inferSlotKind(key string) string {
	switch {
	case strings.HasPrefix(key, "connector."):
		return "connector"
	case strings.HasPrefix(key, "runtime."):
		return "runtime"
	case strings.HasPrefix(key, "approver."):
		return "approver"
	case strings.HasPrefix(key, "marking."):
		return "marking"
	default:
		return "template"
	}
}

func extractOntologyHeader(files []FileEntry) (apiName, displayName, description string) {
	for _, f := range files {
		var doc struct {
			Ontology *struct {
				APIName     string `yaml:"apiName"`
				DisplayName string `yaml:"displayName"`
				Description string `yaml:"description"`
			} `yaml:"ontology"`
		}
		if err := yaml.Unmarshal([]byte(f.Content), &doc); err == nil && doc.Ontology != nil {
			return doc.Ontology.APIName, doc.Ontology.DisplayName, doc.Ontology.Description
		}
	}
	return "", "", ""
}

// IsOntologyRootContent reports whether a YAML file declares a top-level `ontology:` root block.
func IsOntologyRootContent(content string) bool {
	return isOntologyRootContent(content)
}

func isOntologyRootContent(content string) bool {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return false
	}
	_, ok := doc["ontology"]
	return ok
}

func rewriteOntologyRoot(content, targetOntology string, bindings map[string]string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return content, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return content, nil
	}
	ontNode := mappingGet(doc.Content[0], "ontology")
	if ontNode == nil || ontNode.Kind != yaml.MappingNode {
		return content, nil
	}
	changed := false
	if targetOntology != "" {
		if n := mappingGet(ontNode, "apiName"); n != nil && n.Value != targetOntology {
			n.Value = targetOntology
			changed = true
		}
	}
	if conns := mappingGet(ontNode, "connectors"); conns != nil && conns.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(conns.Content); i += 2 {
			cname := conns.Content[i].Value
			cval := conns.Content[i+1]
			if cval.Kind != yaml.MappingNode {
				continue
			}
			if v, ok := bindings["connector."+cname+".dsnRef"]; ok && v != "" {
				if n := mappingGet(cval, "dsnRef"); n != nil && n.Value != v {
					n.Value = v
					changed = true
				}
			}
			if v, ok := bindings["connector."+cname+".baseUrl"]; ok && v != "" {
				if n := mappingGet(cval, "baseUrl"); n != nil && n.Value != v {
					n.Value = v
					changed = true
				}
			}
		}
	}
	if !changed {
		return content, nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return "", err
	}
	_ = enc.Close()
	return buf.String(), nil
}

func mappingGet(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// extractPackageYAMLDeps discovers optional package.yaml dependency declarations inside source files.
func extractPackageYAMLDeps(files []FileEntry) []PackageDependency {
	for _, f := range files {
		base := strings.ToLower(path.Base(f.Path))
		if base != "package.yaml" && base != "package.yml" {
			continue
		}
		var doc struct {
			Dependencies []PackageDependency `yaml:"dependencies"`
			Package      struct {
				Dependencies []PackageDependency `yaml:"dependencies"`
			} `yaml:"package"`
		}
		if yaml.Unmarshal([]byte(f.Content), &doc) == nil {
			if len(doc.Dependencies) > 0 {
				return doc.Dependencies
			}
			if len(doc.Package.Dependencies) > 0 {
				return doc.Package.Dependencies
			}
		}
	}
	return nil
}
