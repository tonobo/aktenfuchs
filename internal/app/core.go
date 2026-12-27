package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
	"aktenfuchs/migrations"
	"aktenfuchs/web"
)

const (
	pingInterval    = 25 * time.Second
	refreshInterval = 15 * time.Second
	readyTimeout    = 2 * time.Second
)

// registerCore adds the routes the core owns: login, profile, events, jobs,
// PDF passwords, administration, health and the user interface.
func (a *App) registerCore() {
	a.Handle("GET /auth/config", a.authConfig, Public())
	a.Handle("POST /auth/local", a.localLogin, Public())
	a.Handle("POST /auth/logout", a.Auth.Logout, Public())
	a.Handle("GET /auth/login", a.Auth.BeginOIDC, Public())
	a.Handle("GET /auth/callback", a.Auth.FinishOIDC, Public())
	// The one thing somebody can ask who has not been let in yet.
	a.Handle("GET /auth/waiting", a.waiting, Public())
	a.Handle("GET /me", a.getMe)
	a.Handle("POST /me/restored", a.seenRestore)
	a.Handle("PATCH /me", a.patchMe)
	a.Handle("GET /events", a.stream, Streaming())

	a.Handle("GET /jobs", a.listJobs)
	a.Handle("POST /jobs/{id}/retry", a.retryJob)

	a.Handle("GET /pdf-passwords", a.listPDFPasswords)
	a.Handle("POST /pdf-passwords", a.addPDFPassword)
	a.Handle("DELETE /pdf-passwords/{id}", a.deletePDFPassword)

	a.Handle("GET /admin/users", a.listUsers, InstanceAdmin())
	a.Handle("POST /admin/users", a.addUser, InstanceAdmin())
	a.Handle("PATCH /admin/users/{id}", a.changeUser, InstanceAdmin())
	a.Handle("GET /admin/access", a.getAccess, InstanceAdmin())
	a.Handle("PATCH /admin/access", a.changeAccess, InstanceAdmin())
	a.Handle("GET /admin/status", a.status, InstanceAdmin())

	a.Handle("POST /share-target", func(w http.ResponseWriter, r *http.Request) error {
		// Normally the service worker takes shared files. Without it they are lost,
		// and the page says so.
		http.Redirect(w, r, "/upload?incoming=failed", http.StatusSeeOther)
		return nil
	}, Public(), Absolute())
	a.alive(a.Mux)
	if a.Config.MetricsListen == "" || a.Config.MetricsListen == "off" {
		a.ready(a.Mux) // asks the database, so it is not for the public if it can be elsewhere
	}
	a.Mux.Handle("/api/", httpx.Handler(a.Log, func(http.ResponseWriter, *http.Request) error { return httpx.ErrNotFound }))
	a.Mux.Handle("/", spa(web.Dist())) // not "GET /", which conflicts with "/api/"
}

func (a *App) alive(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
}

func (a *App) ready(mux *http.ServeMux) {
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		// Fails without a database and before all migrations of this version.
		if err := a.DB.Current(ctx, migrations.Files); err != nil {
			a.Log.WarnContext(ctx, "not ready", "err", err)
			http.Error(w, "database not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
}

func (a *App) authConfig(w http.ResponseWriter, _ *http.Request) error {
	return httpx.JSON(w, http.StatusOK, model.AuthConfig{OIDC: a.Auth.OIDC(), Local: a.Config.LocalLogin, Demo: a.Config.Demo})
}

func (a *App) localLogin(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct{ Email, Password string }](r)
	if err != nil {
		return err
	}
	user, err := a.Auth.LoginLocal(r, in.Email, in.Password)
	if err != nil {
		return err
	}
	actor, err := a.DB.Actor(r.Context(), user)
	if errors.Is(err, db.ErrSignInAgain) { // a password says nothing about the group
		return httpx.ErrSignInAgain.With("Please sign in through the sign-on service.")
	}
	waits := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !waits {
		return err
	}
	if err := a.Auth.StartSession(r.Context(), w, user); err != nil {
		return err
	}
	if err := a.Auth.RememberBrowser(w, in.Email); err != nil {
		return err
	}
	if waits { // the session is good for GET /auth/waiting only
		return httpx.ErrApprovalPending
	}
	me, err := a.me(tenancy.With(r.Context(), actor))
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, me)
}

func (a *App) getMe(w http.ResponseWriter, r *http.Request) error {
	me, err := a.me(r.Context())
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, me)
}

