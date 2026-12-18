package query

import (
	"context"
	"fmt"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// linkEnds is implemented by *objstore.Store, which holds the pairs of many-to-many links.
type linkEnds interface {
	LinkEnds(ctx context.Context, ont *spec.CompiledOntology, from objstore.ObjectRef, nav string, limit int) ([]objstore.LinkEnd, error)
}

// crossesVirtualTable reports whether one end of the link is a virtual table, whose objects no join in the platform
// database can reach.
func crossesVirtualTable(ont *spec.CompiledOntology, typ string, n *spec.Navigation) bool {
	return n.Link != nil && !n.Link.IsVirtual() && (ont.ObjectTypes[typ].IsVirtualTable() || ont.ObjectTypes[n.Target].IsVirtualTable())
}

// getObjects reads objects of ot from wherever they are kept.
func (s *Service) getObjects(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, pks []string, vis objstore.VisMap) (map[objstore.ObjectRef]*objstore.Object, error) {
	refs := make([]objstore.ObjectRef, len(pks))
	for i, pk := range pks {
		refs[i] = objstore.ObjectRef{Type: ot.APIName, PK: pk}
	}
	store := s.storeForObjectType(ctx, ot)
	if ss, ok := store.(SetStore); ok && len(vis) > 0 {
		return ss.GetManyScoped(ctx, ont, refs, vis)
	}
	return store.GetMany(ctx, ont, refs)
}

// federatedLinks follows navigation n (named nav) from one object by reading each end from its own data source. The
// caller checks visibility, as for links between stored objects.
func (s *Service) federatedLinks(ctx context.Context, ont *spec.CompiledOntology, from objstore.ObjectRef, nav string, n *spec.Navigation, limit int, vis objstore.VisMap) ([]*objstore.Object, error) {
	source, target := ont.ObjectTypes[from.Type], ont.ObjectTypes[n.Target]
	if source == nil || target == nil {
		return nil, objstore.ErrUnknownType
	}
	var ends []objstore.LinkEnd
	switch fk := n.Link.ForeignKey; {
	case fk == nil:
		store, ok := s.storeFor(ctx).(linkEnds)
		if !ok {
			return nil, fmt.Errorf("%w: many-to-many link %s with a virtual table needs the object store", objstore.ErrUnsupported, n.Link.APIName)
		}
		var err error
		if ends, err = store.LinkEnds(ctx, ont, from, nav, limit); err != nil {
			return nil, err
		}
	case n.FromSide == objstore.FKHolderIsFrom(n.Link): // the source holds the key
		found, err := s.getObjects(ctx, ont, source, []string{from.PK}, nil)
		if err != nil {
			return nil, err
		}
		if o := found[from]; o != nil && o.Props[fk.Property] != nil {
			ends = []objstore.LinkEnd{{PK: objstore.PKString(o.Props[fk.Property])}}
		}
	default:
		prop := target.Properties[fk.Property]
		if prop == nil {
			return nil, fmt.Errorf("%w: foreign key %s.%s is not a property", objstore.ErrInvalidQuery, target.APIName, fk.Property)
		}
		key, err := objstore.PKValue(prop, from.PK)
		if err != nil {
			return nil, err
		}
		objs, _, err := s.storeForObjectType(ctx, target).Search(ctx, ont, target.APIName, objstore.SearchQuery{
			Where: &objstore.Where{Eq: &objstore.Cmp{Field: fk.Property, Value: key}}, Limit: limit, Vis: vis})
		return objs, err
	}
	if len(ends) == 0 {
		return nil, nil
	}
	pks := make([]string, len(ends))
	for i, e := range ends {
		pks[i] = e.PK
	}
	found, err := s.getObjects(ctx, ont, target, pks, vis)
	if err != nil {
		return nil, err
	}
	objs := make([]*objstore.Object, 0, len(found))
	for _, e := range ends {
		if o := found[objstore.ObjectRef{Type: target.APIName, PK: e.PK}]; o != nil {
			o.EdgeProps = e.Props
			objs = append(objs, o)
		}
	}
	return objs, nil
}
