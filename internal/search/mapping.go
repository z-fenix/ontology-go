package search

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// indexPrefix begins the names of all indexes of the platform.
const indexPrefix = "onto-"

// IndexName is the OpenSearch index (or alias) for one object type of one ontology. Every organization but the default
// one has its own, as objects of different organizations may have the same key.
func IndexName(org, ontology, objectType string) string {
	name := strings.ToLower(ontology) + "-" + spec.ToSnake(objectType)
	if org != tenant.DefaultOrgID {
		name = org + "." + name // neither organizations nor ontologies have a dot in their name
	}
	return indexPrefix + name
}

// PhysicalIndexName returns a versioned physical index name for blue-green alias swaps.
func PhysicalIndexName(baseIndex, hash string) string {
	short := hash
	if len(short) > 12 {
		short = short[:12]
	}
	return baseIndex + "-" + short
}

// MappingHash computes a deterministic SHA-256 hex digest of an index's settings and mappings.
// encoding/json sorts map keys lexicographically, so equal settings+mappings yield equal hashes.
func MappingHash(settings, mappings map[string]any) (string, error) {
	raw, err := json.Marshal(map[string]any{"settings": settings, "mappings": mappings})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// textFieldSet returns ot.Search.TextFields as a set, or an empty one if ot.Search is nil.
func textFieldSet(ot *spec.ObjectType) map[string]bool {
	set := map[string]bool{}
	if ot.Search != nil {
		for _, f := range ot.Search.TextFields {
			set[f] = true
		}
	}
	return set
}

func analyzerOf(ot *spec.ObjectType) string {
	if ot.Search != nil && ot.Search.Analyzer != "" {
		return ot.Search.Analyzer
	}
	return "standard"
}

// VectorProperties returns ot's vector(N)+derivedFrom properties, in a stable order (by apiName).
// These are the only vector properties this package embeds; a vector property without
// derivedFrom has no text to embed from and is left out of the index entirely.
func VectorProperties(ot *spec.ObjectType) []*spec.Property {
	var out []*spec.Property
	for _, name := range ot.PropertyOrder {
		p := ot.Properties[name]
		if p != nil && p.Type.Base == spec.TVector && p.DerivedFrom != "" {
			out = append(out, p)
		}
	}
	return out
}

// BuildMapping returns the OpenSearch settings and mappings for ot's index. embedderDim is the
// configured Embedder's output size (0 if none is configured, in which case a vector property is
// mapped as unindexed/ignored rather than failing — see the caller in sink.go); every
// vector(N)+derivedFrom property's N must equal it, checked here rather than discovered later
// from a bulk-index error.
func BuildMapping(ot *spec.ObjectType, embedderDim int) (settings, mappings map[string]any, err error) {
	// OpenSearch owns _version; query-service reads object versions from PostgreSQL.
	props := map[string]any{"_pk": map[string]any{"type": "keyword"}}
	texts := textFieldSet(ot)
	hasVector := false
	for _, name := range ot.PropertyOrder {
		p := ot.Properties[name]
		if p == nil || !p.Indexable() {
			continue
		}
		col := objstore.ColumnName(p)
		switch p.Type.Base {
		case spec.TVector:
			if p.DerivedFrom == "" {
				continue
			}
			if embedderDim > 0 && p.Type.Dim != embedderDim {
				return nil, nil, fmt.Errorf("%s.%s is vector(%d) but the configured embedder produces %d-dimensional vectors",
					ot.APIName, name, p.Type.Dim, embedderDim)
			}
			props[col] = map[string]any{
				"type": "knn_vector", "dimension": p.Type.Dim,
				"method": map[string]any{"name": "hnsw", "engine": "lucene", "space_type": "cosinesimil"},
			}
			hasVector = true
		case spec.TUUID:
			props[col] = map[string]any{"type": "keyword", "ignore_above": 128}
		case spec.TString, spec.TAttachment:
			if texts[name] {
				props[col] = map[string]any{
					"type": "text", "analyzer": analyzerOf(ot),
					"fields": map[string]any{"keyword": map[string]any{"type": "keyword", "ignore_above": 256}},
				}
			} else {
				props[col] = map[string]any{"type": "keyword", "ignore_above": 1024}
			}
		case spec.TInteger, spec.TLong:
			props[col] = map[string]any{"type": "long"}
		case spec.TDouble, spec.TDecimal:
			props[col] = map[string]any{"type": "double"}
		case spec.TBoolean:
			props[col] = map[string]any{"type": "boolean"}
		case spec.TDate, spec.TTimestamp:
			props[col] = map[string]any{"type": "date"}
		case spec.TGeoPoint:
			props[col] = map[string]any{"type": "geo_point"}
		case spec.TGeoShape:
			props[col] = map[string]any{"type": "geo_shape"}
		case spec.TStruct:
			if len(p.Fields) > 0 {
				if sub := buildStructMapping(p.Fields); len(sub) > 0 {
					props[col] = map[string]any{"type": "object", "dynamic": false, "properties": sub}
				}
			}
		}
	}
	settings = map[string]any{"number_of_shards": 1, "number_of_replicas": 0}
	if hasVector {
		settings["index.knn"] = true
	}
	return settings, map[string]any{"properties": props}, nil
}

func buildStructMapping(fields map[string]*spec.StructField) map[string]any {
	props := map[string]any{}
	for name, sf := range fields {
		switch sf.Type.Base {
		case spec.TString, spec.TUUID, spec.TAttachment:
			props[name] = map[string]any{"type": "keyword", "ignore_above": 1024}
		case spec.TInteger, spec.TLong:
			props[name] = map[string]any{"type": "long"}
		case spec.TDouble, spec.TDecimal:
			props[name] = map[string]any{"type": "double"}
		case spec.TBoolean:
			props[name] = map[string]any{"type": "boolean"}
		case spec.TDate, spec.TTimestamp:
			props[name] = map[string]any{"type": "date"}
		case spec.TGeoPoint:
			props[name] = map[string]any{"type": "geo_point"}
		case spec.TGeoShape:
			props[name] = map[string]any{"type": "geo_shape"}
		case spec.TStruct:
			if sub := buildStructMapping(sf.Fields); len(sub) > 0 {
				props[name] = map[string]any{"type": "object", "dynamic": false, "properties": sub}
			}
		}
	}
	return props
}
