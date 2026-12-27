package ai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	sealedFor = "ai account" // the context of the sealed keys
	ownLabel  = "own"        // for the metrics, which name neither people nor their providers
	ownPause  = 10 * time.Minute
)

// Problems of an own account, as in ai_accounts.
const (
	problemKey         = "key"
	problemBudget      = "budget"
	problemModel       = "model"
	problemUnreachable = "unreachable"
	problemAnswer      = "answer"
)

// route is where a request goes: to the provider of the installation, or to one
// that a person has set up. It is chosen once for a request; app_ai_reserve and
// the guard refuse it if that is no longer right.
type route struct {
	account  model.ID // empty: the installation
	provider string
	url, key string
	scanKey  string // for Mistral; empty: scans are read here
	client   *http.Client
	chat     string // names of the models
	extract  string
	sort     string            // for quick questions; empty: extract
	embed    string            // empty: none that fits
	efforts  map[string]string // by use; empty: the provider is not told
	problem  string            // that was noted last
	revision int64             // of the account; a request for an older one does not go out
	foreign  bool              // knows nothing that is special to Hetzner
	traits
}

// traits is what differs between providers. A test finds it out.
type traits struct {
	Completion bool `json:"completion,omitempty"` // wants max_completion_tokens
	Plain      bool `json:"plain,omitempty"`      // cannot follow a schema by itself
}

type secrets struct {
	Key     string `json:"key"`
	ScanKey string `json:"scanKey,omitempty"`
}

