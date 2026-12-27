package ai

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// maxCap in euros is more than anybody means.
const maxCap = 100_000

// Values of model.AIPerson.CapMode.
const (
	capDefault = "default" // the one for everybody
	capNone    = "none"
	capOwn     = "own"
)

var errGroupDecides = httpx.ErrConflict.With("A group of the identity provider decides who may use AI.")

func (s *service) routes(a *app.App) {
	a.Handle("GET /me/ai", s.mine)
	a.Handle("GET /admin/ai", s.costs, app.InstanceAdmin())
	a.Handle("PATCH /admin/ai", s.changeLimits, app.InstanceAdmin())
	a.Handle("PUT /admin/ai/users/{id}", s.changePerson, app.InstanceAdmin())
}

func (s *service) rate(dollars bool) *float64 {
	if !dollars {
		return nil
	}
	return &s.cfg.EURPerUSD
}

func total(chat, documents, search float64) model.AISpent {
	return model.AISpent{Chat: chat, Documents: documents, Search: search, Total: chat + documents + search}
}

// mine tells people what they use, and nobody else.
func (s *service) mine(w http.ResponseWriter, r *http.Request) error {
	out := model.MyAI{Enabled: s.cfg.HetznerAPIKey != ""}
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var chat, documents, search float64
		var dollars bool
		if err := tx.QueryRow(ctx, `select allowed, cap::float8, chat::float8, document::float8, search::float8, refusal, waiting, pays_for, admins,
				priced, dollars, month::text, resumes::text from app_ai_mine()`).
			Scan(&out.Allowed, &out.Cap, &chat, &documents, &search, &out.Refusal, &out.Waiting, &out.PaysFor, &out.Admins,
				&out.Priced, &dollars, &out.Month, &out.Resumes); err != nil {
			return err
		}
		out.Spent, out.EURPerUSD = total(chat, documents, search), s.rate(dollars)
		return s.readOwn(ctx, tx, &out)
	}); err != nil {
		return err
	}
	out.Enabled = out.Enabled || out.Own != nil
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) costs(w http.ResponseWriter, r *http.Request) error {
	var out model.AICosts
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		out = model.AICosts{Enabled: s.cfg.HetznerAPIKey != ""}
		var dollars bool
		if err := tx.QueryRow(ctx, `select new_users_allowed, own_allowed, user_cap::float8, total_cap::float8, dollars, month::text, resumes::text, total_cap_chosen from app_ai_limits()`).
			Scan(&out.NewUsersAllowed, &out.OwnAllowed, &out.UserCap, &out.TotalCap, &dollars, &out.Month, &out.Resumes, &out.TotalCapChosen); err != nil {
			return err
		}
		out.EURPerUSD = s.rate(dollars)
		rows, err := tx.Query(ctx, `select user_id, coalesce(name, ''), disabled, allowed, by_issuer, cap_mode, own_cap::float8, cap::float8,
			chat::float8, document::float8, search::float8, waiting, lapsed from app_ai_costs()`)
		if err != nil {
			return err
		}
		out.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (p model.AIPerson, err error) {
			var chat, documents, search float64
			var byIssuer bool
			err = row.Scan(&p.UserID, &p.Name, &p.Disabled, &p.Allowed, &byIssuer, &p.CapMode, &p.OwnCap, &p.Cap, &chat, &documents, &search, &p.Waiting, &p.Lapsed)
			p.Spent, p.Managed = total(chat, documents, search), byIssuer && s.cfg.OIDCAIGroup != ""
			return p, err
		})
		if err != nil {
			return err
		}
		for _, p := range out.Items {
			out.Spent = total(out.Spent.Chat+p.Spent.Chat, out.Spent.Documents+p.Spent.Documents, out.Spent.Search+p.Spent.Search)
		}
		if rows, err = tx.Query(ctx, `select provider, model, eur::float8 from app_ai_unpriced()`); err != nil {
			return err
		}
		out.Unpriced, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.AIUnpriced])
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// readCap reads an amount in euros or null.
func readCap(raw json.RawMessage) (v *float64, ok bool) {
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	return v, v == nil || *v >= 0 && *v <= maxCap && math.Abs(*v*100-math.Round(*v*100)) < 1e-6
}

func (s *service) changeLimits(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		NewUsersAllowed   *bool
		OwnAllowed        *bool
		UserCap, TotalCap json.RawMessage // a number, null for none, absent to keep it
	}](r)
	if err != nil {
		return err
	}
	change := map[string]any{}
	if in.NewUsersAllowed != nil {
		change["newUsersAllowed"] = *in.NewUsersAllowed
	}
	if in.OwnAllowed != nil {
		change["ownAllowed"] = *in.OwnAllowed
	}
	for name, raw := range map[string]json.RawMessage{"userCap": in.UserCap, "totalCap": in.TotalCap} {
		if raw == nil {
			continue
		}
		v, ok := readCap(raw)
		if !ok {
			return httpx.Invalid(name, "invalid")
		}
		change[name] = v
	}
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_ai_set_limits($1::jsonb)`, db.JSON(change))
		return err
	}); err != nil {
		return err
	}
	s.noted(r, "", change)
	return s.costs(w, r)
}

func (s *service) changePerson(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Allowed *bool
		CapMode string // empty: keep it
		Cap     json.RawMessage
	}](r)
	if err != nil {
		return err
	}
	change := map[string]any{}
	if in.Allowed != nil {
		change["allowed"] = *in.Allowed
	}
	if in.CapMode != "" {
		if !slices.Contains([]string{capDefault, capNone, capOwn}, in.CapMode) {
			return httpx.Invalid("capMode", "invalid")
		}
		change["capMode"] = in.CapMode
	}
	if in.CapMode == capOwn {
		v, ok := readCap(in.Cap)
		if !ok || v == nil {
			return httpx.Invalid("cap", "invalid")
		}
		change["cap"] = v
	}
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if in.Allowed != nil && s.cfg.OIDCAIGroup != "" {
			var byIssuer bool
			if err := tx.QueryRow(ctx, `select coalesce((select by_issuer from app_ai_costs() where user_id = $1::uuid), false)`, id).Scan(&byIssuer); err != nil {
				return err
			}
			if byIssuer {
				return errGroupDecides
			}
		}
		var found bool
		if err := tx.QueryRow(ctx, `select app_ai_set_user($1::uuid, $2::jsonb)`, id, db.JSON(change)).Scan(&found); err != nil {
			return err
		}
		if !found {
			return httpx.ErrNotFound
		}
		return nil
	}); err != nil {
		return err
	}
	s.noted(r, id, change)
	return s.costs(w, r)
}

// noted writes to the log who has changed what.
func (s *service) noted(r *http.Request, person model.ID, change map[string]any) {
	actor, _ := tenancy.For(r.Context())
	text, _ := json.Marshal(change)
	s.log.InfoContext(r.Context(), "the limits for AI were changed", "by", actor.UserID, "person", person, "change", string(text))
}