func (a *App) me(ctx context.Context) (me model.Me, err error) {
	actor, _ := tenancy.For(ctx)
	me.Features = a.features()
	if me.Features.AI, err = a.HasAI(ctx); err != nil {
		return me, err
	}
	err = a.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		u := &me.User
		if err := tx.QueryRow(ctx, `select u.id, u.name, u.email, u.locale, u.theme, u.mascot, u.is_admin,
			(select t.id from tenants t where t.user_id = u.id) from users u where u.id = $1`, actor.UserID).
			Scan(&u.ID, &u.Name, &u.Email, &u.Locale, &u.Theme, &u.Mascot, &u.IsAdmin, &u.PersonalTenantID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select id, kind, name, color, user_id is not null, ai_policy_default from tenants
			order by user_id is distinct from $1::uuid, kind, lower(name)`, actor.UserID)
		if err != nil {
			return err
		}
		var t model.Tenant
		if _, err := pgx.ForEachRow(rows, []any{&t.ID, &t.Kind, &t.Name, &t.Color, &t.HasLogin, &t.AIPolicyDefault}, func() error {
			c := t
			if c.Role = roleIn(actor, t.ID); c.Role == nil {
				me.Invitations = append(me.Invitations, c)
			} else {
				me.Tenants = append(me.Tenants, c)
			}
			return nil
		}); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select exists (select 1 from channels where kind = 'escl' and enabled)`).Scan(&me.Features.Scan); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select app_accounts_waiting()`).Scan(&me.WaitingAccounts); err != nil {
			return err
		}
		if me.SignIn, err = a.Auth.SignIn(ctx, tx, actor.UserID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select app_restored_to()`).Scan(&me.RestoredTo); err != nil {
			return err
		}
		if me.RestoredTo != nil {
			if err := tx.QueryRow(ctx, `select array_remove(array[
				case when exists (select 1 from calendar_tokens where off) then 'calendar' end,
				case when exists (select 1 from api_tokens where off) then 'tokens' end,
				case when exists (select 1 from webhooks where not enabled and tenant_id = any (app_admin_tenants())) then 'webhooks' end,
				case when exists (select 1 from integrations where kind = 'firefly' and config->>'enabled' = 'false' and tenant_id = any (app_admin_tenants())) then 'firefly' end], null)`).Scan(&me.RestoredOff); err != nil {
				return err
			}
		}
		me.InboxCount, err = inboxCount(ctx, tx)
		return err
	})
	return me, err
}

// seenRestore notes that the person knows that the server went back in time.
func (a *App) seenRestore(w http.ResponseWriter, r *http.Request) error {
	if err := a.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into dismissed_tips (user_id, key) values (app_user(), 'restored') on conflict (user_id, key) do update set dismissed_at = now()`)
		return err
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// remindToSignIn tells people once, before what a group gives them rests.
func (a *App) remindToSignIn(ctx context.Context) error {
	users, err := a.Auth.SignInSoon(ctx)
	errs := []error{err}
	for _, user := range users {
		actor, err := a.DB.Actor(ctx, user)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err == nil {
			err = a.DB.Tx(tenancy.With(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
				return a.Services.Notifier().Notify(ctx, tx, model.Notification{Kind: model.NotifySignIn, User: user})
			})
		}
		if err == nil || errors.Is(err, httpx.ErrUnavailable) { // without push there is still the note in the app
			err = a.Auth.SignInWarned(ctx, user)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func roleIn(a tenancy.Actor, t model.ID) *model.Role {
	for _, m := range []struct {
		ids  []model.ID
		role model.Role
	}{{a.Admin, model.RoleAdmin}, {a.Edit, model.RoleEditor}, {a.Read, model.RoleViewer}} {
		if slices.Contains(m.ids, t) {
			return &m.role
		}
	}
	return nil
}

// HasAI reports whether there is a provider that answers the actor: that of the
// installation or an own one.
func (a *App) HasAI(ctx context.Context) (has bool, err error) {
	if a.Config.HetznerAPIKey != "" {
		return true, nil
	}
	err = a.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select app_ai_has_own()`).Scan(&has)
	})
	return has, err
}

// features says what the UI may offer. AI depends on the person, see HasAI.
func (a *App) features() model.Features {
	f := model.Features{OCR: a.Config.OCRProvider == config.OCRTesseract || a.Config.MistralAPIKey != "",
		Mail: a.Config.ReceivesMail(), Connect: a.Config.MCPOAuth}
	if key, err := a.Config.VAPIDKey(); err == nil {
		f.Push = true
		f.VAPIDPublicKey = vapidPublic(key)
	}
	return f
}

