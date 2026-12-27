# Architecture

One Go binary, one Postgres database, one embedded web app. `cmd/aktenfuchs` builds an `app.App`, `internal/modules` registers every module on it, and `serve --roles web,worker,ingest` decides what runs. The API contract is `docs/api.md`, the schema is `migrations/0001_core.sql` (read its comments first), and the types both share are in `internal/model`.

## Add a module

`internal/<module>/register.go` has `func Register(a *app.App) error`. It only wires: no queries, no network, no complaint about missing configuration, because `aktenfuchs help` runs it too. Every module is already in the list of `internal/modules`.

Modules never import each other. They offer and use the interfaces in `internal/app/services.go`: `a.Services.SetSearcher(s)` in Register, `a.Services.Searcher()` **when needed**, not in Register, since the order is not guaranteed. A missing service answers `app.ErrUnavailable` (503).

- `a.Background(app.RoleIngest, "smtp", fn)` runs until its context ends and is restarted after an error.
- `a.Command(app.Command{…})` adds a subcommand.

## Add a route

```go
a.Handle("GET /tags/{id}", func(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var tag model.Tag
	err = a.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select id, name from tags where id = $1`, id).Scan(&tag.ID, &tag.Name)
	})
	if err != nil {
		return err // pgx.ErrNoRows becomes 404, RLS violations 403, unique violations 409
	}
	return httpx.JSON(w, http.StatusOK, tag)
})
```

The prefix `/api/v1` is added. A session is required unless an option says otherwise: `Public()`, `BearerToken(find)` (`find` turns the token into an actor; these requests have a limit of their own, `a.Charge` counts more for a batch), `InstanceAdmin()`; also `CrossOrigin()` (pages of other hosts may call it, so it must not count on the session), `Absolute()` (no prefix), `Streaming()` (no time limit), `BodyLimit(n)` (default 2 MiB). `app.New` fails on duplicate patterns.

- Read bodies with `httpx.Decode[T]`, list parameters with `httpx.Limit`, `DecodeCursor`/`EncodeCursor` and `httpx.DocumentFilter`; `db.DocumentWhere` turns the filter into SQL over `documents d`.
- `httpx.JSON` writes nil slices as `[]`. `omitempty` drops empty strings, lists and nil, but not `0` or `false`. Times are UTC.
- A wildcard must be a whole path segment: register `GET /calendar/{token}` and cut off `.ics` yourself.
- The core owns `/auth/*`, `/me`, `/events`, `/jobs*`, `/pdf-passwords*`, `/admin/*`, `/share-target`, `/healthz`, `/readyz`.

## Apps that connect

`internal/mcp` answers `/mcp`; `internal/mcp/oauth` is the authorization server for it, and for nothing else.

- An app sends the browser to `/mcp/authorize`. The query is packed into one word and passed to the page `/mcp/connect` of the web app, because routers and logins rewrite queries. The session API below `/api/v1/oauth` reads it again and checks everything anew.
- `oauth_grants` is what a person allowed, `oauth_tokens` the hashes of what the app holds. Deleting the grant ends everything.
- A token becomes an actor that only reads and sees only the chosen tenants, so RLS enforces both. Only `/mcp` accepts it.
- `/mcp` also sets `tenancy.Actor.OnlyReads`, for tokens made by hand, too. `DB.Tx` passes it on as `app.only_reads`, and the database then closes everything that the tools do not need: a restrictive policy hides chats, tokens, accounts and the rest, and a trigger refuses every change, even inside `security definer` functions. Only usage and costs are counted. `app_protect` closes new tables, too. If a tool needs one, drop its policy `only_reads` in the migration and add it to `internal/db/readers_test.go`.
- Definitions of tools, here and in the chat, contain no name that somebody has chosen, because models follow what stands there and others can share documents unasked. Names are in results only. `shared_by_others` marks documents of others, and `Output.Unlink` takes links out of what goes to other programs.
- `/.well-known/` never falls through to the web app.

## Database access

`a.DB.Tx(ctx, fn)` is the only door. It takes the actor from the context, and row-level security limits what the transaction sees and writes. No actor means an error. Do not add `where tenant_id = …` for safety; do add it for meaning, because members see several tenants.

- Request contexts carry the user. In long work (a chat turn, a stream) call `a.DB.Actor(ctx, userID)` again: memberships change.
- **Never** call an AI provider, another service or `Tx` inside `Tx`. Load, commit, call, write.
- We use a protocol mode that works behind PgBouncer: cast where the type is not obvious (`$1::uuid`), pass JSON as `db.JSON(v)` and embeddings as `db.Vector(v)` with `::vector`. No `LISTEN`, no session settings, no session locks.
- Row-level security filters updates silently. Check `RowsAffected()`.
- **Text search and trigrams go through functions.** Under row-level security Postgres does not use GIN indexes for `@@`, `ilike` and `<%`, and reads every chunk instead. Use `app_fts_chunks(query, limit, documents)`, `app_fts_documents`, `app_trgm_titles`, `app_trgm_correspondents` and `app_trgm_facts`. They return ids and scores of visible rows. The trigram functions leave `pg_trgm.word_similarity_threshold` at 0.5 until the transaction ends. Join `documents d` to read. With a filter, collect the ids with `db.DocumentWhere` first and pass them as the third argument; otherwise the limit counts documents that the filter drops, and the owner's trash. Vector search orders by distance and works on `chunks` directly. Building an HNSW index on many rows can need `max_parallel_maintenance_workers = 0` where `/dev/shm` is small, as in containers.

What the database does by itself, so that no module has to:

- `document_grants` follows shares, confirmed tags, channels and moves. Never write it. Suggested tags and overlay tags (a recipient's own tags on a shared document) grant nothing.
- A new tenant gets its categories and its upload channel. Requests create tenants with `app_create_tenant(kind, name, color, admins)`: the user becomes admin, the others are invited. Only an instance admin who sets up a person without login names the managers directly. Import and demo, where nobody is logged in, use `a.Auth.CreateTenant` (it runs as `db.Auth`, and only invites; the demo then sets its members to `active` with `a.DB.System(ctx, db.Auth, …)`) and then work with `tenancy.TenantActor(id)`.
- Nobody becomes a member without agreeing: a row for somebody else is stored as `pending`, whatever the statement says. Members see each other's `users` row only when both are active. Names of others come from `app_directory_users()`.
- Whoever joins, creates or leaves a tenant has the new rights within the same transaction.
- When a person gets a login, managers stay and open invitations end. The person is told who they are (tip `archive_managed`), and nobody can be added any more.
- Whoever leaves a group ends what they have shared with it (`app_group_left`), unless another member of the owning tenant is still there.
- Write `documents.correspondent_name`; the trigger finds or creates the correspondent. Search columns and the names in them follow.
- `facts.value` is the text; `num`, `date` and `norm` are derived.
- `ai_policy = 'none'` deletes the embeddings.
- A move takes tags along by name and ends the grants of the old owner. Only somebody who may edit both tenants can do it; otherwise use a handover (`app_accept_handover`). Queued jobs move too. The mail text and subject stay behind in `left_mails` if somebody new would read them (`app_leave_mail`, `app_bring_mail`), the policy "none" of the new archive applies, and tags that share there become suggestions. All of this is in `app_document_moved`, so it holds for every way to a new owner. A file the new owner already has makes the move fail with 23505 (409).
- Only the owner side changes `tenant_id`, `ai_policy`, `channel_id`, status, language and category; an edit grantee gets an error.

Filing sets `state = 'confirmed', confirmed_by_filing = true` on the owner's suggested tags, except those that would share the document with somebody new: only a person confirms these. Unfile turns exactly those back (`state = 'suggested', confirmed_by_filing = false`). When a person sets such a tag again, clear the mark. Restrict both to `tenant_id` of the document, otherwise overlay tags are touched.

- `app_overlay_tenant(document)` names the tenant for the caller's own tags and category on a document. Null: the caller edits the owner's side.
- `app_vocabulary(tenant)` returns `kind, id, name, key, uses` for tags, correspondents and categories that may go to an AI provider. Names that appear only on documents without AI are left out. **Prompts and chat tools must use it**, never the tables.
- Of a share only `permission` and `revoked_at` change, the grants follow. A revoked share stays revoked; to share again, insert a new row.
- Devices are registered with `app_register_push`, because one endpoint can change its user.
- A volume of an export is a blob or the file `path` below the export directory. `path` is generated from tenant, export and filename.

People find each other through `app_directory()` and `app_directory_users()`.

## Add a table

In your own file `migrations/00NN_<module>.sql`; applied files are never edited. Call `app_protect_tenant_table('x')` (or `('x', 'admin')`) for tables with `tenant_id`, `app_protect_document_table('x')` for tables with only `document_id`. Anything else needs `app_protect('x')` plus its own grants and policies. Foreign keys bypass row-level security, so a column that names a row of another table needs a composite key with `tenant_id`, or a check in the insert **and** update policy that the caller sees the row; otherwise ids can be probed. Update policies are joined with "or", including their `with check`, so repeat the whole condition there. Grant updates only on the columns that change. `internal/db/attack_test.go` has examples to copy. `dbtest.CheckSchema(e)` and `dbtest.CheckIsolation(e)` test every table that exists; the tests of `internal/db` call them.

**Backups copy every table.** The role `aktenfuchs_backup` reads all rows of all tenants through a policy that `app_protect` makes, so a table without it stops the backup (`TestUnknownTable`) instead of being left out. If the content of a new table must not be in a backup, or must be cleared by a restore, say so in `internal/backup` (`content.go`, `restore.go`).

After a restore `app_paused()` is true until an admin resumes. Restrictive policies then hide due channels and the jobs that send something. A new job that talks to other systems on its own belongs into those policies, too.

A restore must not bring back access that somebody has ended since the snapshot. Whatever lets in the holder of a secret, or sends documents away, is switched off by `ended` in `internal/backup/restore.go`; people and shares are listed for an admin (`review.go`). `TestRoundTrip` fails for every table without a row in `world_test.go`, so that somebody decides this for each new one.

## Add a job

```go
a.Jobs.Handle("ocr", jobs.HandlerOpts{Concurrency: 2}, func(ctx context.Context, j jobs.Job) error { … })
err = jobs.Enqueue(ctx, tx, jobs.Spec{Kind: "ocr", Tenant: t, Document: d}) // in the transaction of the change
```

The handler's context acts for the job's tenant with full rights there, and sees only that tenant. A job runs **at least once**: a crashed worker's job starts again when its lease ends, so make handlers repeatable. Errors are retried with growing pauses, eight times in all; `jobs.Permanent(err)` gives up at once, `jobs.RetryAfter(err, d)` waits as told, `jobs.Outage(err, d)` does so ten times at most, for a failure of the other side that the document itself may cause, `OnDead` notes the problem on the document. Never put document text into payloads or errors.

The kinds of all tenants take turns, so a queue of thousands holds up nobody else. Within one queue the documents that people have brought come before those that were fetched from a mailbox or imported; `app_enqueue` decides that by the source of the document.

The document must belong to the job's tenant. Two jobs with the same `DedupeKey` never run at once: the second one waits. An edit grantee may queue a job for the owner's document (after changing facts, say), but only without payload, and it does not change a job that waits already.

`a.Jobs.Every("deadlines", time.Hour, fn)` runs once per interval across all processes and has no actor. After 24 hours it is stopped. Use `a.EachTenant(ctx, fn)` in it.

## Add a system-role query

Flows that have no tenant yet (which channel does this mail address belong to?) use `a.DB.System(ctx, db.Ingress, fn)`. Each role sees a few columns of a few tables. Find the tenant there, then continue with `Tx` as `tenancy.With(ctx, tenancy.TenantActor(id))`. If a role lacks a right, grant the single column in a migration.

A step across tenants for a user is a `security definer` function: `set search_path = public, pg_temp`, owner `aktenfuchs_internal`, execute revoked from public, and it checks `app_user()` or the tenant lists itself.

## Events, history, files

- `events.PublishDocument(ctx, tx, id)` after every visible change of a document, in the same transaction. It reaches everybody who can see it. `events.Publish` is for the rest: in a request `Tenant` is the owner of `Document`, or a tenant of the caller that has news of its own about a visible document, which then stays there. `User` must be the caller or belong to `Tenant`, and `Audience` can only name tenants that `Tenant` has shared with or offered a document. Tell a member before you delete the membership, and tell recipients before a permanent delete or a move.
- `events.Audit(ctx, tx, …)` writes the history. It needs edit rights, and the document must belong to the tenant at that moment: for a move write the old owner's entry before and the new owner's after. Declined and accepted handovers are recorded by the database. The actions are the `History…` constants in `internal/model/vocabulary.go`, next to tips, steps, problems and reasons.
- `a.Blobs.Put(ctx, tx, tenant, r)` streams content into 1 MiB chunks inside your transaction, deduplicated per tenant. `Open` returns a seekable file for `http.ServeContent`; it uses its own transactions, so do not open or read one inside `Tx`. Delete references only; `app_delete_orphan_blobs` removes what nobody uses.

## Add a test

```go
s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{tags.Register}, Jobs: true})
anna, ben := s.User("Anna"), s.User("Ben")
doc := s.Document(anna.Tenant, "Rechnung")
status, code := s.As(ben).JSON("GET", "/documents/"+string(doc), nil, nil) // 404, not_found
```

`apptest` runs the real application against a fresh database with the rights of production. Below the HTTP layer use `dbtest.NewEnv(t)`: `e.As(user)` and `e.AsTenant(tenant)` are contexts, `e.Exec` and `dbtest.Get` bypass row-level security to prepare and to check. Services can be replaced with `a.Services.Set…` in a function passed as module. Always test with a second person who must not see the thing. Use `t.Parallel()`, invented names and `example.org`.

Some tests walk everything and ask for a decision about what is new:

- `internal/modules/walk_test.go` asks every route as stranger, reader, editor, invited and former member. A route that writes needs an entry in `changes` with a body that works for the owner; one that reads needs fixtures with the word GEHEIM.
- `internal/db`: a table needs a row in `seedEverything`, and a security definer function that answers strangers needs a reason in `functions_test.go`.
- `internal/modules/answers_test.go` writes the keys of the main answers to `web/mock/answers.json`, and a test of the web app compares its mock with them. After a change of an answer run it with `-update`.
- `internal/ingest/copies_test.go`: a place that keeps a copy of a document needs an entry, because the document can be without AI. A new way into an archive belongs in `ways_test.go`.

Tests need Postgres 18 with pgvector and pg_trgm; `AKTENFUCHS_TEST_DSN` names a superuser login, the default is `postgres://postgres:dev@127.0.0.1:55432/postgres`.

```sh
gofmt -l cmd internal && go vet ./... && golangci-lint run ./... && go test -race ./...
```

## Duplicates

`internal/duplicates` finds the same paper twice and asks on `/tidy`. No AI is involved, and nothing is ever put together without a person.

- `print.go` makes a fingerprint of a text (minhash over pairs of words without digits), stored in `document_prints`. `app_like_document` finds the few documents with a similar one. Raise `printVersion` when the fingerprint changes, and all are made again in small steps.
- `compare.go` decides, from the text and the facts alone. What counts is what speaks against it: a number, date, amount, period or name that only one of them has. Misread letters are forgiven, but only where the rest proves that it is the same paper. When in doubt, the answer is no. `TestQuality` measures it.
- A duplicate is a part (`status = 'part'`, `part_of`, `part_copy`), so everything that hides, locks, moves and deletes parts applies to it as well. It keeps all that it had.
- `app_duplicate_gives` copies to the main document what it lacks, and writes that down in `duplicate_gifts`; `app_duplicate_takes_back` removes just that, unless somebody has changed it since. Nobody may see more afterwards: shares and tags that share only become suggestions.
- `free` in `service.go` says which documents may be touched at all. A new reason to leave one alone belongs there.
- `AKTENFUCHS_TEST_DUPLICATES=20000 go test ./internal/duplicates -run TestLarge -v -timeout 1h` measures a large archive.

## Backups

`internal/backup` runs in the worker and has these packages, which know nothing about the server: `keys` (recovery keys, key pairs), `format` (objects, manifests, lists), `gfs` (which snapshots stay), `target` (what a place must be able to do, and the test that finds out whether it lies), `s3`, `dir` (a local copy), `reader` (finds and checks snapshots with a recovery key) and `cli`. `keys`, `format`, `target`, `s3` and `reader` also build for WebAssembly, and `cmd/aktenfuchs-backup` for Windows and macOS: `make check-builds`. Keep files, the database and Unix calls out of them.

- A snapshot is one repeatable read transaction. Files are sent before it starts, so it stays short; only what arrives in between is copied inside. It delays vacuum, but takes no lock that anybody waits for, except changes of the schema.
- The order is files, tables, lists, manifest. A snapshot without a manifest does not exist, and what was sent before a crash is used by the next run.
- To add a kind of target, implement `target.Target`. What it cannot do is `ErrUnsupported`. `s3test` is a store that can lie in many ways; run `TestRealStore` in `internal/backup/s3` against a real one with the variables `BACKUP_TEST_S3_*`. `AKTENFUCHS_TEST_BACKUP_MB=1000 go test ./internal/backup -run TestLarge -v` measures time and size.
- An answer to an upload proves nothing about its lock. Use `target.Store` and `target.Extend`, which read it back, and never `Put` or `Lock` alone. `locked_until` is what the store said, not what it was asked for.
- A yearly archive gets its long lock right before the manifest, because an attempt that fails is made again every hour.
- The login of `web` may switch to `aktenfuchs_backup`, too, which reads all tenants. A separate login for the worker would not protect anything today: the admin pages of `web` need that role for the state of the backups, and whoever can run any SQL as the login can choose the tenants of `aktenfuchs_app` freely. Row-level security protects against mistakes in queries, not against somebody who controls the process. Changing that takes separate logins with separate passwords for `web` and `worker` in every deployment.
- The format is a promise: `internal/backup/format/testdata` must always open, and `docs/backup-decrypt` must read what we write.