// routeTo decides who answers. A tenant or person with an own account never
// gets the provider of the installation, whatever is wrong with the account.
func (s *service) routeTo(ctx context.Context, scope model.AIScope, operation string) (route, error) {
	if err := checkScope(scope); err != nil {
		return route{}, err
	}
	actor, ok := tenancy.For(ctx)
	if !ok {
		return route{}, errors.New("ai: a request needs an actor who pays")
	}
	var a struct {
		own                           bool
		account, kind, url            *string
		sealed, traits                []byte
		scans                         *bool
		chat, extract, embed, problem *string
		revision                      *int64
		rests                         bool
	}
	if err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select own, account::text, kind, base_url, secret, has_scan_key, model_chat, model_extract, model_embed, traits, problem, revision, rests
			from app_ai_route($1::uuid, $2)`, tenantOf(scope, actor), purposeOf(operation, actor)).
			Scan(&a.own, &a.account, &a.kind, &a.url, &a.sealed, &a.scans, &a.chat, &a.extract, &a.embed, &a.traits, &a.problem, &a.revision, &a.rests)
	}); err != nil {
		return route{}, fmt.Errorf("find the AI provider: %w", err)
	}
	if !a.own {
		return s.installation()
	}
	if a.account == nil {
		return route{}, app.ErrAIOwnStopped
	}
	to := s.ownRoute(*a.kind, *a.url, *a.chat, *a.extract, *a.embed)
	to.account, to.revision = model.ID(*a.account), *a.revision
	if a.problem != nil {
		to.problem = *a.problem
	}
	if err := json.Unmarshal(a.traits, &to.traits); err != nil {
		return route{}, fmt.Errorf("traits of an AI account: %w", err)
	}
	// Text recognition goes to somebody else. A person may try at any time.
	if a.rests && operation != "ocr" && purposeOf(operation, actor) == purposeDocument {
		f := &failure{reason: "the own account did not answer a moment ago", why: whyOutage, kind: app.ErrAIOwnFailed}
		return route{}, jobs.RetryAfter(fmt.Errorf("%s: %w", ownLabel, f), ownPause)
	}
	keys, err := s.open(a.sealed)
	if err != nil { // sealed with another AKTENFUCHS_SECRET_KEY
		f := &failure{reason: "the key of an own account cannot be read", why: whyKey, kind: app.ErrAIOwnFailed}
		s.noteOwn(ctx, call{to: to, scope: scope, operation: operation}, f)
		return route{}, jobs.RetryAfter(fmt.Errorf("%s: %w", ownLabel, f), ownPause)
	}
	to.key, to.scanKey = keys.Key, keys.ScanKey
	return to, nil
}

// installation is the provider that the operator has set up.
func (s *service) installation() (route, error) {
	to := route{provider: hetzner, url: s.cfg.HetznerURL, key: s.cfg.HetznerAPIKey, client: s.http,
		chat: s.cfg.ModelChat, extract: s.cfg.ModelExtract, sort: s.cfg.ModelSort, embed: s.cfg.ModelEmbed,
		efforts: map[string]string{model.UseChat: s.cfg.EffortChat, model.UseExtract: s.cfg.EffortExtract, model.UseSort: s.cfg.EffortSort}}
	if s.cfg.OCRProvider == config.OCRMistral {
		to.scanKey = s.cfg.MistralAPIKey
	}
	if to.key == "" {
		return to, app.ErrUnavailable
	}
	return to, nil
}

// ownRoute has everything but the keys and what a test has found out.
func (s *service) ownRoute(kind, url, chat, extract, embed string) route {
	if kind == hetzner {
		to, _ := s.installation() // only the address and the models of it
		to.key, to.scanKey = "", ""
		return to
	}
	return route{provider: other, url: strings.TrimRight(url, "/"), client: s.own, foreign: true,
		chat: chat, extract: extract, embed: embed}
}

func (s *service) open(sealed []byte) (k secrets, err error) {
	plain, err := s.cfg.Open(sealedFor, sealed)
	if err != nil {
		return k, err
	}
	return k, json.Unmarshal(plain, &k)
}

func (s *service) seal(k secrets) ([]byte, error) {
	plain, err := json.Marshal(k)
	if err != nil {
		return nil, err
	}
	return s.cfg.Seal(sealedFor, plain)
}

// name returns the model for a use.
func (r route) name(use string) string {
	switch use {
	case model.UseExtract:
		return r.extract
	case model.UseSort:
		return cmp.Or(r.sort, r.extract)
	}
	return r.chat
}

// room returns how long an answer may be, if it may have n tokens without
// thinking, which counts as well.
func (r route) room(use string, n int) int {
	if e := r.efforts[use]; e == "" || e == "low" || e == "none" && !strings.Contains(strings.ToLower(r.name(use)), "glm") {
		return n
	}
	return 4 * n
}

// fit writes a request in the way the provider wants it.
func (r route) fit(req *wireRequest) {
	if !r.foreign {
		return
	}
	req.Effort, req.Temperature = "", nil // some models refuse them
	if r.Completion {
		req.MaxTokens, req.MaxCompletion = 0, req.MaxTokens
	}
}

// explain puts the schema into the last message for models that cannot follow it
// by themselves. The answer is checked all the same.
func (r route) explain(req *wireRequest, schema json.RawMessage) {
	if !r.Plain {
		return
	}
	req.ResponseFormat = nil
	last := &req.Messages[len(req.Messages)-1]
	last.Content += "\n\nAnswer only with JSON, without any other text, that follows this JSON schema:\n" + string(schema)
}

// patience is how long to wait before the next request to an own account that
// does not work. Its owner has to do something, so waiting uses up no attempt,
// and the document goes on by itself afterwards.
func (r route) patience(f *failure) time.Duration {
	if p := problemOf(f); r.account == "" || p == "" || p == problemAnswer {
		return 0
	}
	return ownPause
}

func problemOf(f *failure) string {
	switch f.why {
	case whyKey:
		return problemKey
	case whyBudget:
		return problemBudget
	case whyMissing:
		return problemModel
	case whyConnection, whyOutage, whyTimeout:
		return problemUnreachable
	case whyAnswer:
		return problemAnswer
	}
	return ""
}

// labels are what the metrics and the log may say about a call.
func (c call) labels() (provider, name string) {
	if c.to.account != "" {
		return ownLabel, ownLabel
	}
	return c.provider, c.model
}

// limit is what requests are counted by. The providers count all of one key
// together, whatever the model. What somebody else's provider does is not known.
func (c call) limit() string {
	if c.to.account == "" {
		return c.provider
	}
	return c.bucket()
}

// bucket keeps the limits of each key apart: what the provider of one person
// refuses must not stop others, nor that person after a change.
func (c call) bucket() string {
	if c.to.account == "" {
		return c.model
	}
	return fmt.Sprint(c.to.account, " ", c.to.revision, " ", c.provider, " ", c.model)
}

// noteOwn remembers what is wrong with an own account, so that its owner sees
// it, and forgets it when it works again.
func (s *service) noteOwn(ctx context.Context, c call, f *failure) {
	problem := ""
	if f != nil {
		if problem = problemOf(f); problem == "" {
			return
		}
	}
	rests := problem == problemUnreachable && c.operation != "ocr"
	if c.to.account == "" || problem == c.to.problem && !rests {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	actor, _ := tenancy.For(ctx)
	if err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_ai_note($1::uuid, $2, $3::uuid, $4, nullif($5, ''), $6)`,
			tenantOf(c.scope, actor), purposeOf(c.operation, actor), c.to.account, c.to.revision, problem, rests)
		return err
	}); err != nil {
		s.log.WarnContext(ctx, "the state of an own AI account is not stored", "err", err)
	}
}
