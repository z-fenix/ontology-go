package spec

import (
	"fmt"
	"slices"
)

// MigrationPlan sorts the migrations declared in a new version by what they do relative to the
// active version (Spec §3.6, MG001/MG002/MG005).
type MigrationPlan struct {
	// Apply lists the migrations whose change happens in this publish, in declaration order.
	// dropAllEdits and transformProperty are always listed: the versions do not tell whether they ran, so OMS runs
	// them once per key and records that it did.
	Apply []Migration `json:"apply"`
	// Skipped lists migrations that have nothing to do, mostly because the active version already
	// contains their change.
	Skipped []Migration `json:"skipped,omitempty"`
	// Diagnostics holds MG001/MG005 errors (the migration does not match the change) and MG002 warnings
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
	seenRenameFrom := map[string]bool{}
	seenRenameTo := map[string]bool{}
	for i, m := range next.Migrations {
		verdict, code, msg := classifyMigration(active, next, m)
		path := fmt.Sprintf("migrations[%d]", i)
		if verdict == verdictApply && m.Type == MigRenameObjectType {
			if seenRenameFrom[m.From] || seenRenameTo[m.To] || seenRenameFrom[m.To] || seenRenameTo[m.From] {
				verdict = verdictInvalid
				code = "MG005"
				msg = fmt.Sprintf("renameObjectType: duplicate, chained, or cyclic rename %q -> %q in one publish", m.From, m.To)
			} else {
				seenRenameFrom[m.From] = true
				seenRenameTo[m.To] = true
			}
		}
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
			if code == "" {
				code = "MG001"
			}
			plan.Diagnostics = append(plan.Diagnostics, Diagnostic{Code: code, Severity: SevError,
				Message: msg, Path: path, Pos: m.Pos})
		}
	}
	plan.Diagnostics.Sort()
	return plan
}

const alreadyApplied = "already applied in the active version; this migration can be removed"

