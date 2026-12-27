package ai

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// Who pays decides app_ai_payer: for a chat and a search the person who asks,
// for a document whoever its tenant belongs to.
const (
	purposeChat     = "chat"
	purposeDocument = "document"
	purposeSearch   = "search"
)

const (
	busyJob     = 15 * time.Second // a job comes back later
	busyPerson  = 30 * time.Second // somebody waits for the answer
	busyLook    = 300 * time.Millisecond
	holdMargin  = time.Minute // a reservation outlives its request by this
	bookTries   = 3
	bookPause   = 200 * time.Millisecond
	bytesPerIn  = 2 // fewer bytes than a token has, so an estimate is never too low
	unknownUsed = 4 // bytes per token, if the provider does not say how many
)

// refusedChanged: the request was made for another provider than the one that
// counts by now.
const refusedChanged = "changed"

// refusals are the answers of app_ai_reserve.
var refusals = map[string]error{
	app.WaitsNotAllowed: app.ErrAINotAllowed, app.WaitsCap: app.ErrAICap, app.WaitsCapTotal: app.ErrAICapTotal,
	app.WaitsOwnCap: app.ErrAIOwnCap, app.WaitsOwnOff: app.ErrAIOwnOff, app.WaitsOwnStopped: app.ErrAIOwnStopped,
	"busy": app.ErrAIBusy, refusedChanged: app.ErrAIBusy,
}

func purposeOf(operation string, actor tenancy.Actor) string {
	switch {
	case actor.UserID == "":
		return purposeDocument
	case operation == "chat":
		return purposeChat
	case operation == "embed":
		return purposeSearch
	}
	return purposeDocument
}

// tenantOf is whose documents the request is about, or empty.
func tenantOf(scope model.AIScope, actor tenancy.Actor) model.ID {
	if scope.Tenant == "" && actor.UserID == "" && len(actor.Admin) == 1 {
		return actor.Admin[0]
	}
	return scope.Tenant
}

// most is what the request can cost at most, for the reservation.
func (c call) most(body []byte) tokens {
	t := tokens{pages: c.pages}
	if c.operation != "ocr" {
		t.in, t.out = int64(len(body)/bytesPerIn), int64(c.maxOut)
	}
	return t
}

// reserve asks whether the request may go out and at whose cost, and holds what
// it can cost. Somebody who chats waits until others are done; a job comes back.
func (s *service) reserve(ctx context.Context, c call, body []byte) (model.ID, error) {
	actor, ok := tenancy.For(ctx)
	if !ok {
		return "", errors.New("ai: a request needs an actor who pays")
	}
	_, eur, _ := s.price(c.provider, c.model, c.operation, c.most(body))
	until := time.Now().Add(busyPerson)
	for {
		var id *model.ID
		var refused *string
		err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select reservation, refused from app_ai_reserve($1::uuid, $2, $3::numeric, $4::uuid, $5, $6::uuid, $7)`,
				tenantOf(c.scope, actor), purposeOf(c.operation, actor), decimal(eur), c.answer, int((s.times.answer+holdMargin).Seconds()), c.to.account, c.to.revision).Scan(&id, &refused)
		})
		if err != nil {
			return "", fmt.Errorf("check the AI budget: %w", err)
		}
		if refused == nil {
			return *id, nil
		}
		err, known := refusals[*refused]
		switch {
		case !known:
			return "", fmt.Errorf("ai: unknown refusal %q", *refused)
		case !errors.Is(err, app.ErrAIBusy):
			s.metrics.AIRefusals.WithLabelValues(purposeOf(c.operation, actor), *refused).Inc()
			return "", err
		case actor.UserID == "":
			return "", jobs.RetryAfter(err, busyJob)
		case *refused == refusedChanged || time.Now().After(until):
			return "", err
		}
		if err := sleep(ctx, busyLook); err != nil {
			return "", err
		}
	}
}

// release gives back what was held for a request that cost nothing. If it
// fails, the reservation ends by itself.
func (s *service) release(ctx context.Context, reservation model.ID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_ai_release($1::uuid)`, reservation)
		return err
	}); err != nil {
		s.log.WarnContext(ctx, "a reservation for an AI request stays until it ends", "err", err)
	}
}

// settle books what the request has cost instead of what was held for it. Also
// when the user has closed the chat.
func (s *service) settle(ctx context.Context, c call, reservation model.ID, t tokens) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	var document model.ID
	if len(c.scope.Docs) == 1 {
		document = c.scope.Docs[0]
	}
	cost, eur, priced := s.price(c.provider, c.model, c.operation, t)
	var err error
	for range bookTries {
		err = s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select app_ai_settle($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10::numeric, $11, $12::numeric, $13)`,
				reservation, document, c.provider, c.model, c.operation,
				t.in, t.cached, t.out, t.pages, decimal(cost), currencyOf(c.provider), decimal(eur), priced)
			return err
		})
		if err == nil || sleep(ctx, bookPause) != nil {
			break
		}
	}
	return err
}

// price returns the cost in billionths of the currency of the provider and of a
// euro. A model that is not on the list does not count as free: it costs twice
// as much as the dearest one of its kind, and is marked.
func (s *service) price(provider, name, operation string, t tokens) (cost, eur int64, known bool) {
	p, known := priceOf(name)
	own, told := s.toldPrice(name)
	if told {
		p, known = price{in: perMillion(own.In), cached: perMillion(own.Cached), out: perMillion(own.Out), page: perMillion(own.Page * 1000)}, true
	}
	if !known {
		p = dearest(operation)
	}
	if provider == other && !told {
		known = false // the same model may cost something else there
	}
	cost = p.of(t)
	eur = cost
	if currencyOf(provider) != "EUR" {
		eur = int64(math.Ceil(float64(cost) * s.cfg.EURPerUSD))
	}
	return cost, eur, known
}

// perMillion turns a price for a million into billionths for one.
func perMillion(v float64) int64 { return int64(math.Round(v * 1000)) }

func dearest(operation string) (p price) {
	for _, q := range prices {
		if embeds := q.out == 0 && q.page == 0; embeds != (operation == "embed") {
			continue
		}
		p = price{in: max(p.in, 2*q.in), cached: max(p.cached, 2*q.in), out: max(p.out, 2*q.out), page: max(p.page, 2*q.page)}
	}
	return p
}

// guessed is what a request has cost at least if the provider does not say it,
// or nobody has waited for its answer.
func (c call) guessed(body []byte) tokens {
	if c.operation == "ocr" {
		return tokens{pages: max(1, c.pages)}
	}
	return tokens{in: int64(len(body)/unknownUsed) + 1}
}
