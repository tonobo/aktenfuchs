package modules_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
)

var aTime = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?`)

const walkAPI = "/api/v1"

// A change is a route that writes, with what makes it work for Anna, who owns
// everything. ID stands for each id in turn, OWN for the tenant of who asks, ME
// for the person.
type change struct {
	bodies []string
	// by are those who may do it too, with what is shared with or offered to them.
	by string
	// last: it takes away from by what the other routes need.
	last bool
	// setup makes the thing that the route needs, before somebody may do it.
	setup func(*walker)
	// refused says why it does not work even for Anna here.
	refused string
}

const (
	noService = "needs a service outside"
	noInput   = "touches only who asks, or is not for Anna"
	noSetup   = "needs more than the fixtures have"
)

// changes has every route that writes and needs a session, except those of the
// administration, which TestWalkChangesAsOthers knows by their path. A route
// without an entry fails the test: what may a stranger, a reader or somebody who
// is only invited do with it?
var changes = map[string]change{
	"POST /me/restored":                   {refused: noInput},
	"PATCH /me":                           {bodies: []string{`{"locale": "de"}`}},
	"POST /jobs/{id}/retry":               {},
	"POST /pdf-passwords":                 {bodies: []string{`{"tenantId": "ID", "label": "x", "password": "x"}`}},
	"DELETE /pdf-passwords/{id}":          {},
	"POST /me/ai/own/models":              {refused: noService},
	"POST /me/ai/own/test":                {refused: noService},
	"PUT /me/ai/own":                      {refused: noService},
	"PATCH /me/ai/own":                    {bodies: []string{`{"cap": 5}`}, refused: noSetup},
	"DELETE /me/ai/own":                   {refused: noInput},
	"PATCH /me/ai/tenants/{id}":           {bodies: []string{`{"goes": "installation"}`, `{"goes": "mine"}`, `{"others": true}`}},
	"POST /tenants":                       {bodies: []string{`{"kind": "business", "name": "Neu", "color": "#5f6b66", "adminUserIds": ["ID"]}`}, refused: noInput},
	"PATCH /tenants/{id}":                 {bodies: []string{`{"name": "gekapert"}`, `{"aiPolicyDefault": "none", "aiExisting": true}`}},
	"DELETE /tenants/{id}":                {},
	"POST /tenants/{id}/members":          {bodies: []string{`{"userId": "OTHER", "role": "admin"}`}},
	"PATCH /tenants/{id}/members/{user}":  {bodies: []string{`{"role": "admin"}`}},
	"DELETE /tenants/{id}/members/{user}": {},
	"POST /invitations/{id}/accept":       {by: "invited", last: true, refused: noInput, setup: func(w *walker) { w.Member(w.ids["firm"], w.people["invited"].ID, "editor", "pending") }},
	"POST /invitations/{id}/decline":      {by: "invited", last: true, refused: noInput, setup: func(w *walker) { w.Member(w.ids["firm"], w.people["invited"].ID, "editor", "pending") }},
	"POST /tags":                          {bodies: []string{`{"tenantId": "ID", "name": "neu"}`}},
	"PATCH /tags/{id}":                    {bodies: []string{`{"name": "gekapert"}`, `{"parentId": "ID"}`}},
	"DELETE /tags/{id}":                   {},
	"POST /tags/{id}/merge":               {bodies: []string{`{"intoId": "TAG", "share": true}`}},
	"POST /correspondents":                {bodies: []string{`{"tenantId": "ID", "name": "neu"}`}},
	"PATCH /correspondents/{id}":          {bodies: []string{`{"name": "gekapert"}`}},
	"DELETE /correspondents/{id}":         {},
	"POST /correspondents/{id}/merge":     {bodies: []string{`{"intoId": "CORR"}`}},
	"POST /categories":                    {bodies: []string{`{"tenantId": "ID", "name": "neu", "color": "#5f6b66"}`}},
	"PATCH /categories/{id}":              {bodies: []string{`{"name": "gekapert"}`}},
	"DELETE /categories/{id}":             {},
	"POST /categories/{id}/merge":         {bodies: []string{`{"intoId": "CAT"}`}},
	"POST /shares":                        {bodies: []string{`{"subject": "document", "subjectId": "ID", "targetTenantId": "OWN", "permission": "edit"}`, `{"subject": "tag", "subjectId": "ID", "targetTenantId": "OWN", "permission": "read"}`, `{"subject": "channel", "subjectId": "ID", "targetTenantId": "OWN", "permission": "read"}`}},
	"PATCH /shares/{id}":                  {bodies: []string{`{"permission": "edit"}`}},
	"DELETE /shares/{id}":                 {by: "reader", last: true},
	"POST /documents/bulk":                {bodies: []string{`{"ids": ["ID"], "action": "trash"}`, `{"ids": ["ID"], "action": "share", "tenantId": "OWN", "permission": "edit"}`, `{"ids": ["ID"], "action": "move", "tenantId": "OWN"}`, `{"ids": ["ID"], "action": "reprocess"}`, `{"ids": ["ID"], "action": "file"}`, `{"ids": ["ID"], "action": "addTags", "tagIds": ["TAG"]}`, `{"ids": ["ID"], "action": "aiPolicy", "aiPolicy": "none"}`, `{"ids": ["ID"], "action": "deletePermanently"}`}},
	"PATCH /documents/{id}":               {bodies: []string{`{"title": "gekapert"}`, `{"aiPolicy": "none"}`, `{"categoryId": null}`, `{"tagIds": ["ID"]}`}, by: "editor"},
	"DELETE /documents/{id}":              {},
	"POST /documents/{id}/file":           {},
	"POST /documents/{id}/unfile":         {},
	"POST /documents/{id}/restore": {setup: func(w *walker) {
		w.Exec(`update documents set trashed_from = status, status = 'trashed', trashed_at = now() where id = $1`, w.ids["secret"])
	}},
	"POST /stacks/{id}/join":              {refused: noSetup},
	"POST /stacks/{id}/undo":              {refused: noSetup},
	"POST /stacks/{id}/refuse":            {},
	"POST /duplicates/{id}/merge":         {bodies: []string{`{"main": "TWICE"}`}, setup: askAboutTwice},
	"POST /duplicates/{id}/refuse":        {setup: askAboutTwice},
	"POST /documents/{id}/separate":       {refused: noSetup},
	"POST /documents/{id}/apart":          {refused: noSetup},
	"POST /documents/{id}/move":           {bodies: []string{`{"tenantId": "OWN"}`, `{"tenantId": "FIRM", "withMail": true}`}},
	"PUT /documents/{id}/facts":           {bodies: []string{`{"facts": [{"key": "gross", "type": "money", "value": "1.00", "currency": "EUR"}]}`}, by: "editor"},
	"POST /documents/{id}/links":          {bodies: []string{`{"kind": "url", "url": "https://example.org/x", "title": "gekapert"}`, `{"kind": "document", "targetId": "ID"}`}},
	"DELETE /documents/{id}/links/{link}": {},
	"POST /documents/{id}/handover":       {bodies: []string{`{"tenantId": "OWN"}`, `{"tenantId": "BEN"}`}},
	"POST /handovers/{id}/accept": {by: "offered", last: true, refused: noInput, setup: func(w *walker) {
		w.Exec(`delete from handovers where document_id = $1`, w.ids["offer"])
		w.Exec(`insert into handovers (id, document_id, title, from_tenant, to_tenant) values ($1, $2, 'Angebot', $3, $4)`, w.ids["hand"], w.ids["offer"], w.ids["annaTenant"], w.people["offered"].Tenant)
	}},
	"POST /handovers/{id}/decline": {by: "offered", last: true, refused: noInput, setup: func(w *walker) {
		w.Exec(`delete from handovers where document_id = $1`, w.ids["offer"])
		w.Exec(`insert into handovers (id, document_id, title, from_tenant, to_tenant) values ($1, $2, 'Angebot', $3, $4)`, w.ids["hand"], w.ids["offer"], w.ids["annaTenant"], w.people["offered"].Tenant)
	}},
	"DELETE /handovers/{id}":                              {},
	"POST /deadlines":                                     {bodies: []string{`{"documentId": "ID", "date": "2027-01-31", "note": "gekapert"}`}, by: "editor"},
	"PATCH /deadlines/{id}":                               {bodies: []string{`{"done": true}`}},
	"DELETE /deadlines/{id}":                              {},
	"POST /calendar-token":                                {refused: noInput},
	"POST /calendar-token/enable":                         {refused: noInput},
	"POST /push/subscriptions":                            {refused: noInput},
	"DELETE /push/subscriptions":                          {refused: noInput},
	"POST /webhooks":                                      {bodies: []string{`{"tenantId": "ID", "url": "https://example.org/hook"}`}},
	"POST /webhooks/{id}/enable":                          {setup: func(w *walker) { w.Exec(`update webhooks set enabled = false`) }},
	"DELETE /webhooks/{id}":                               {},
	"PUT /integrations/firefly":                           {bodies: []string{`?tenant=ID {"enabled": false}`}},
	"POST /integrations/firefly/suggestions/{id}/accept":  {refused: noService},
	"POST /integrations/firefly/suggestions/{id}/dismiss": {},
	"POST /tips/{key}/dismiss":                            {refused: noInput},
	"POST /documents":                                     {refused: "takes a form, see internal/ingest"},
	"POST /documents/{id}/reprocess":                      {},
	"POST /documents/{id}/unlock":                         {bodies: []string{`{"password": "x"}`}, refused: noSetup},
	"POST /documents/{id}/pages":                          {bodies: []string{`{"ops": [{"page": 1, "rotate": 90}]}`}, refused: noSetup},
	"POST /documents/{id}/split":                          {bodies: []string{`{"ranges": [[1, 1]]}`}, refused: noSetup},
	"POST /documents/merge":                               {bodies: []string{`{"ids": ["ID", "SHARED"]}`}, refused: noSetup},
	"POST /chats":                                         {bodies: []string{`{"title": "x", "documentId": "ID", "tenantScope": "ID"}`, `{"title": "x", "documentId": "ID"}`, `{"title": "x"}`}},
	"PATCH /chats/{id}":                                   {bodies: []string{`{"title": "gekapert"}`}},
	"DELETE /chats/{id}":                                  {},
	"POST /chats/{id}/messages":                           {bodies: []string{`{"content": "Was steht da?"}`}, refused: noService},
	"POST /chats/{id}/regenerate":                         {refused: noService},
	"POST /chats/{id}/actions/{actionId}/undo":            {refused: noSetup},
	"POST /chats/{id}/actions/{actionId}":                 {bodies: []string{`{"confirm": true}`}, refused: noSetup},
	"DELETE /connected-apps/{id}":                         {},
	"POST /oauth/consent":                                 {refused: noSetup},
	"POST /api-tokens":                                    {bodies: []string{`{"name": "x"}`}},
	"POST /api-tokens/{id}/enable":                        {},
	"DELETE /api-tokens/{id}":                             {},
	"POST /channels":                                      {bodies: []string{`{"tenantId": "ID", "kind": "imap", "name": "gekapert", "config": {}}`}, refused: noService},
	"PATCH /channels/{id}":                                {bodies: []string{`{"name": "gekapert"}`, `{"aiPolicy": "none", "aiExisting": true}`}},
	"DELETE /channels/{id}":                               {},
	"POST /channels/{id}/test":                            {refused: noService},
	"POST /channels/{id}/scan":                            {bodies: []string{`{}`}, refused: noService},
	"POST /channels/{id}/mails/decide":                    {bodies: []string{`{"keys": ["k"], "decision": "take"}`}},
	"POST /channels/{id}/mails/rule":                      {bodies: []string{`{"sender": "geheim@example.org", "action": "never"}`}},
	"POST /channels/{id}/mails/judge":                     {bodies: []string{`{"on": true, "senders": true}`}},
	"POST /channels/{id}/mails/take":                      {bodies: []string{`{}`}},
	"POST /channels/{id}/mails/undo":                      {bodies: []string{`{"batch": "ID"}`}, refused: noSetup},
	"POST /channels/{id}/folders":                         {bodies: []string{`{"name": "x"}`}, refused: noService},
	"POST /mailboxes/find":                                {bodies: []string{`{"address": "x"}`}, refused: noService},
	"POST /mailboxes/login":                               {bodies: []string{`{}`}, refused: noService},
	"POST /mailboxes/sign-in":                             {bodies: []string{`{"channelId": "ID"}`}, refused: noService},
	"POST /mailboxes/server":                              {bodies: []string{`{}`}, refused: noService},
	"POST /mailboxes/{id}/channels":                       {bodies: []string{`{"accounts": [{"id": "x", "tenantId": "ID"}]}`}, refused: noService},
	"POST /mailboxes/{id}/folders":                        {bodies: []string{`{"name": "x"}`}, refused: noService},
	"POST /mailboxes/{id}/preview":                        {bodies: []string{`{}`}, refused: noService},
	"POST /exports":                                       {bodies: []string{`{"tenantId": "ID", "format": "zip"}`}},
}

// blind are the routes that read and do not show Anna the word, so that the
// walk proves nothing about them. A new route needs fixtures, or a reason here.
var blind = map[string]string{
	"GET /stats/filing":                 "numbers without a word to look for, see internal/stats",
	"GET /stats/fips":                   "numbers without a word to look for, see internal/stats",
	"GET /channels/{id}/mails/look":     "asks the mail server, see internal/channels",
	"GET /channels/{id}/mails/look/{n}": "asks the mail server, see internal/channels",
	"GET /channels/{id}/mails/summary":  "numbers without a word to look for, see internal/channels",
	"GET /push/subscriptions":           "only the devices of who asks",
	"GET /calendar-token":               "only the address of who asks",
	"GET /oauth/request":                "only what an app sends along",
	"GET /mailboxes":                    "the same for everybody",
	"GET /mailboxes/guide":              "the same for everybody",
	"GET /channels/guide":               "the same for everybody",
	"GET /mailboxes/{id}":               "asks the mailbox, see internal/channels",
	"GET /mailboxes/{id}/accounts":      "asks the mailbox, see internal/channels",
	"GET /mailboxes/{id}/folders":       "asks the mailbox, see internal/channels",
	"GET /channels/{id}/folders":        "asks the mailbox, see internal/channels",
}

type walker struct {
	*apptest.Server
	ids    map[string]model.ID
	people map[string]dbtest.Person
	// knows are the ids that a person may see something of.
	knows map[string][]string
	link  model.ID
	// twins stand for a person on one route of asksOutside each, because its low
	// limit counts per person.
	twins map[string]dbtest.Person
	// twice are two documents that are proposed as duplicates.
	twice []model.ID
}

// askAboutTwice puts the question again, whatever other routes have done to the two.
func askAboutTwice(w *walker) {
	w.Exec(`update documents set status = 'filed', filed_at = now(), trashed_at = null, trashed_from = null, part_of = null, part_no = null, part_from = null, ai_policy = 'standard' where id = any ($1::uuid[])`, w.twice)
	w.Exec(`delete from handovers where document_id = any ($1::uuid[])`, w.twice)
	w.Exec(`delete from jobs where document_id = any ($1::uuid[])`, w.twice)
	w.Exec(`insert into duplicate_proposals (id, tenant_id, documents) select $1, tenant_id, $2 from documents where id = $3 on conflict do nothing`, w.ids["duplicate"], w.twice, w.twice[0])
}

// Four who have no right to more than one thing each, and Dora, who left.
var outsiders = []string{"offered", "reader", "editor", "invited", "former"}

// startWalk fills the archive of Anna. What nobody else may see says GEHEIM.
func startWalk(t *testing.T) *walker {
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}, Requests: 1_000_000})
	e := s.Env
	anna, ben, cleo, frida, emil, dora := e.User("Anna"), e.User("Ben"), e.User("Cleo"), e.User("Frida"), e.User("Emil"), e.User("Dora")
	firm := e.Tenant("business", "Firma")
	group := e.Tenant("virtual", "GEHEIM-Gruppe")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(group, anna.ID, "admin", "active")
	e.Member(firm, emil.ID, "editor", "pending")
	e.Member(firm, dora.ID, "admin", "active")
	e.Exec(`delete from memberships where tenant_id = $1 and user_id = $2`, firm, dora.ID)

	a, u := anna.Tenant, anna.ID
	secret := e.Document(a, "GEHEIM-Titel")
	firmdoc := e.Document(firm, "GEHEIM-Firmendokument")
	shared := e.Document(a, "Geteilt")
	offer := e.Document(a, "Angebot")
	tag, open := e.Tag(a, "GEHEIM-tag"), e.Tag(a, "offen")
	sug := e.Tag(a, "GEHEIM-vorschlag")
	msg, chat, export, hook, pw, job, hand := model.NewID(), model.NewID(), model.NewID(), model.NewID(), model.NewID(), model.NewID(), model.NewID()
	openFile, secretFile := []byte("offener Inhalt der geteilten Datei"), []byte("GEHEIM-dateiinhalt")
	sum := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	sha, shaSecret := sum(openFile), sum(secretFile)
	for _, x := range []struct {
		sql  string
		args []any
	}{
		{`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3), ($1, $4, $5)`, []any{a, secret, tag, shared, open}},
		{`insert into document_tags (tenant_id, document_id, tag_id, state, source) values ($1, $2, $3, 'suggested', 'ai')`, []any{a, shared, sug}},
		{`insert into categories (tenant_id, name) values ($1, 'GEHEIM-Kategorie')`, []any{a}},
		{`update documents set correspondent_name = 'GEHEIM-Korrespondent', category_id = (select id from categories where tenant_id = $2 and name like 'GEHEIM%') where id = $1`, []any{secret, a}},
		{`update documents set correspondent_name = 'Stadtwerke', source_kind = 'mail',
			source = '{"from": "GEHEIM-from@example.org", "subject": "GEHEIM-subject", "messageId": "GEHEIM-mid"}', mime = 'application/pdf', page_count = 1 where id = $1`, []any{shared}},
		{`insert into blobs (tenant_id, sha256, size) values ($1, $2, $3), ($1, $4, $5)`, []any{a, sha, len(openFile), shaSecret, len(secretFile)}},
		{`insert into blob_chunks values ($1, $2, 0, $3), ($1, $4, 0, $5)`, []any{a, sha, openFile, shaSecret, secretFile}},
		{`insert into document_files (tenant_id, document_id, role, sha256, mime, size, filename) values ($1, $2, 'original', $3, 'text/plain', $4, 'x.txt')`, []any{a, shared, sha, len(openFile)}},
		{`insert into document_files (tenant_id, document_id, role, sha256, mime, size, filename) values ($1, $2, 'original', $3, 'text/plain', $4, 'y.txt'),
			($1, $2, 'thumbnail', $3, 'text/plain', $4, ''), ($1, $2, 'archive', $3, 'text/plain', $4, ''), ($1, $2, 'rendered', $3, 'text/plain', $4, '')`, []any{a, secret, shaSecret, len(secretFile)}},
		{`insert into document_origins (document_id, source_kind, source) values ($1, 'mail', '{"subject": "GEHEIM-origin"}')`, []any{shared}},
		{`insert into document_suggestions (document_id, kind, target_tenant, reason) values ($1, 'share', $2, 'GEHEIM-grund')`, []any{shared, firm}},
		{`insert into document_ingest (document_id, auto, left_out) values ($1, '{"fields": {"title": {"value": "GEHEIM-auto"}}}', '[{"name": "GEHEIM-leftout", "reason": "x"}]')`, []any{shared}},
		{`insert into pages (document_id, n, text, source) values ($1, 1, 'Strom 89,90 EUR', 'pdf_text'), ($1, 2, 'GEHEIM-mailtext liebe Gruesse', 'mail')`, []any{shared}},
		{`insert into pages (document_id, n, text, source) values ($1, 1, 'GEHEIM-seitentext', 'pdf_text')`, []any{secret}},
		{`insert into chunks (tenant_id, document_id, idx, page_from, page_to, text, owner_only) values ($1, $2, 0, 1, 1, 'Strom 89,90 EUR', false),
			($1, $2, 1, 2, 2, 'GEHEIM-mailtext liebe Gruesse', true), ($1, $3, 0, 1, 1, 'GEHEIM-seitentext', false)`, []any{a, shared, secret}},
		{`insert into facts (document_id, key, type, value, currency, source) values ($1, 'gross', 'money', '89.90', 'EUR', 'ai'), ($2, 'reference', 'text', 'GEHEIM-fakt', null, 'ai')`, []any{shared, secret}},
		{`insert into links (document_id, kind, url, title) values ($1, 'url', 'https://example.org', 'offen-link')`, []any{shared}},
		{`insert into links (document_id, kind, target_id, title) values ($1, 'mail', 'x', 'GEHEIM-maillink')`, []any{shared}},
		{`insert into links (document_id, kind, target_document_id, title) values ($1, 'document', $2, 'GEHEIM-doclink')`, []any{shared, secret}},
		{`insert into links (document_id, kind, target_document_id, title) values ($2, 'document', $1, 'GEHEIM-backlink')`, []any{shared, secret}},
		{`insert into shares (owner_tenant, document_id, target_tenant, permission) values ($1, $2, $3, 'read'), ($1, $2, $4, 'edit')`, []any{a, shared, cleo.Tenant, frida.Tenant}},
		{`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, []any{a, tag, firm}},
		{`insert into handovers (id, document_id, title, from_tenant, to_tenant) values ($4, $1, 'Angebot', $2, $3)`, []any{offer, a, ben.Tenant, hand}},
		{`insert into jobs (id, kind, tenant_id, document_id, state, last_error, payload) values ($3, 'process', $1, $2, 'dead', 'GEHEIM-jobfehler', '{"x": "GEHEIM-payload"}')`, []any{a, shared, job}},
		{`insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail) values ($1, $2, $3, 'Anna', 'updated', '{"title": "GEHEIM-audit"}')`, []any{a, shared, u}},
		{`insert into chats (id, user_id, title, document_id, about_document) values ($1, $2, 'GEHEIM-chat', $3, true)`, []any{chat, u, shared}},
		{`insert into chat_messages (id, chat_id, role, content) values ($1, $2, 'assistant', 'GEHEIM-antwort')`, []any{msg, chat}},
		{`insert into deadlines (tenant_id, document_id, kind, derived, date) values ($1, $2, 'due', true, current_date + 3)`, []any{a, shared}},
		{`insert into deadlines (tenant_id, document_id, kind, derived, date, note) values ($1, $2, 'reminder', false, current_date + 3, 'GEHEIM-notiz')`, []any{a, shared}},
		{`insert into deadlines (tenant_id, document_id, kind, derived, date, note) values ($1, $2, 'reminder', false, current_date + 3, 'GEHEIM-notiz2')`, []any{a, secret}},
		{`insert into pdf_passwords (id, tenant_id, label, secret) values ($2, $1, 'GEHEIM-pw', '\x00')`, []any{a, pw}},
		{`insert into webhooks (id, tenant_id, url, secret, created_by) values ($2, $1, 'https://geheim-hook.example.org', '\x00', $3)`, []any{a, hook, u}},
		{`insert into integrations (tenant_id, kind, config, created_by) values ($1, 'firefly', '{"enabled": true, "baseUrl": "https://geheim-firefly.example.org"}', $2)`, []any{a, u}},
		{`insert into firefly_suggestions (tenant_id, document_id, transaction_id, title, amount, currency, date, confidence) values ($1, $2, '1', 'GEHEIM-buchung', 1, 'EUR', current_date, 0.5)`, []any{a, shared}},
		{`insert into api_tokens (user_id, name, token_hash) values ($1, 'GEHEIM-token', 'h')`, []any{u}},
		{`insert into exports (id, tenant_id, format, state, finished_at) values ($1, $2, 'tar', 'done', now())`, []any{export, a}},
		{`insert into export_volumes (tenant_id, export_id, n, filename, size, sha256) values ($1, $2, 1, 'GEHEIM.tar', $4, $3)`, []any{a, export, shaSecret, len(secretFile)}},
		{`insert into ai_usage (tenant_id, document_id, provider, model, operation, cost_eur, payer_id) values ($1, $2, 'p', 'GEHEIM-modell', 'extract', 7.77, $3)`, []any{a, shared, u}},
		{`update channels set name = 'GEHEIM-Kanal', last_error = 'GEHEIM-kanalfehler' where tenant_id = $1`, []any{a}},
		{`insert into channels (tenant_id, kind, name, address) values ($1, 'smtp', 'GEHEIM-Drucker', 'geheim-adresse@scan.example.org')`, []any{firm}},
		{`insert into mailbox_logins (user_id, kind, config, secret, expires_at) values ($1, 'imap', '{"host": "geheim-imap.example.org"}', '\x00', now() + interval '1 hour')`, []any{u}},
		{`insert into oauth_grants (user_id, client_id, app_name, app_host, resource, redirect_uri, code_hash, code_challenge, code_expires_at, connected_at)
			values ($1, 'c', 'GEHEIM-app', 'app.example.org', 'r', 'https://app.example.org', 'h', 'x', now(), now())`, []any{u}},
		{`insert into dismissed_tips (user_id, key) values ($1, 'GEHEIM-tip')`, []any{u}},
		{`insert into ingest_mails (tenant_id, mail_key, document_id) values ($1, $3, $2)`, []any{a, shared, sha}},
	} {
		e.Exec(x.sql, x.args...)
	}
	channel := dbtest.Get[model.ID](e, `select id from channels where tenant_id = $1 and kind = 'upload'`, a)
	firmChannel := dbtest.Get[model.ID](e, `select id from channels where tenant_id = $1 and kind = 'smtp'`, firm)
	share := dbtest.Get[model.ID](e, `select id from shares where target_tenant = $1`, cleo.Tenant)
	mailbox := dbtest.Get[model.ID](e, `select id from mailbox_logins limit 1`)
	cat := dbtest.Get[model.ID](e, `select id from categories where tenant_id = $1 and name like 'GEHEIM%'`, a)
	corr := dbtest.Get[model.ID](e, `select id from correspondents where tenant_id = $1 and name like 'GEHEIM%'`, a)

	ids := map[string]model.ID{"secret": secret, "firmdoc": firmdoc, "shared": shared, "offer": offer, "tag": tag, "sug": sug, "chat": chat, "export": export,
		"hook": hook, "pw": pw, "job": job, "hand": hand, "channel": channel, "firmChannel": firmChannel, "share": share, "mailbox": mailbox,
		"cat": cat, "corr": corr, "annaTenant": a, "firm": firm, "group": group, "annaUser": u, "msg": msg}
	ids["random"], ids["corr2"], ids["cat2"] = model.NewID(), model.NewID(), model.NewID()
	e.Exec(`insert into correspondents (id, tenant_id, name) values ($1, $2, 'GEHEIM-Zweiter')`, ids["corr2"], a)
	e.Exec(`insert into categories (id, tenant_id, name) values ($1, $2, 'GEHEIM-Zweite')`, ids["cat2"], a)
	e.Exec(`insert into handovers (document_id, title, from_tenant, to_tenant) values ($1, 'GEHEIM-Firmendokument', $2, $3)`, firmdoc, firm, a)
	e.Exec(`update documents set doc_date = $2 where tenant_id = any ($1::uuid[])`, []model.ID{a, firm}, time.Now().Format(time.DateOnly))
	list := model.NewID()
	e.Exec(`insert into channels (id, tenant_id, kind, name, config, connected_by) values ($1, $2, 'imap', 'GEHEIM-Liste', '{"choose": true, "host": "geheim-imap.example.org"}', $3)`, list, a, u)
	e.Exec(`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sender, subject, sent_at, sign) values ($1, $2, 'k', 1, 'geheim@example.org', 'GEHEIM-betreff', now(), 'likely')`, a, list)
	ids["list"] = list
	ids["stack"] = dbtest.Get[model.ID](e, `insert into stack_proposals (tenant_id, documents) values ($1, $2) returning id`, a, []model.ID{secret, shared})
	twice := []model.ID{e.Document(a, "GEHEIM-doppelt"), e.Document(a, "GEHEIM-doppelt")}
	slices.Sort(twice)
	e.Exec(`insert into pages (document_id, n, text, source) select x, 1, $2, 'pdf_text' from unnest($1::uuid[]) x`, twice,
		"GEHEIM-Rechnung R-2026-0815 vom 01.03.2026: Lieferung von Birnen, Quitten, Mispeln und Schlehen aus dem Garten hinter der Scheune, zusammen 12,50 EUR")
	ids["duplicate"], ids["twice"] = dbtest.Get[model.ID](e, `insert into duplicate_proposals (tenant_id, documents) values ($1, $2) returning id`, a, twice), twice[0]
	ids["fire"] = dbtest.Get[model.ID](e, `select id from firefly_suggestions limit 1`)
	ids["deadline"] = dbtest.Get[model.ID](e, `select id from deadlines where note = 'GEHEIM-notiz2'`)
	ids["reminder"] = dbtest.Get[model.ID](e, `select id from deadlines where note = 'GEHEIM-notiz'`)
	ids["token"] = dbtest.Get[model.ID](e, `select id from api_tokens limit 1`)
	ids["app"] = dbtest.Get[model.ID](e, `select id from oauth_grants limit 1`)
	for k, id := range ids {
		if id == "" {
			t.Fatal("no id for " + k)
		}
	}
	w := &walker{Server: s, twins: map[string]dbtest.Person{}, ids: ids, twice: twice, link: dbtest.Get[model.ID](e, `select id from links where title = 'offen-link'`),
		people: map[string]dbtest.Person{"Anna": anna, "offered": ben, "reader": cleo, "editor": frida, "invited": emil, "former": dora},
		knows:  map[string][]string{"offered": {"offer", "hand"}, "reader": {"shared", "share"}, "editor": {"shared", "reminder"}, "invited": {"firm"}},
	}
	for _, r := range s.App.Routes() {
		method, path, _ := strings.Cut(strings.Replace(r.Pattern, walkAPI, "", 1), " ")
		if r.Public || !asksOutside(path) {
			continue
		}
		for _, who := range outsiders {
			twin := e.User(fmt.Sprintf("Zwilling%d", len(w.twins)))
			if who == "invited" {
				e.Member(firm, twin.ID, "editor", "pending")
			}
			w.twins[who+method+path] = twin
		}
	}
	return w
}