// inboxCount counts what the actor can file.
func inboxCount(ctx context.Context, tx pgx.Tx) (n int, err error) {
	err = tx.QueryRow(ctx, `select count(*) from documents where status = 'inbox' and tenant_id = any ((select app_edit_tenants())::uuid[])`).Scan(&n)
	return n, err
}

func (a *App) patchMe(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct{ Name, Locale, Theme, Mascot *string }](r)
	if err != nil {
		return err
	}
	var bad []string
	if in.Name != nil {
		if *in.Name = strings.TrimSpace(*in.Name); *in.Name == "" {
			bad = append(bad, "name", "required")
		}
	}
	for _, f := range []struct {
		name    string
		value   *string
		allowed []string
	}{
		{"locale", in.Locale, []string{"de", "en"}},
		{"theme", in.Theme, []string{"system", "light", "dark"}},
		{"mascot", in.Mascot, []string{"full", "quiet", "off"}},
	} {
		if f.value != nil && !slices.Contains(f.allowed, *f.value) {
			bad = append(bad, f.name, "invalid")
		}
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	actor, _ := tenancy.For(r.Context())
	if err := a.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update users set name = coalesce($2::text, name), locale = coalesce($3::text, locale),
			theme = coalesce($4::text, theme), mascot = coalesce($5::text, mascot) where id = $1`,
			actor.UserID, in.Name, in.Locale, in.Theme, in.Mascot)
		return err
	}); err != nil {
		return err
	}
	return a.getMe(w, r)
}

// stream is GET /events. Memberships are read again while it is open.
func (a *App) stream(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	actor, _ := tenancy.For(ctx)
	sub, cancel := a.Events.Subscribe()
	defer cancel()

	last := -1
	sendInbox := func(s *httpx.Stream) error {
		n := 0
		if err := a.DB.Tx(tenancy.With(ctx, actor), func(ctx context.Context, tx pgx.Tx) (err error) {
			n, err = inboxCount(ctx, tx)
			return err
		}); err != nil {
			return err
		}
		if n == last {
			return nil
		}
		last = n
		return s.Send(events.TypeInbox, model.InboxEvent{Count: n})
	}
	s := httpx.NewStream(w)
	if err := sendInbox(s); err != nil {
		return nil // the answer has begun, there is no way to report errors
	}
	ping, refresh := time.NewTicker(pingInterval), time.NewTicker(refreshInterval)
	defer ping.Stop()
	defer refresh.Stop()
	for {
		var err error
		reload := false
		select {
		case <-ctx.Done():
			return nil
		case <-ping.C:
			err = s.Send("ping", struct{}{})
		case <-refresh.C:
			reload = true
		case e, ok := <-sub:
			if !ok {
				return nil // the browser connects again
			}
			if !e.For(actor) {
				continue
			}
			if err = s.Send(e.Type, json.RawMessage(e.Data)); err == nil && e.Type == events.TypeDocument {
				err = sendInbox(s)
			}
			reload = e.Type == events.TypeMembership
		}
		if err == nil && reload {
			// A login that ended or a user who was disabled closes the stream.
			if actor, err = a.Auth.Recheck(r); err == nil {
				err = sendInbox(s)
			}
		}
		if err != nil {
			return nil
		}
	}
}

func (a *App) listJobs(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.Limit(r)
	if err != nil {
		return err
	}
	state := r.URL.Query().Get("state")
	if state != "" && !slices.Contains([]string{"queued", "running", "done", "dead"}, state) {
		return httpx.ErrBadRequest.With("state is not valid.")
	}
	type cursor struct {
		At time.Time
		ID model.ID
	}
	var after cursor
	more, err := httpx.DecodeCursor(r, &after)
	if err != nil {
		return err
	}
	var page model.Page[model.Job]
	if err := a.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select count(*) from jobs where $1::text = '' or state = $1`, state).Scan(&page.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select id, kind, document_id, state, attempts, coalesce(last_error, ''), updated_at from jobs
			where ($1::text = '' or state = $1) and (not $2::boolean or (updated_at, id) < ($3::timestamptz, $4::uuid))
			order by updated_at desc, id desc limit $5`, state, more, after.At, after.ID, limit+1)
		if err != nil {
			return err
		}
		page.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.Job])
		return err
	}); err != nil {
		return err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		end := page.Items[limit-1]
		page.NextCursor = httpx.EncodeCursor(cursor{end.UpdatedAt, end.ID})
	}
	return httpx.JSON(w, http.StatusOK, page)
}

func (a *App) retryJob(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var job model.Job
	err = a.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `update jobs set state = 'queued', attempts = 0, outages = 0, fetched = false, run_at = now(), updated_at = now()
			where id = $1 and state = 'dead'
			returning id, kind, document_id, state, attempts, coalesce(last_error, ''), updated_at`, id).
			Scan(&job.ID, &job.Kind, &job.DocumentID, &job.State, &job.Attempts, &job.Error, &job.UpdatedAt)
	})
	if err != nil {
		return err // conflict: the same job is already waiting
	}
	return httpx.JSON(w, http.StatusOK, job)
}

func (a *App) listUsers(w http.ResponseWriter, r *http.Request) error {
	users, err := a.Auth.Users(r.Context())
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, model.Page[model.AdminUser]{Items: users, Total: len(users)})
}

func (a *App) addUser(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Name, Email, Password, Locale string
		IsAdmin                       bool     `json:"isAdmin"`
		TenantID                      model.ID `json:"tenantId"`
	}](r)
	if err != nil {
		return err
	}
	if in.Locale != "" && in.Locale != "de" && in.Locale != "en" {
		return httpx.Invalid("locale", "invalid")
	}
	user, _, err := a.Auth.CreateUser(r.Context(), auth.NewUser{Name: in.Name, Email: in.Email, Password: in.Password,
		Locale: in.Locale, IsAdmin: in.IsAdmin, Tenant: in.TenantID})
	if err != nil {
		return err
	}
	return a.answerUser(w, r, http.StatusCreated, user)
}

func (a *App) changeUser(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Name     *string `json:"name"`
		IsAdmin  *bool   `json:"isAdmin"`
		Disabled *bool   `json:"disabled"`
		Password *string `json:"password"`
		Waiting  *bool   `json:"waiting"`
		AI       *bool   `json:"aiAllowed"`
	}](r)
	if err != nil {
		return err
	}
	if err := a.Auth.ChangeUser(r.Context(), id, auth.UserChange{Name: in.Name, IsAdmin: in.IsAdmin, Disabled: in.Disabled,
		Password: in.Password, Waiting: in.Waiting, AIAllowed: in.AI}); err != nil {
		return err
	}
	return a.answerUser(w, r, http.StatusOK, id)
}

func (a *App) waiting(w http.ResponseWriter, r *http.Request) error {
	out, err := a.Auth.Waiting(r)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (a *App) getAccess(w http.ResponseWriter, r *http.Request) error {
	out, err := a.Auth.Access(r.Context())
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (a *App) changeAccess(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		NewAccounts string `json:"newAccounts"`
	}](r)
	if err != nil {
		return err
	}
	if err := a.Auth.SetNewAccounts(r.Context(), in.NewAccounts); err != nil {
		return err
	}
	return a.getAccess(w, r)
}

func (a *App) answerUser(w http.ResponseWriter, r *http.Request, status int, id model.ID) error {
	users, err := a.Auth.Users(r.Context())
	if err != nil {
		return err
	}
	i := slices.IndexFunc(users, func(u model.AdminUser) bool { return u.ID == id })
	if i < 0 {
		return httpx.ErrNotFound
	}
	return httpx.JSON(w, status, users[i])
}

func (a *App) status(w http.ResponseWriter, r *http.Request) error {
	c := a.Config
	ocr := "tesseract"
	if c.OCRProvider == config.OCRMistral {
		ocr = c.ModelOCR
	}
	s := model.AdminStatus{Version: Version, OCRProvider: c.OCRProvider, AI: c.HetznerAPIKey != "", Documents: map[string]int{},
		Models:  map[string]string{"chat": c.ModelChat, "extract": c.ModelExtract, "sort": c.ModelSort, "embed": c.ModelEmbed, "ocr": ocr},
		Efforts: map[string]string{"chat": c.EffortChat, "extract": c.EffortExtract, "sort": c.EffortSort}}
	if err := a.DB.System(r.Context(), db.Metrics, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select n, bytes from metrics_blobs`).Scan(&s.BlobCount, &s.BlobBytes); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select status, n from metrics_documents`)
		if err != nil {
			return err
		}
		var status string
		var n int
		if _, err := pgx.ForEachRow(rows, []any{&status, &n}, func() error { s.Documents[status] = n; return nil }); err != nil {
			return err
		}
		if rows, err = tx.Query(ctx, `select kind, state, n, oldest_seconds from metrics_jobs order by 1, 2`); err != nil {
			return err
		}
		s.Jobs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.JobStats])
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, s)
}
