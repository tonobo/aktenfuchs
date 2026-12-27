package backup

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
)

// Review is what an admin has to look through after a restore: whoever was
// blocked, removed or no longer shared with since the snapshot has the old
// rights again, and only people know that. It names people and archives, but
// nothing about documents and tags.
type Review struct {
	To      time.Time      `json:"to"` // the moment of the snapshot
	People  []reviewPerson `json:"people"`
	Members []reviewMember `json:"members"` // without everybody's own archive
	Shares  []reviewShare  `json:"shares"`
}

type reviewPerson struct {
	Name    string `json:"name"`
	Email   string `json:"email"`
	Admin   bool   `json:"admin"`
	Blocked bool   `json:"blocked"` // or waits
}

type reviewMember struct {
	Archive string `json:"archive"`
	Name    string `json:"name"`
	Role    string `json:"role"`
	Pending bool   `json:"pending"`
}

type reviewShare struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Documents int    `json:"documents"`
	Groups    int    `json:"groups"` // tags and channels, with all their documents
}

// review reads it. The restore uses it as well, before the update to the
// current schema, so it needs nothing that is newer than the first snapshots.
func review(ctx context.Context, tx pgx.Tx, to time.Time) (r Review, err error) {
	r.To = to
	rows, err := tx.Query(ctx, `select name, email, is_admin, disabled_at is not null from users order by lower(name), id`)
	if err != nil {
		return r, err
	}
	if r.People, err = pgx.CollectRows(rows, pgx.RowToStructByPos[reviewPerson]); err != nil {
		return r, err
	}
	rows, err = tx.Query(ctx, `select t.name, u.name, m.role, m.state = 'pending' from memberships m join tenants t on t.id = m.tenant_id join users u on u.id = m.user_id
		where t.user_id is distinct from m.user_id order by lower(t.name), t.id, lower(u.name), u.id`)
	if err != nil {
		return r, err
	}
	if r.Members, err = pgx.CollectRows(rows, pgx.RowToStructByPos[reviewMember]); err != nil {
		return r, err
	}
	rows, err = tx.Query(ctx, `select o.name, t.name, count(s.document_id)::integer, count(*) filter (where s.document_id is null)::integer
		from shares s join tenants o on o.id = s.owner_tenant join tenants t on t.id = s.target_tenant
		where s.revoked_at is null group by o.id, o.name, t.id, t.name order by lower(o.name), o.id, lower(t.name), t.id`)
	if err != nil {
		return r, err
	}
	r.Shares, err = pgx.CollectRows(rows, pgx.RowToStructByPos[reviewShare])
	return r, err
}

func (s *service) getReview(w http.ResponseWriter, r *http.Request) error {
	restored, err := s.restored(r.Context())
	if err != nil {
		return err
	}
	if restored == nil {
		return httpx.ErrNotFound
	}
	var out Review
	if err := s.system(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		out, err = review(ctx, tx, restored.To)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// show prints it for whoever restores.
func (r Review) show(c *commandLine) {
	c.print("\nThe server is back at the state of %s. Whatever was ended after that counts again: look through\n"+
		"this list, and block, remove or end anew what must not be. The app shows it to administrators as well.", r.To.Local().Format(time.DateTime))
	c.print("\nPeople:")
	for _, p := range r.People {
		note := ""
		if p.Admin {
			note += ", administrator"
		}
		if p.Blocked {
			note += ", may not come in"
		}
		c.print("  %s <%s>%s", p.Name, p.Email, note)
	}
	if len(r.Members) > 0 {
		c.print("\nMembers of archives, beside everybody's own:")
	}
	for _, m := range r.Members {
		role := m.Role
		if m.Pending {
			role = "invited as " + role
		}
		c.print("  %s: %s (%s)", m.Archive, m.Name, role)
	}
	if len(r.Shares) > 0 {
		c.print("\nShares:")
	}
	for _, s := range r.Shares {
		c.print("  %s shares with %s: %d documents, %d tags or channels", s.From, s.To, s.Documents, s.Groups)
	}
	c.print("")
}
