// Package codegen provides platform-wide primary key generation (UUIDv7, ULID, Snowflake)
// and a composable, concurrency-safe business code / serial number engine.
package idgen

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// AutoSentinel may be supplied by declarative actions or external function runtimes
// to explicitly request automatic primary-key or business-code generation.
const AutoSentinel = "@auto"

// DraftPrefix marks temporary primary keys or business codes created inside Copy-on-Write
// scenarios before formal sequence allocation upon scenario commit.
const DraftPrefix = "SIM-"

// Strategy defines how an ObjectType primary key is produced on object creation.
type Strategy string

const (
	StrategyManual    Strategy = "manual"
	StrategyUUIDv7    Strategy = "uuidv7"
	StrategyULID      Strategy = "ulid"
	StrategySnowflake Strategy = "snowflake"
	StrategyCodeRule  Strategy = "codeRule"
)

// Valid reports whether s is a supported primary-key generation strategy.
func (s Strategy) Valid() bool {
	switch s {
	case "", StrategyManual, StrategyUUIDv7, StrategyULID, StrategySnowflake, StrategyCodeRule:
		return true
	}
	return false
}

// ResetPolicy controls when a business code sequence resets back to its starting value.
type ResetPolicy string

const (
	ResetNever   ResetPolicy = "NEVER"
	ResetDaily   ResetPolicy = "DAILY"
	ResetMonthly ResetPolicy = "MONTHLY"
	ResetYearly  ResetPolicy = "YEARLY"
)

// Valid reports whether r is a supported sequence reset policy.
func (r ResetPolicy) Valid() bool {
	switch r {
	case "", ResetNever, ResetDaily, ResetMonthly, ResetYearly:
		return true
	}
	return false
}

// SegmentKind classifies a building block inside a business code rule.
type SegmentKind string

const (
	SegConst    SegmentKind = "const"
	SegField    SegmentKind = "field"
	SegDate     SegmentKind = "date"
	SegSeq      SegmentKind = "seq"
	SegRand     SegmentKind = "rand"
	SegChecksum SegmentKind = "checksum"
)

// Segment is one ordered piece of a formatted business code.
type Segment struct {
	Kind    SegmentKind `yaml:"kind" json:"kind"`
	Value   string      `yaml:"value,omitempty" json:"value,omitempty"`     // const literal
	Field   string      `yaml:"field,omitempty" json:"field,omitempty"`     // field variable name (props or context)
	Default string      `yaml:"default,omitempty" json:"default,omitempty"` // fallback when field missing
	Upper   bool        `yaml:"upper,omitempty" json:"upper,omitempty"`     // uppercase field value
	MaxLen  int         `yaml:"maxLen,omitempty" json:"maxLen,omitempty"`   // optional max length for field segment
	Format  string      `yaml:"format,omitempty" json:"format,omitempty"`   // YYYY | YYYYMM | YYYYMMDD | YYMM | YYMMDD
	Width   int         `yaml:"width,omitempty" json:"width,omitempty"`     // zero-pad width for seq or length for rand
	Step    int64       `yaml:"step,omitempty" json:"step,omitempty"`       // increment step (default 1)
	Start   int64       `yaml:"start,omitempty" json:"start,omitempty"`     // initial sequence value (default 1)
}

// LocalizedText carries localized displayName and description for a rule.
type LocalizedText struct {
	DisplayName string `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// Rule is a persistent or spec-declared business code / serial number rule.
type Rule struct {
	Ontology        string                   `json:"ontology,omitempty"`
	APIName         string                   `yaml:"apiName" json:"apiName"`
	DisplayName     string                   `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description     string                   `yaml:"description,omitempty" json:"description,omitempty"`
	I18n            map[string]LocalizedText `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	ResetPolicy     ResetPolicy              `yaml:"resetPolicy,omitempty" json:"resetPolicy"`
	Timezone        string                   `yaml:"timezone,omitempty" json:"timezone,omitempty"`
	ScopeFields     []string                 `yaml:"scopeFields,omitempty" json:"scopeFields,omitempty"`
	Segments        []Segment                `yaml:"segments" json:"segments"`
	Enabled         bool                     `yaml:"enabled" json:"enabled"`
	Source          string                   `json:"source,omitempty"`
	Branch          string                   `json:"branch,omitempty"`
	DeletedInBranch bool                     `json:"deletedInBranch,omitempty"`
	BaseHash        string                   `json:"baseHash,omitempty"`
	UpdatedBy       string                   `json:"updatedBy,omitempty"`
	UpdatedAt       time.Time                `json:"updatedAt,omitempty"`
}

// ContentHash computes a deterministic SHA-256 digest of branch-governed rule fields.
func (r Rule) ContentHash() string {
	payload := struct {
		APIName     string                   `json:"apiName"`
		DisplayName string                   `json:"displayName"`
		Description string                   `json:"description"`
		I18n        map[string]LocalizedText `json:"i18n"`
		ResetPolicy ResetPolicy              `json:"resetPolicy"`
		Timezone    string                   `json:"timezone"`
		ScopeFields []string                 `json:"scopeFields"`
		Segments    []Segment                `json:"segments"`
		Enabled     bool                     `json:"enabled"`
	}{
		APIName:     r.APIName,
		DisplayName: r.DisplayName,
		Description: r.Description,
		I18n:        r.I18n,
		ResetPolicy: r.ResetPolicy,
		Timezone:    r.Timezone,
		ScopeFields: r.ScopeFields,
		Segments:    r.Segments,
		Enabled:     r.Enabled,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SequenceWatermark records the latest allocated sequence number for a (rule, scope, period) bucket.
type SequenceWatermark struct {
	Ontology   string    `json:"ontology"`
	RuleName   string    `json:"ruleName"`
	ScopeKey   string    `json:"scopeKey"`
	PeriodKey  string    `json:"periodKey"`
	CurrentVal int64     `json:"currentVal"`
	UpdatedAt  time.Time `json:"updatedAt"`
}
