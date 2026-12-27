package taxonomy

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const maxHints = 100 // aliases, domains or IBANs of one correspondent

func listCorrespondents(ctx context.Context, tx pgx.Tx, tenant, id model.ID) ([]model.Correspondent, error) {
	rows, err := tx.Query(ctx, `with n as (select correspondent_id as id, count(*) as n from documents
			where status not in ('trashed', 'part') and correspondent_id is not null and tenant_id = any (app_read_tenants()) group by correspondent_id)
		select c.id, c.tenant_id, c.name, c.aliases, c.email_domains, c.ibans, coalesce(n.n, 0)::int from correspondents c left join n on n.id = c.id
		where c.tenant_id = any (app_read_tenants()) and ($1::uuid is null or c.tenant_id = $1::uuid) and ($2::uuid is null or c.id = $2::uuid)
		order by lower(c.name), c.id`, tenant, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[model.Correspondent])
}

// hints are what recognizes a correspondent. Nil lists do not change.
type hints struct {
	Aliases      *[]string `json:"aliases"`
	EmailDomains *[]string `json:"emailDomains"`
	IBANs        *[]string `json:"ibans"`
}

// clean brings the values into the form that ingest compares with.
func (h *hints) clean() (bad []string) {
	each := func(field string, list *[]string, fn func(string) string) {
		if list == nil {
			return
		}
		out := []string{}
		for _, s := range *list {
			s = fn(text.Line(s))
			if len(s) > text.MaxName {
				bad = append(bad, field, "too_long")
				return
			}
			if s != "" && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		if len(out) > maxHints {
			bad = append(bad, field, "too_long")
		}
		*list = out
	}
	each("aliases", h.Aliases, func(s string) string { return s })
	each("emailDomains", h.EmailDomains, func(s string) string { return strings.ToLower(s[strings.LastIndexByte(s, '@')+1:]) })
	each("ibans", h.IBANs, func(s string) string { return strings.ToUpper(strings.ReplaceAll(s, " ", "")) })
	return bad
}

func (m *module) createCorrespondent(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		TenantID model.ID `json:"tenantId"`
		Name     string   `json:"name"`
		hints
	}](r)
	if err != nil {
		return err
	}
	if bad := append(checkName(&in.Name), in.clean()...); len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	return write(m, w, r, http.StatusCreated, listCorrespondents, func(ctx context.Context, tx pgx.Tx) (model.ID, error) {
		if err := checkOwner(ctx, tx, in.TenantID); err != nil {
			return "", err
		}
		id := model.NewID()
		_, err := tx.Exec(ctx, `insert into correspondents (id, tenant_id, name, aliases, email_domains, ibans)
			values ($1, $2, $3, coalesce($4::text[], '{}'), coalesce($5::text[], '{}'), coalesce($6::text[], '{}'))`,
			id, in.TenantID, in.Name, in.Aliases, in.EmailDomains, in.IBANs)
		return id, err
	})
}

func (m *module) changeCorrespondent(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Name *string `json:"name"`
		hints
	}](r)
	if err != nil {
		return err
	}
	if bad := append(checkName(in.Name), in.clean()...); len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	return write(m, w, r, http.StatusOK, listCorrespondents, func(ctx context.Context, tx pgx.Tx) (model.ID, error) {
		tenant, err := owned(ctx, tx, "correspondents", id)
		if err != nil {
			return "", err
		}
		if err := hold(ctx, tx, "correspondents", tenant, id); err != nil {
			return "", err
		}
		_, err = tx.Exec(ctx, `update correspondents set name = coalesce($2::text, name), aliases = coalesce($3::text[], aliases),
			email_domains = coalesce($4::text[], email_domains), ibans = coalesce($5::text[], ibans) where id = $1`,
			id, in.Name, in.Aliases, in.EmailDomains, in.IBANs)
		return id, err
	})
}

// mergeCorrespondents keeps the old name as an alias, so that the next letter
// finds the right one.
func mergeCorrespondents(ctx context.Context, tx pgx.Tx, _, from, into model.ID, _ bool) error {
	for _, sql := range []string{
		`update documents set correspondent_id = $2::uuid where correspondent_id = $1::uuid`,
		`update correspondents c set
			aliases = array(select distinct x from unnest(c.aliases || f.aliases || f.name) x where lower(x) <> lower(c.name) order by x),
			email_domains = array(select distinct x from unnest(c.email_domains || f.email_domains) x order by x),
			ibans = array(select distinct x from unnest(c.ibans || f.ibans) x order by x)
			from correspondents f where f.id = $1::uuid and c.id = $2::uuid`,
	} {
		if _, err := tx.Exec(ctx, sql, from, into); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `delete from correspondents where id = $1`, from)
	return err
}
