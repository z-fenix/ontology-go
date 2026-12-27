package spec

import "fmt"

// MigrationPlan sorts the migrations declared in a new version by what they do relative to the
// active version (Spec §3.6, MG001/MG002).
type MigrationPlan struct {
	// Apply lists the migrations whose change happens in this publish, in declaration order.
	// dropAllEdits and transformProperty are always listed: the versions do not tell whether they ran, so OMS runs
	// them once per key and records that it did.
	Apply []Migration `json:"apply"`
	// Skipped lists migrations that have nothing to do, mostly because the active version already
	// contains their change.
	Skipped []Migration `json:"skipped,omitempty"`
	// Diagnostics holds MG001 errors (the migration does not match the change) and MG002 warnings
	// (the migration was already applied and can be removed from the sources).
	Diagnostics Diagnostics `json:"diagnostics,omitempty"`
}

type migrationVerdict int

const (
	verdictApply migrationVerdict = iota
	verdictSkip
	verdictInvalid
)

// PlanMigrations checks next.Migrations against active (nil for a first publish).
func PlanMigrations(active, next *CompiledOntology) MigrationPlan {
	plan := MigrationPlan{Apply: []Migration{}}
	for i, m := range next.Migrations {
		verdict, msg := classifyMigration(active, next, m)
		path := fmt.Sprintf("migrations[%d]", i)
		switch verdict {
		case verdictApply:
			plan.Apply = append(plan.Apply, m)
		case verdictSkip:
			plan.Skipped = append(plan.Skipped, m)
			if msg != "" {
				plan.Diagnostics = append(plan.Diagnostics, Diagnostic{Code: "MG002", Severity: SevWarning,
					Message: msg, Path: path, Pos: m.Pos})
			}
		default:
			plan.Diagnostics = append(plan.Diagnostics, Diagnostic{Code: "MG001", Severity: SevError,
				Message: msg, Path: path, Pos: m.Pos})
		}
	}
	plan.Diagnostics.Sort()
	return plan
}

const alreadyApplied = "already applied in the active version; this migration can be removed"

func classifyMigration(active, next *CompiledOntology, m Migration) (migrationVerdict, string) {
	switch m.Type {
	case MigDropAllEdits:
		return verdictApply, ""
	case MigTransformProperty:
		var pn *Property
		if ot := next.ObjectTypes[m.ObjectType]; ot != nil && m.Property != ot.PrimaryKey {
			pn = ot.Properties[m.Property]
		}
		if pn == nil || pn.IsDerived() || pn.Cipher != nil || pn.Type.Base == TVector {
			return verdictInvalid, fmt.Sprintf("transformProperty: %s has no eligible persisted property %q", m.ObjectType, m.Property)
		}
		return verdictApply, ""
	}
	if active == nil {
		return verdictSkip, "" // first publish: there is no stored data to migrate
	}
	oldOT, newOT := active.ObjectTypes[m.ObjectType], next.ObjectTypes[m.ObjectType]
	if m.Type == MigDropObjectType {
		switch {
		case newOT != nil:
			return verdictInvalid, fmt.Sprintf("dropObjectType: %s is still defined", m.ObjectType)
		case oldOT == nil:
			return verdictSkip, alreadyApplied
		}
		return verdictApply, ""
	}
	if newOT == nil {
		return verdictInvalid, fmt.Sprintf("object type %q is not defined in the new version", m.ObjectType)
	}
	if oldOT == nil {
		return verdictSkip, "" // the object type is new in this version: nothing stored yet
	}
	prop := func(ot *ObjectType, name string) *Property {
		if name == "" {
			return nil
		}
		return ot.Properties[name]
	}
	switch m.Type {
	case MigRenameProperty:
		fromOld, toOld := prop(oldOT, m.From), prop(oldOT, m.To)
		fromNew, toNew := prop(newOT, m.From), prop(newOT, m.To)
		switch {
		case fromOld != nil && toOld == nil && fromNew == nil && toNew != nil:
			if m.From == oldOT.PrimaryKey {
				return verdictInvalid, "renameProperty cannot rename the primary key"
			}
			if fromOld.Type.String() != toNew.Type.String() {
				return verdictInvalid, fmt.Sprintf("renaming %s.%s to %s also changes its type (%s -> %s); "+
					"publish the rename first, then a castProperty in a later version",
					m.ObjectType, m.From, m.To, fromOld.Type, toNew.Type)
			}
			return verdictApply, ""
		case fromOld == nil && toOld != nil && fromNew == nil && toNew != nil:
			return verdictSkip, alreadyApplied
		case fromOld == nil:
			return verdictInvalid, fmt.Sprintf("renameProperty: %s.%s does not exist in the active version (%d)",
				m.ObjectType, m.From, active.Version)
		}
		return verdictInvalid, fmt.Sprintf("renameProperty: %s.%s already exists in the active version (%d)",
			m.ObjectType, m.To, active.Version)
	case MigDropProperty:
		switch {
		case prop(newOT, m.Property) != nil:
			return verdictInvalid, fmt.Sprintf("dropProperty: %s still declares %q", m.ObjectType, m.Property)
		case prop(oldOT, m.Property) == nil:
			return verdictSkip, alreadyApplied
		}
		return verdictApply, ""
	case MigCastProperty:
		po, pn := prop(oldOT, m.Property), prop(newOT, m.Property)
		switch {
		case pn == nil:
			return verdictInvalid, fmt.Sprintf("castProperty: %s has no property %q", m.ObjectType, m.Property)
		case po == nil:
			return verdictInvalid, fmt.Sprintf("castProperty: %s.%s does not exist in the active version (%d)",
				m.ObjectType, m.Property, active.Version)
		case po.Type.String() == pn.Type.String():
			return verdictSkip, alreadyApplied
		case !WideningCast(po.Type, pn.Type):
			return verdictInvalid, fmt.Sprintf("castProperty: %s.%s %s -> %s is not a widening cast",
				m.ObjectType, m.Property, po.Type, pn.Type)
		}
		return verdictApply, ""
	case MigBackfill:
		switch {
		case prop(newOT, m.Property) == nil:
			return verdictInvalid, fmt.Sprintf("backfill: %s has no property %q", m.ObjectType, m.Property)
		case prop(oldOT, m.Property) != nil:
			return verdictSkip, alreadyApplied
		}
		return verdictApply, ""
	}
	return verdictInvalid, fmt.Sprintf("unsupported migration type %q", m.Type)
}

// WideningCast reports whether stored values of type from can be converted to type to without
// loss: integer -> long/double/decimal/string, a wider decimal, and so on (castProperty).
func WideningCast(from, to TypeRef) bool {
	if numericWidening[from.Base][to.Base] {
		return true
	}
	if from.Base == TDecimal && to.Base == TDecimal {
		return to.Scale >= from.Scale && to.Precision-to.Scale >= from.Precision-from.Scale
	}
	return false
}
