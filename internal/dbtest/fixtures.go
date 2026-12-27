package dbtest

import (
	"context"
	"strings"
	"time"

	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// Person is a user with their own tenant.
type Person struct {
	ID     model.ID // user
	Tenant model.ID // the person's own tenant
	Email  string
}

// User creates a user with a personal tenant. name must be unique in the test.
func (e *Env) User(name string) Person {
	e.t.Helper()
	return e.user(name, "null")
}

// Waiting is User for somebody nobody has let in yet.
func (e *Env) Waiting(name string) Person {
	e.t.Helper()
	return e.user(name, "now()")
}

// ByGroup is for somebody whom a group of the sign-on service lets in, if the
// configuration names one. The last login is too long ago if stale.
func (e *Env) ByGroup(p Person, stale bool) {
	e.t.Helper()
	e.Exec(`insert into user_identities (issuer, subject, user_id) values ('test', $1::text, $1::uuid) on conflict do nothing`, string(p.ID))
	e.Exec(`update users set access_until = now() + make_interval(days => $2) where id = $1`, p.ID, map[bool]int{true: 0, false: 20}[stale])
}

func (e *Env) user(name, waiting string) Person {
	e.t.Helper()
	p := Person{ID: model.NewID(), Tenant: model.NewID(), Email: strings.ToLower(name) + "@example.org"}
	e.Exec(`insert into users (id, name, email, ai_allowed, disabled_at, waiting_since) values ($1, $2, $3, true, `+waiting+`, `+waiting+`)`, p.ID, name, p.Email)
	e.Exec(`insert into tenants (id, kind, name, user_id) values ($1, 'person', $2, $3)`, p.Tenant, name, p.ID)
	e.Member(p.Tenant, p.ID, "admin", "active")
	return p
}

// Tenant creates a tenant of kind person (without login), business or virtual.
func (e *Env) Tenant(kind, name string) model.ID {
	e.t.Helper()
	id := model.NewID()
	e.Exec(`insert into tenants (id, kind, name) values ($1, $2, $3)`, id, kind, name)
	return id
}

// Member sets a membership; state is pending, active or declined.
func (e *Env) Member(tenant, user model.ID, role, state string) {
	e.t.Helper()
	e.Exec(`insert into memberships (tenant_id, user_id, role, state) values ($1, $2, $3, $4)
		on conflict (tenant_id, user_id) do update set role = excluded.role, state = excluded.state`, tenant, user, role, state)
}

// Document creates a filed document without files.
func (e *Env) Document(tenant model.ID, title string) model.ID {
	e.t.Helper()
	id := model.NewID()
	e.Exec(`insert into documents (id, tenant_id, title, status, filed_at) values ($1, $2, $3, 'filed', now())`, id, tenant, title)
	return id
}

// Tag creates a tag.
func (e *Env) Tag(tenant model.ID, name string) model.ID {
	e.t.Helper()
	id := model.NewID()
	e.Exec(`insert into tags (id, tenant_id, name) values ($1, $2, $3)`, id, tenant, name)
	return id
}

// ShareDocument shares one document and returns the share.
func (e *Env) ShareDocument(owner, document, target model.ID, permission string) model.ID {
	e.t.Helper()
	id := model.NewID()
	e.Exec(`insert into shares (id, owner_tenant, document_id, target_tenant, permission) values ($1, $2, $3, $4, $5)`,
		id, owner, document, target, permission)
	return id
}

// As returns a context acting as the user, with memberships as they are now.
func (e *Env) As(user model.ID) context.Context {
	e.t.Helper()
	a, err := e.DB.Actor(e.t.Context(), user)
	if err != nil {
		e.t.Fatalf("dbtest: load actor: %v", err)
	}
	return tenancy.With(e.t.Context(), a)
}

// AsTenant returns a context like a job's, acting for one tenant.
func (e *Env) AsTenant(tenant model.ID) context.Context {
	return tenancy.With(e.t.Context(), tenancy.TenantActor(tenant))
}

// Exec runs a statement as superuser.
func (e *Env) Exec(sql string, args ...any) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.Super.Exec(ctx, sql, args...); err != nil {
		e.t.Fatalf("dbtest: %v\n%s", err, sql)
	}
}

// Get reads one value as superuser.
func Get[T any](e *Env, sql string, args ...any) T {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var v T
	if err := e.Super.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
		e.t.Fatalf("dbtest: %v\n%s", err, sql)
	}
	return v
}