type answer struct {
	key    string
	path   string
	status int
	body   string
}

// ask puts every id in every place of the route, for one person.
func (w *walker) ask(t *testing.T, who, method, path, query, body string) (out []answer) {
	person := w.people[who]
	if twin, ok := w.twins[who+method+path]; ok {
		person = twin
	}
	c := w.As(person)
	keys := []string{"random"}
	if strings.Contains(path+body, "{id}") || strings.Contains(body, `ID"`) || strings.Contains(body, "=ID") {
		// First what a route with a limit of its own has to be asked.
		keys = append(keys, "mailbox", "list", "channel", "firmChannel", "annaTenant", "firm", "group")
		for _, key := range slices.Sorted(maps.Keys(w.ids)) {
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	body = strings.NewReplacer("TAG", string(w.ids["tag"]), "CORR", string(w.ids["corr"]), "CAT", string(w.ids["cat"]), "SHARED", string(w.ids["shared"]), "TWICE", string(w.ids["twice"]),
		"FIRM", string(w.ids["firm"]), "BEN", string(w.people["offered"].Tenant), "OTHER", string(w.people["offered"].ID), "OWN", string(person.Tenant), "ME", string(person.ID)).Replace(body)
	if q, rest, ok := strings.Cut(body, " "); ok && strings.HasPrefix(q, "?") {
		query, body = q, rest
	}
	for _, key := range keys {
		id := string(w.ids[key])
		query := strings.ReplaceAll(query, "ID", id)
		paths := []string{strings.NewReplacer("{id}", id, "{link}", string(w.link), "{actionId}", string(w.ids["msg"]), "{n}", "1", "{key}", "x").Replace(path)}
		switch {
		case strings.Contains(path, "{user}"):
			paths = []string{strings.Replace(paths[0], "{user}", string(person.ID), 1), strings.Replace(paths[0], "{user}", string(w.people["Anna"].ID), 1), strings.Replace(paths[0], "{user}", string(w.people["offered"].ID), 1)}
		case strings.Contains(path, "{kind}"):
			p := paths[0]
			paths = nil
			for _, kind := range []string{"original", "archive", "rendered", "thumbnail", "file"} {
				paths = append(paths, strings.Replace(p, "{kind}", kind, 1))
			}
		}
		for _, p := range paths {
			var in io.Reader
			h := http.Header{}
			if body != "" {
				in = strings.NewReader(strings.ReplaceAll(body, "ID", id))
				h.Set("Content-Type", "application/json")
			}
			resp := c.Request(method, p+query, in, h)
			b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			_ = resp.Body.Close()
			if err != nil {
				t.Error(err)
			}
			if resp.StatusCode == http.StatusTooManyRequests && len(out) >= 8 && asksOutside(path) {
				return out // those that matter have been asked
			}
			if path == "/documents/bulk" {
				resp.StatusCode = ofBulk(t, resp.StatusCode, b)
			}
			out = append(out, answer{key: key, path: p + query, status: resp.StatusCode, body: string(b)})
		}
	}
	return out
}

// asksOutside is true for routes that make a connection for the owner and
// therefore have a low limit of their own.
func asksOutside(path string) bool {
	return path == "/channels" || strings.HasSuffix(path, "/folders") || strings.HasSuffix(path, "/scan") || strings.HasSuffix(path, "/test") || strings.HasPrefix(path, "/mailboxes/") || strings.HasPrefix(path, "/me/ai/own")
}

// ofBulk is what a single request would have answered: bulk is 200 also if it
// did nothing.
func ofBulk(t *testing.T, status int, body []byte) int {
	var res model.BulkResult
	if status != http.StatusOK {
		return status
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Error(err)
	}
	if len(res.Failed) == 0 {
		return status
	}
	switch code := res.Failed[0].Code; code {
	case "not_found":
		return http.StatusNotFound
	case "forbidden":
		return http.StatusForbidden
	case "conflict":
		return http.StatusConflict
	default:
		return http.StatusUnprocessableEntity
	}
}

// check looks for what the person must not learn from the answers of one route.
func (w *walker) check(t *testing.T, who, pattern string, answers []answer) {
	missing := 0
	for _, a := range answers {
		if a.key == "random" {
			missing = a.status
		}
	}
	for _, a := range answers {
		// The answer of a search repeats the question.
		low := strings.ReplaceAll(strings.ToLower(a.body), `"query":"geheim"`, "")
		if i := strings.Index(low, "geheim"); i >= 0 {
			t.Errorf("%s reads what is secret: %s (%d) …%s…", who, a.path, a.status, low[max(0, i-120):min(len(low), i+120)])
		}
		if a.status == http.StatusTooManyRequests {
			t.Errorf("%s: %s was limited, so the walk proves nothing", who, a.path)
		}
		if a.status >= 500 && a.status != http.StatusServiceUnavailable {
			t.Errorf("%s: %s: %d %.200s", who, a.path, a.status, a.body)
		}
		sums := aTime.ReplaceAllString(a.body, "") // seconds can look like one
		if strings.Contains(sums, "7.77") || who != "reader" && who != "editor" && strings.Contains(sums, "89.9") {
			t.Errorf("%s sees a sum: %s %.300s", who, a.path, a.body)
		}
		if a.status >= 400 && a.status != missing && !slices.Contains(w.knows[who], a.key) {
			t.Errorf("%s learns that the %s exists: %s %s: %d, but %d for what does not exist", who, a.key, pattern, a.path, a.status, missing)
		}
	}
}

func works(answers []answer) bool {
	return slices.ContainsFunc(answers, func(a answer) bool { return a.status < 300 })
}

// kinds has one example of each different answer.
func kinds(answers []answer) string {
	var out []string
	seen := map[string]bool{}
	for _, a := range answers {
		if k := fmt.Sprint(a.status, a.body); !seen[k] {
			seen[k] = true
			out = append(out, fmt.Sprintf("%s: %d %.160s", a.key, a.status, strings.TrimSpace(a.body)))
		}
	}
	return strings.Join(out, "; ")
}

func (w *walker) each(who []string, fn func(who string)) {
	var wg sync.WaitGroup
	for _, name := range who {
		wg.Go(func() { fn(name) })
	}
	wg.Wait()
}

// Every route that reads, asked by people with no or little right, with every id
// of Anna in every place. Routes come from the application, so a new one is
// walked by itself.
func TestWalkRoutesAsOthers(t *testing.T) {
	t.Parallel()
	w := startWalk(t)
	a, firm := string(w.ids["annaTenant"]), string(w.ids["firm"])
	queries := []string{"", "?q=GEHEIM", "?q=liebe+Gruesse", "?q=Gruesse", "?tenant=" + a, "?tenant=" + firm, "?tenantId=" + a, "?tenantId=" + firm,
		"?document=" + string(w.ids["shared"]), "?documentId=" + string(w.ids["shared"]), "?documentId=" + string(w.ids["secret"]), "?status=trashed", "?shared=with_me",
		"?tag=" + string(w.ids["tag"]), "?correspondent=" + string(w.ids["corr"]), "?category=" + string(w.ids["cat"]), "?scope=" + a,
		"?user=" + string(w.people["Anna"].ID), "?userId=" + string(w.people["Anna"].ID), "?own=1"}
	var walked []string
	var mu sync.Mutex
	shown, asked := map[string]bool{}, 0
	for _, r := range w.App.Routes() {
		pattern := strings.Replace(r.Pattern, walkAPI, "", 1)
		method, path, _ := strings.Cut(pattern, " ")
		if r.Public || r.Token || method != http.MethodGet || path == "/events" {
			continue
		}
		walked = append(walked, pattern)
	}
	w.each(append(slices.Clone(outsiders), "Anna"), func(who string) {
		for _, pattern := range walked {
			path := strings.TrimPrefix(pattern, "GET ")
			if who == "Anna" && strings.HasSuffix(path, "/folders") {
				continue // would ask the mailbox
			}
			with := queries
			if strings.Contains(path, "{") {
				with = queries[:1]
			}
			if path == "/stats/spending" {
				year := fmt.Sprintf("?from=%[1]d-01-01&to=%[1]d-12-31", time.Now().Year())
				with = append(slices.Clone(with), year, year+"&tenant="+a, year+"&tenant="+firm)
			}
			if path == "/stats/documents" {
				with = nil
				for _, list := range []string{model.StatsFiled, model.StatsCorrected, model.StatsLate, model.StatsOpen, model.StatsRead, model.StatsLargest} {
					with = append(with, "?list="+list, "?list="+list+"&tenant="+a, "?list="+list+"&tenant="+firm)
				}
			}
			for _, q := range with {
				answers := w.ask(t, who, http.MethodGet, path, q, "")
				mu.Lock()
				asked += len(answers)
				mu.Unlock()
				if who == "Anna" {
					for _, x := range answers {
						if strings.Contains(strings.ToLower(strings.ReplaceAll(x.body, `"query":"GEHEIM"`, "")), "geheim") || strings.Contains(x.body, "7.77") || strings.Contains(x.body, "89.9") {
							mu.Lock()
							shown[pattern] = true
							mu.Unlock()
						}
					}
					continue
				}
				w.check(t, who, pattern, answers)
				for _, x := range answers {
					if strings.HasPrefix(path, "/admin/") && x.status != http.StatusForbidden {
						t.Errorf("%s: %s: %d", who, pattern, x.status)
					}
				}
				if strings.HasPrefix(path, "/search") && strings.Contains(q, "Gruesse") && strings.Contains(answers[0].body, string(w.ids["shared"])) {
					t.Errorf("%s finds the shared document by the text of its mail: %s%s", who, path, q)
				}
			}
		}
	})
	t.Logf("%d requests to %d routes", asked, len(walked))
	for _, p := range walked {
		if !shown[p] && blind[p] == "" && !strings.Contains(p, "/admin/") {
			t.Errorf("%s shows nothing of the fixtures to Anna either, so the walk proves nothing. Add some, or say in blind why not", p)
		}
		if shown[p] && blind[p] != "" {
			t.Errorf("%s shows something now, take it out of blind", p)
		}
	}
	for p := range blind {
		if !slices.Contains(walked, p) {
			t.Errorf("%s does not exist, take it out of blind", p)
		}
	}
}

// state has a sum for each table over the rows that do not belong to one of the
// outsiders alone, and over those that do not mention one of except.
func (w *walker) state(t *testing.T, tables []string, except ...string) map[string]string {
	t.Helper()
	var tenants, users []string
	for _, who := range outsiders {
		tenants, users = append(tenants, string(w.people[who].Tenant)), append(users, string(w.people[who].ID))
	}
	for _, twin := range w.twins {
		tenants, users = append(tenants, string(twin.Tenant)), append(users, string(twin.ID))
	}
	var sql strings.Builder
	for i, table := range tables {
		if i > 0 {
			sql.WriteString(" union all ")
		}
		own := `(coalesce(j->>'tenant_id', '') = any ($1::text[]) or coalesce(j->>'user_id', '') = any ($2::text[]))`
		if table == "memberships" { // to become a member is no matter of the person alone
			own = `coalesce(j->>'tenant_id', '') = any ($1::text[])`
		}
		fmt.Fprintf(&sql, `select '%[1]s' as t, coalesce(md5(string_agg(j::text, '|' order by j::text)), '') as sum
			from %[1]s x cross join lateral to_jsonb(x) j where not %[2]s and not (j::text like any ($3::text[]))`, table, own)
	}
	like := []string{""}
	for _, x := range except {
		like = append(like, "%"+x+"%")
	}
	rows, err := w.Super.Query(t.Context(), sql.String(), tenants, users, like)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, sum string
		if err := rows.Scan(&name, &sum); err != nil {
			t.Fatal(err)
		}
		out[name] = sum
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The same people try every route that changes something. Nothing of Anna, the
// firm or the group may be different afterwards, except what is shared with them.
func TestWalkChangesAsOthers(t *testing.T) {
	t.Parallel()
	w := startWalk(t)
	rows, err := w.Super.Query(t.Context(), `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and not relispartition
		and relname not in ('schema_migrations', 'sessions', 'events', 'sent', 'login_attempts', 'periodic', 'document_changes', 'blob_chunks')`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil || len(tables) < 40 {
		t.Fatal(len(tables), err)
	}

	var patterns []string
	for _, r := range w.App.Routes() {
		pattern := strings.Replace(r.Pattern, walkAPI, "", 1)
		method, path, _ := strings.Cut(pattern, " ")
		if r.Public || r.Token || method == http.MethodGet {
			continue
		}
		if strings.HasPrefix(path, "/admin/") {
			w.each(outsiders, func(who string) {
				for _, x := range w.ask(t, who, method, path, "", "{}") {
					if x.status != http.StatusForbidden {
						t.Errorf("%s: %s: %d", who, pattern, x.status)
					}
				}
			})
			continue
		}
		if _, ok := changes[pattern]; !ok {
			t.Errorf("%s has no entry in changes", pattern)
			continue
		}
		patterns = append(patterns, pattern)
	}
	for p := range changes {
		if !slices.Contains(patterns, p) {
			t.Errorf("%s does not exist, take it out of changes", p)
		}
	}
	// What takes something away comes last, and the largest things at the very end.
	rank := func(p string) int {
		switch {
		case strings.HasSuffix(p, "/accept") && changes[p].last: // from then on they are no strangers any more
			return 6
		case p == "DELETE /tenants/{id}":
			return 5
		case p == "POST /documents/bulk": // ends with deleting for good
			return 4
		case p == "DELETE /documents/{id}" || p == "DELETE /channels/{id}":
			return 3
		case p == "POST /documents/{id}/move":
			return 2
		case changes[p].last || strings.HasPrefix(p, "DELETE "):
			return 1
		}
		return 0
	}
	slices.SortStableFunc(patterns, func(a, b string) int { return rank(a) - rank(b) })

	try := func(who, pattern string) (out []answer) {
		method, path, _ := strings.Cut(pattern, " ")
		bodies := changes[pattern].bodies
		if len(bodies) == 0 {
			bodies = []string{""}
		}
		for _, body := range bodies {
			answers := w.ask(t, who, method, path, "", body)
			if who != "Anna" {
				w.check(t, who, pattern, answers)
			}
			out = append(out, answers...)
		}
		return out
	}
	// What the setup of a route puts there is no change by somebody.
	compare := func(pattern string, who []string, before, after map[string]string) {
		t.Helper()
		for _, table := range tables {
			if before[table] != after[table] {
				t.Errorf("%s by %v has changed %s", pattern, who, table)
			}
		}
	}
	before := w.state(t, tables)
	for _, pattern := range patterns {
		if pattern == "POST /tenants" { // everybody may have a business; whom they invite into it is in internal/tenants
			continue
		}
		c := changes[pattern]
		without := slices.DeleteFunc(slices.Clone(outsiders), func(who string) bool { return who == c.by })
		w.each(without, func(who string) { try(who, pattern) })
		after := w.state(t, tables)
		compare(pattern, without, before, after)
		before = after
		if c.by == "" {
			continue
		}
		if c.setup != nil {
			c.setup(w)
		}
		var theirs []string
		for _, key := range w.knows[c.by] {
			theirs = append(theirs, string(w.ids[key]))
		}
		left := w.state(t, tables, theirs...)
		// Also with what they may use, they do not decide whose it is and who else sees it.
		const decided = `select concat_ws(' ', d.tenant_id, d.status, d.ai_policy, d.channel_id,
			(select string_agg(concat_ws(' ', s.id, s.target_tenant, s.permission, s.revoked_at), ',' order by s.id) from shares s where s.document_id = d.id),
			(select string_agg(concat_ws(' ', h.id, h.state), ',' order by h.id) from handovers h where h.document_id = d.id)) from documents d where d.id = $1`
		was := dbtest.Get[string](w.Env, decided, w.ids["shared"])
		if answers := try(c.by, pattern); !works(answers) {
			t.Errorf("%s does not work for the %s, so this proves nothing: %s", pattern, c.by, kinds(answers))
		}
		if now := dbtest.Get[string](w.Env, decided, w.ids["shared"]); now != was && !c.last {
			t.Errorf("%s by the %s: the shared document was %s and is %s", pattern, c.by, was, now)
		}
		compare(pattern, []string{c.by}, left, w.state(t, tables, theirs...))
		before = w.state(t, tables)
	}
	// All of it does work for who may.
	fresh := startWalk(t)
	w = fresh
	for _, pattern := range patterns {
		if strings.Contains(changes[pattern].refused, noService) {
			continue
		}
		if setup := changes[pattern].setup; setup != nil && changes[pattern].refused == "" {
			setup(w)
		}
		answers := try("Anna", pattern)
		if why := changes[pattern].refused; why != noInput && works(answers) == (why != "") {
			t.Errorf("%s works for Anna: %v, but the entry says %q: %s", pattern, works(answers), why, kinds(answers))
		}
	}
}
