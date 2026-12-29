package iam

import (
	"context"
	"fmt"
)

// SetNameUnchecked gives an account, group or role a name past the checks of the stores. Versions up to 1.2.0 accepted
// every name.
func SetNameUnchecked(ctx context.Context, store Store, kind, id, name string) error {
	if s, ok := store.(*PGStore); ok {
		column := map[string]string{"user": "username", "group": "name", "role": "name"}[kind]
		_, err := s.Pool.Exec(ctx, fmt.Sprintf(`UPDATE iam."%s" SET %s = $2 WHERE id = $1`, kind, column), id, name)
		return err
	}
	m := store.(*MemStore)
	m.mu.Lock()
	defer m.mu.Unlock()
	switch kind {
	case "user":
		u := m.users[id]
		u.Username = name
		m.users[id] = u
	case "group":
		g := m.groups[id]
		g.Name = name
		m.groups[id] = g
	case "role":
		r := m.roles[id]
		r.Name = name
		m.roles[id] = r
	}
	return nil
}
