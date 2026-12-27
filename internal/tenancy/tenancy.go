// Package tenancy says on whose behalf code runs and which tenants it may use.
package tenancy

import (
	"context"
	"slices"

	"aktenfuchs/internal/model"
)

type ctxKey struct{}

// Actor is the acting user, or a worker acting for one tenant (no UserID).
// Every tenant, virtual ones included, is listed once, under its highest role.
type Actor struct {
	UserID        model.ID
	Read          []model.ID // role viewer
	Edit          []model.ID // role editor
	Admin         []model.ID // role admin
	InstanceAdmin bool       // manages users and operations, sees no foreign documents
	// OnlyReads is for programs that a person has connected: the database shows
	// them documents and little else, and refuses every change.
	OnlyReads bool
}

// With returns a context that acts as a.
func With(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, ctxKey{}, a)
}

// For returns the actor of ctx.
func For(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(ctxKey{}).(Actor)
	return a, ok
}

// TenantActor is a worker acting for one tenant with full rights there.
func TenantActor(tenantID model.ID) Actor {
	return Actor{Admin: []model.ID{tenantID}}
}

// Reader is a program acting for a, see OnlyReads.
func (a Actor) Reader() Actor {
	return Actor{UserID: a.UserID, Read: a.Readable(), OnlyReads: true}
}

// Readable returns all tenants whose content the actor may read.
func (a Actor) Readable() []model.ID { return slices.Concat(a.Read, a.Edit, a.Admin) }

// Editable returns all tenants whose content the actor may change.
func (a Actor) Editable() []model.ID { return slices.Concat(a.Edit, a.Admin) }

// CanRead reports whether the actor may read content of tenant t.
func (a Actor) CanRead(t model.ID) bool { return slices.Contains(a.Read, t) || a.CanEdit(t) }

// CanEdit reports whether the actor may change content of tenant t.
func (a Actor) CanEdit(t model.ID) bool { return slices.Contains(a.Edit, t) || a.CanAdmin(t) }

// CanAdmin reports whether the actor manages tenant t.
func (a Actor) CanAdmin(t model.ID) bool { return slices.Contains(a.Admin, t) }
