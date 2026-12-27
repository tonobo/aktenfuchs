package ai

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

var (
	// errScope is a mistake in our own code.
	errScope = errors.New("ai: a request must name its documents or say that it has none")
	// Both are app.ErrPolicyNone for the caller. OCR tells them apart: a scan
	// with policy none can be read here, one that is gone cannot.
	errNone = fmt.Errorf("%w (none)", app.ErrPolicyNone)
	errGone = fmt.Errorf("%w (not visible)", app.ErrPolicyNone)
	// The owner keeps to another provider.
	errClosed = fmt.Errorf("%w (another provider)", app.ErrPolicyNone)
)

// checkScope refuses requests that do not say whose content they carry.
func checkScope(s model.AIScope) error {
	if (len(s.Docs) > 0) == s.NoDocuments || slices.Contains(s.Docs, "") {
		return jobs.Permanent(errScope)
	}
	return nil
}

// guard asks the database whether the documents may go to a provider now. It
// runs right before every single request, retries included: while a chat is
// open or a job waits, a share can end and a policy can change. Documents in
// the trash count as gone, unless the person has asked to look there. Those of tenants that keep to another provider than
// account count as closed. The text of a mail, which is all of a document that is
// a mail, stays here as soon as a document that came with it is without AI.
func (s *service) guard(ctx context.Context, scope model.AIScope, account model.ID) error {
	if err := checkScope(scope); err != nil || scope.NoDocuments && scope.Mailbox == "" {
		return err
	}
	ctx, err := s.currentActor(ctx)
	if err != nil {
		return err
	}
	if scope.NoDocuments {
		return s.guardMailbox(ctx, scope.Mailbox)
	}
	ids, mails := slices.Compact(slices.Sorted(slices.Values(scope.Docs))), append([]model.ID{}, scope.Mails...)
	var visible, none, closed int
	err = s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(*), count(*) filter (where ai_policy <> 'standard'
					or (mime = 'message/rfc822' or id = any ($3::uuid[])) and app_mail_closed(id)),
				count(*) filter (where tenant_id = any ((select app_ai_closed($2::uuid))::uuid[]))
			from documents where id = any($1::uuid[]) and (status <> 'trashed' or id = any ($4::uuid[]))`, ids, account, mails, append([]model.ID{}, scope.Trash...)).Scan(&visible, &none, &closed)
	})
	switch {
	case err != nil:
		return fmt.Errorf("check AI policy: %w", err)
	case visible != len(ids):
		return errGone
	case none > 0:
		return errNone
	case closed > 0:
		return errClosed
	}
	return nil
}

func (s *service) guardMailbox(ctx context.Context, channel model.ID) error {
	var allowed bool
	err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from channels c join tenants t on t.id = c.tenant_id
			where c.id = $1 and c.judging_since is not null and c.ai_policy = 'standard' and t.ai_policy_default = 'standard')`, channel).Scan(&allowed)
	})
	switch {
	case err != nil:
		return fmt.Errorf("check AI policy: %w", err)
	case !allowed:
		return errNone
	}
	return nil
}

// currentActor drops the memberships that a user has lost since the actor was
// loaded. It never adds any: a caller may have narrowed the actor on purpose.
func (s *service) currentActor(ctx context.Context) (context.Context, error) {
	a, ok := tenancy.For(ctx)
	if !ok {
		return ctx, db.ErrNoActor
	}
	if a.UserID == "" {
		return ctx, nil // a job for one tenant
	}
	now, err := s.db.Actor(ctx, a.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ctx, errGone // the user is disabled
	}
	if err != nil {
		return ctx, fmt.Errorf("load actor: %w", err)
	}
	lost := func(t model.ID) bool { return !now.CanRead(t) }
	a.Read = slices.DeleteFunc(slices.Clone(a.Read), lost)
	a.Edit = slices.DeleteFunc(slices.Clone(a.Edit), lost)
	a.Admin = slices.DeleteFunc(slices.Clone(a.Admin), lost)
	return tenancy.With(ctx, a), nil
}
