package automate

import (
	"slices"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// Why the objects of a type cannot trigger an automation.
const (
	// ExcludedVirtualTable: the objects stay in their datasource (mode VIRTUAL), so nobody sees them change.
	ExcludedVirtualTable = "VIRTUAL_TABLE"
	// ExcludedActionLog: the type shows the runs of an action; they are no objects.
	ExcludedActionLog = "ACTION_LOG"
)

// ExcludedObjectType is an object type that a trigger covers although its objects cannot trigger anything.
type ExcludedObjectType struct {
	ObjectType string `json:"objectType"`
	Reason     string `json:"reason"` // VIRTUAL_TABLE | ACTION_LOG
}

// TriggerObjectTypes are the object types that the trigger of an automation covers: the one that it names, or those that
// implement the interface that it names. Both lists are sorted, and empty for a schedule.
type TriggerObjectTypes struct {
	Participating []string             `json:"participatingObjectTypes"`
	Excluded      []ExcludedObjectType `json:"excludedObjectTypes"`
}

// triggerSubject returns the object type or the interface that the trigger of at names.
func triggerSubject(at *spec.AutomationType) (objectType, interfaceType string) {
	switch tr := at.Trigger; {
	case tr.Event != nil:
		return tr.Event.ObjectType, tr.Event.InterfaceType
	case tr.ObjectSet != nil:
		return tr.ObjectSet.ObjectType, tr.ObjectSet.InterfaceType
	case tr.TimeSeries != nil:
		return tr.TimeSeries.ObjectType, ""
	case tr.Geofence != nil:
		return tr.Geofence.ObjectType, ""
	case tr.Schedule != nil && tr.Schedule.ObjectSet != nil:
		return tr.Schedule.ObjectSet.ObjectType, tr.Schedule.ObjectSet.InterfaceType
	case tr.PlatformEvent != nil:
		return tr.PlatformEvent.ObjectType, ""
	}
	return "", ""
}

// SubjectLabel names what the trigger of at watches: an object type, or an interface as "@Name".
func SubjectLabel(at *spec.AutomationType) string {
	objectType, interfaceType := triggerSubject(at)
	if objectType == "" && interfaceType != "" {
		return "@" + interfaceType
	}
	return objectType
}

// TriggerObjectTypesOf tells which object types can trigger at in ont, and which cannot.
func TriggerObjectTypesOf(ont *spec.CompiledOntology, at *spec.AutomationType) TriggerObjectTypes {
	out := TriggerObjectTypes{Participating: []string{}, Excluded: []ExcludedObjectType{}}
	if ont == nil {
		return out
	}
	objectType, interfaceType := triggerSubject(at)
	for name, ot := range ont.ObjectTypes {
		if ot == nil || !triggerMatchesObjectType(ont, objectType, interfaceType, name) {
			continue
		}
		switch {
		case ot.IsVirtual():
			out.Excluded = append(out.Excluded, ExcludedObjectType{ObjectType: name, Reason: ExcludedActionLog})
		case ot.IsVirtualTable():
			out.Excluded = append(out.Excluded, ExcludedObjectType{ObjectType: name, Reason: ExcludedVirtualTable})
		default:
			out.Participating = append(out.Participating, name)
		}
	}
	slices.Sort(out.Participating)
	slices.SortFunc(out.Excluded, func(a, b ExcludedObjectType) int { return strings.Compare(a.ObjectType, b.ObjectType) })
	return out
}