func classifyMigration(active, next *CompiledOntology, m Migration) (migrationVerdict, string, string) {
	switch m.Type {
	case MigDropAllEdits:
		return verdictApply, "", ""
	case MigTransformProperty:
		var pn *Property
		if ot := next.ObjectTypes[m.ObjectType]; ot != nil && m.Property != ot.PrimaryKey {
			pn = ot.Properties[m.Property]
		}
		if pn == nil || pn.IsDerived() || pn.Cipher != nil || pn.Type.Base == TVector {
			return verdictInvalid, "MG004", fmt.Sprintf("transformProperty: %s has no eligible persisted property %q", m.ObjectType, m.Property)
		}
		return verdictApply, "", ""
	}
	if active == nil {
		return verdictSkip, "", "" // first publish: there is no stored data to migrate
	}
	if m.Type == MigRenameObjectType {
		if m.From == "" || m.To == "" || m.From == m.To {
			return verdictInvalid, "MG005", "renameObjectType requires distinct non-empty from and to object types"
		}
		oldFrom, oldTo := active.ObjectTypes[m.From], active.ObjectTypes[m.To]
		newFrom, newTo := next.ObjectTypes[m.From], next.ObjectTypes[m.To]
		if oldFrom == nil && oldTo != nil && newFrom == nil && newTo != nil && slices.Contains(oldTo.PreviousAPINames, m.From) {
			return verdictSkip, "", alreadyApplied
		}
		if newFrom != nil {
			return verdictInvalid, "MG005", fmt.Sprintf("renameObjectType: %s is still defined in the new version", m.From)
		}
		if newTo == nil || !newTo.HasMaterializedTable() {
			return verdictInvalid, "MG005", fmt.Sprintf("renameObjectType: target %q must be a materialized object type in the new version", m.To)
		}
		if oldFrom == nil || !oldFrom.HasMaterializedTable() {
			return verdictInvalid, "MG005", fmt.Sprintf("renameObjectType: source %q does not exist as a materialized object type in the active version (%d)", m.From, active.Version)
		}
		if oldTo != nil {
			return verdictInvalid, "MG005", fmt.Sprintf("renameObjectType: target %q already exists in the active version (%d)", m.To, active.Version)
		}
		if oldFrom.PrimaryKey != newTo.PrimaryKey {
			return verdictInvalid, "MG005", fmt.Sprintf("renameObjectType: primaryKey changed from %q to %q across %s -> %s", oldFrom.PrimaryKey, newTo.PrimaryKey, m.From, m.To)
		}
		oldPK, newPK := oldFrom.Properties[oldFrom.PrimaryKey], newTo.Properties[newTo.PrimaryKey]
		if oldPK == nil || newPK == nil || oldPK.Type.String() != newPK.Type.String() {
			var oldT, newT string
			if oldPK != nil {
				oldT = oldPK.Type.String()
			}
			if newPK != nil {
				newT = newPK.Type.String()
			}
			return verdictInvalid, "MG005", fmt.Sprintf("renameObjectType: primaryKey %s.%s type changed (%s -> %s)", m.From, oldFrom.PrimaryKey, oldT, newT)
		}
		return verdictApply, "", ""
	}
	oldOT, newOT := active.ObjectTypes[m.ObjectType], next.ObjectTypes[m.ObjectType]
	if m.Type == MigDropObjectType {
		switch {
		case newOT != nil:
			return verdictInvalid, "MG001", fmt.Sprintf("dropObjectType: %s is still defined", m.ObjectType)
		case oldOT == nil:
			return verdictSkip, "", alreadyApplied
		}
		return verdictApply, "", ""
	}
	if newOT == nil {
		return verdictInvalid, "MG001", fmt.Sprintf("object type %q is not defined in the new version", m.ObjectType)
	}
	if oldOT == nil {
		return verdictSkip, "", "" // the object type is new in this version: nothing stored yet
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
				return verdictInvalid, "MG001", "renameProperty cannot rename the primary key"
			}
			if fromOld.Type.String() != toNew.Type.String() {
				return verdictInvalid, "MG001", fmt.Sprintf("renaming %s.%s to %s also changes its type (%s -> %s); "+
					"publish the rename first, then a castProperty in a later version",
					m.ObjectType, m.From, m.To, fromOld.Type, toNew.Type)
			}
			return verdictApply, "", ""
		case fromOld == nil && toOld != nil && fromNew == nil && toNew != nil:
			return verdictSkip, "", alreadyApplied
		case fromOld == nil:
			return verdictInvalid, "MG001", fmt.Sprintf("renameProperty: %s.%s does not exist in the active version (%d)",
				m.ObjectType, m.From, active.Version)
		}
		return verdictInvalid, "MG001", fmt.Sprintf("renameProperty: %s.%s already exists in the active version (%d)",
			m.ObjectType, m.To, active.Version)
	case MigDropProperty:
		switch {
		case prop(newOT, m.Property) != nil:
			return verdictInvalid, "MG001", fmt.Sprintf("dropProperty: %s still declares %q", m.ObjectType, m.Property)
		case prop(oldOT, m.Property) == nil:
			return verdictSkip, "", alreadyApplied
		}
		return verdictApply, "", ""
	case MigCastProperty:
		po, pn := prop(oldOT, m.Property), prop(newOT, m.Property)
		switch {
		case pn == nil:
			return verdictInvalid, "MG001", fmt.Sprintf("castProperty: %s has no property %q", m.ObjectType, m.Property)
		case po == nil:
			return verdictInvalid, "MG001", fmt.Sprintf("castProperty: %s.%s does not exist in the active version (%d)",
				m.ObjectType, m.Property, active.Version)
		case po.Type.String() == pn.Type.String():
			return verdictSkip, "", alreadyApplied
		case !WideningCast(po.Type, pn.Type):
			return verdictInvalid, "MG001", fmt.Sprintf("castProperty: %s.%s %s -> %s is not a widening cast",
				m.ObjectType, m.Property, po.Type, pn.Type)
		}
		return verdictApply, "", ""
	case MigBackfill:
		switch {
		case prop(newOT, m.Property) == nil:
			return verdictInvalid, "MG001", fmt.Sprintf("backfill: %s has no property %q", m.ObjectType, m.Property)
		case prop(oldOT, m.Property) != nil:
			return verdictSkip, "", alreadyApplied
		}
		return verdictApply, "", ""
	}
	return verdictInvalid, "MG001", fmt.Sprintf("unsupported migration type %q", m.Type)
}

// WideningCast reports whether stored values of type from can be converted to type to without
// loss: integer -> long/double/decimal/string, date -> timestamp, a wider decimal, and so on (castProperty).
func WideningCast(from, to TypeRef) bool {
	if numericWidening[from.Base][to.Base] {
		return true
	}
	if from.Base == TDate && to.Base == TTimestamp {
		return true
	}
	if from.Base == TDecimal && to.Base == TDecimal {
		return to.Scale >= from.Scale && to.Precision-to.Scale >= from.Precision-from.Scale
	}
	return false
}
