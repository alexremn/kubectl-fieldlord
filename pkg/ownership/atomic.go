package ownership

import (
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/schema"
)

// MarkAtomic sets Atomic on every path whose list or map the object's schema
// declares atomic. root is the object's own type. Paths the schema does not
// describe, or describes as untyped, keep their value.
func (m *Model) MarkAtomic(s *schema.Schema, root schema.TypeRef) {
	for i := range m.Paths {
		if atomicAt(s, root, m.Paths[i].elements) {
			m.Paths[i].Atomic = true
		}
	}
}

func atomicAt(s *schema.Schema, tr schema.TypeRef, path fieldpath.Path) bool {
	for _, pe := range path {
		atom, ok := s.Resolve(tr)
		switch {
		case !ok:
			return false
		case pe.FieldName != nil && atom.Map != nil:
			tr = atom.Map.ElementType
			if f, known := atom.FindField(*pe.FieldName); known {
				tr = f.Type
			}
		case pe.FieldName == nil && atom.List != nil:
			tr = atom.List.ElementType
		default:
			return false
		}
	}
	atom, ok := s.Resolve(tr)
	// ponytail: an untyped atom is scalar, list and map at once, and only the live
	// value could tell which; it stays false. Look the value up if that matters.
	if !ok || atom.Scalar != nil {
		return false
	}
	return atom.List != nil && atom.List.ElementRelationship == schema.Atomic ||
		atom.Map != nil && atom.Map.ElementRelationship == schema.Atomic
}
