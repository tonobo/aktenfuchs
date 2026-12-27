# HTTP API contract

Frozen interface between backend and frontend. Change it only together with both sides.

- Base path `/api/v1`, JSON, camelCase, UTC RFC 3339 timestamps, dates `YYYY-MM-DD`, UUID ids, money as decimal **string** (`"89.90"`) plus `currency`.
- Session cookie `af_session` (HttpOnly, SameSite=Lax). Writes are guarded by `http.CrossOriginProtection`.
- Errors: `{"error":{"code":"not_found","message":"...","fields":{"title":"required"}}}`. Codes: `bad_request` 400, `unauthorized` 401, `forbidden` 403, `approval_pending` 403 (signed in, but an administrator still has to let this person in: every route except `/auth/…` answers so to their session; their tokens get 401), `sign_in_again` 401 (an API token, a connected app or a password of somebody whose last login through the sign-on service is too long ago, see `OIDC_GROUPS_TTL`; a session gets `unauthorized`), `not_found` 404 (also for things the user may not see), `conflict` 409, `too_large` 413, `unprocessable` 422, `rate_limited` 429, `internal` 500, `ai_unavailable` 502 (the provider has a problem), `ai_not_allowed` 403, `ai_cap` 402, `ai_cap_total` 402 (whoever pays may not use AI now), `ai_busy` 429 (requests on their way may need the rest below the cap), `ai_own_cap` 402, `ai_own_off` 403, `ai_own_stopped` 409, `ai_own_failed` 502 (the own AI account cannot be used now), `ai_closed` 403 (the owner of the document keeps to another AI), `ai_not_usable` 422 (a provider that cannot do what is needed), `unavailable` 503 (not configured), `try_later` 503 (the database is away or full: the same request works later). The UI translates by code.
- Lists: `{"items":[...],"nextCursor":"..."|null,"total":n}`; query `cursor`, `limit` (default 50, max 200).

## Types

```ts
type Role = 'viewer'|'editor'|'admin'
type AiPolicy = 'standard'|'none'
type TenantKind = 'person'|'business'|'virtual'
type DocStatus = 'processing'|'inbox'|'filed'|'trashed'
type Tenant = { id:string; kind:TenantKind; name:string; color:string; role:Role|null; hasLogin:boolean; aiPolicyDefault:AiPolicy; members?:Member[] }
type Member = { userId:string; name:string; email:string; role:Role; pending:boolean }
type User = { id:string; name:string; email:string; locale:'de'|'en'; theme:'system'|'light'|'dark'; mascot:'full'|'quiet'|'off'; isAdmin:boolean; personalTenantId:string }
type Me = { user:User; tenants:Tenant[]; inboxCount:number; waitingAccounts:number; signIn:{by:string;soon:boolean;access:boolean}|null; invitations:Tenant[]; features:{ai:boolean;ocr:boolean;push:boolean;vapidPublicKey?:string;scan:boolean;mail:boolean;connect:boolean} }
type Tag = { id:string; tenantId:string; name:string; color:string; parentId:string|null; documentCount?:number }
type Correspondent = { id:string; tenantId:string; name:string; aliases:string[]; emailDomains:string[]; ibans:string[]; documentCount?:number }
type Category = { id:string; tenantId:string; key:string|null; name:string; color:string }   // key set for built-ins, UI translates
type Fact = { id:string; key:string; type:'money'|'date'|'text'|'number'|'iban'; value:string; currency?:string; source:'einvoice'|'ai'|'user'|'import'|'local'; confidence:number }
// built-in fact keys: gross net tax invoice_number due_date iban contract_end notice_period_days cancel_by warranty_until customer_number recipient amount_kind
// amount_kind: cost financed offer loan income other. Sums of amounts count only cost, and amounts without a kind.
// recipient: only of a document for somebody who is not here
type Access = { owner:boolean; canEdit:boolean; sharedVia:{shareId:string;targetTenantId:string;targetName:string}[] }
type Document = { id:string; tenantId:string; tenantName:string; title:string; docDate:string|null; addedAt:string; status:DocStatus; aiPolicy:AiPolicy; lang:'de'|'en'|null; pageCount:number; mime:string; size:number;
  correspondent:{id:string|null;name:string}|null; category:{id:string|null;name:string;key:string|null}|null; tags:Tag[]; suggestedTags:Tag[]; facts:Fact[]; source:{kind:'upload'|'share_target'|'camera'|'mail'|'smtp'|'watch'|'escl'|'import'; channelId?:string; channelName?:string; from?:string; subject?:string; messageId?:string; date?:string /* of the mail */};
  access:Access; processing?:{step:string;error?:string}; hasEInvoice:boolean; missingAttachment:boolean; duplicateOf?:string }
type Handover = { id:string; documentId:string; title:string; fromTenantId:string; fromName:string; toTenantId:string; toName:string; createdAt:string }
type Suggestion = { kind:'share'|'owner'|'auto_file_skipped'; tenantId?:string; tenantName?:string; reason:string }
type DocumentDetail = Document & { suggestions:Suggestion[]; files:{role:'original'|'archive'|'rendered'|'thumbnail';mime:string;size:number;filename:string;version:number;protection?:'password'|'restricted';own?:boolean}[]; links:Link[]; shares:Share[]; history:{at:string;actor:string;action:string;detail:Record<string,unknown>}[] }
type Link = { id:string; kind:'document'|'url'|'firefly'|'mail'; targetId?:string; title:string; url?:string }
type Share = { id:string; subject:'document'|'tag'|'channel'; subjectId:string; subjectName:string; ownerTenantId:string; targetTenantId:string; targetName:string; targetKind:TenantKind; permission:'read'|'edit'; createdAt:string }
type Channel = { id:string; tenantId:string; kind:'smtp'|'jmap'|'imap'|'watch'|'escl'|'upload'|'import'; name:string; enabled:boolean; aiPolicy:AiPolicy; defaultTagIds:string[]; autoFile:'off'|'confident'|'always'; config:Record<string,unknown>; lastOkAt:string|null; lastError:string|null; problem:string|null }   // secrets are write-only
type SearchHit = { document:Document; snippets:{page:number;html:string}[]; score:number; matched:('text'|'exact'|'vector')[] }   // html is escaped, only <mark>
type ChatMode = 'read'|'ask'|'edit'|'auto'   // see "Changes by the assistant"
type Chat = { id:string; title:string; tenantScope:string|null; documentId:string|null; mode:ChatMode; updatedAt:string }
type ChatAction = { id:string; kind:string; op:string; summary:string; state:'open'|'running'|'done'|'failed'|'rejected'|'undoing'|'undone'; documents:{id:string;title:string}[]; count:number; failed:{id:string;code:string}[]; error?:string; canUndo:boolean; ask:boolean }
type Citation = { n:number; documentId:string; title:string; page:number|null; available:boolean }
type ChatMessage = { id:string; role:'user'|'assistant'; content:string; citations:Citation[]; toolCalls:{name:string;summary:string}[]; actions:ChatAction[]; excludedNoAi:number; error?:string; createdAt:string }
type Deadline = { id:string; documentId:string; documentTitle:string; tenantId:string; kind:'due'|'cancel_by'|'warranty'|'reminder'; date:string; amount?:string; currency?:string; done:boolean; note?:string }
type Tip = { key:string; params:Record<string,string|number>; href?:string }
type Job = { id:string; kind:string; documentId:string|null; state:'queued'|'running'|'done'|'dead'; attempts:number; error?:string; updatedAt:string }
```

## Routes (paths below /api/v1 unless absolute)

| Route | Body → result |
|---|---|
| GET `/auth/config` | → `{oidc:boolean, local:boolean, demo:boolean}` |
| GET `/auth/login?next=` , GET `/auth/callback` | OIDC redirect |
| POST `/auth/local` | `{email,password}` → `Me`, or 403 `approval_pending` together with a session for `/auth/waiting` |
| POST `/auth/logout` | 204 |
| GET `/auth/waiting` | → `{waiting:boolean, name, email, admins:string[], byGroup:boolean}` for the page of somebody who is not let in yet; 401 without a session. `admins`: up to three names. `byGroup`: the sign-on service decides, so a new login is needed |
| GET, PATCH `/me`; POST `/me/restored` | `Partial<{name,locale,theme,mascot}>` → `Me`. `restoredTo`: the server was restored to this moment, until the person confirms it with `/me/restored` (204); `restoredOff`: what of theirs is off since then, of `calendar tokens webhooks firefly` |
| GET `/events` | SSE, below |
| GET, POST `/tenants`; PATCH, DELETE `/tenants/{id}` | create `{kind:'person'\|'business'\|'virtual',name,color,adminUserIds?}`; `person` here means without login |
| GET `/tenants/{id}`; POST `/tenants/{id}/members` `{userId,role}`; PATCH, DELETE `/tenants/{id}/members/{userId}` | a member added by somebody else is pending until accepted, in every kind of tenant; exception: managers an instance admin names for a person without login |
| POST `/invitations/{tenantId}/accept` , `/decline` | 204 |
| GET `/directory` | `{users:{id,name}[], tenants:{id,name,kind,managed?}[]}` valid share and invite targets; `managed`: others look after the archive of this person and see what is shared with it |
| GET `/documents` | list; query `status, tenant, tag*, correspondent, category, from, to, amountMin, amountMax, mime, shared=with_me\|by_me, ai=none, sort=added\|date\|title\|amount, dir` → list of `Document` |
| POST `/documents` | multipart: `file`*, `tenantId`, `aiPolicy?`, `source?` → `{items:{filename,documentId?,duplicateOf?,error?}[]}` |
| GET, PATCH, DELETE `/documents/{id}` | patch `{title?,docDate?,correspondentName?,categoryId?,tagIds?,suggestedTagIds?,addTagIds?,removeTagIds?,aiPolicy?,lang?,was?}`; `was:{title?,docDate?,correspondentName?,categoryId?,lang?}` is what the sender saw: if another person has entered something else since, the answer is 409 with the field and `changed`, and nothing is written (values that a machine wrote give way); `addTagIds` and `removeTagIds` change single tags and leave what another device did, `removeTagIds` also refuses suggestions; `tagIds` sets the confirmed tags only, `suggestedTagIds` names the suggestions that remain (may only remove, else 422), so a refused tag is never confirmed by `file`; people the document is only shared with may send `tagIds`, `addTagIds`, `removeTagIds` and `categoryId`, which then set their own tags and category and never the owner's, any other field is 403 and changes nothing; DELETE moves to trash, `?permanent=1` from trash only |
| POST `/documents/{id}/unfile` | undo of `file`: back to the inbox, tags confirmed by that filing become suggested again and their grants end → `DocumentDetail` |
| POST `/documents/{id}/{file\|restore\|reprocess}` | `file` = confirm from inbox → `DocumentDetail` |
| POST `/documents/{id}/move` `{tenantId,withMail?}`; PUT `/documents/{id}/facts` `{facts:{key,type,value,currency?}[],was?}` | → `DocumentDetail`. See "A new owner" below. `facts` replaces all; with `was`, the facts the sender saw, only the difference is written, and 409 names the keys (`changed`) that another person has changed since |
| POST `/documents/{id}/handover` `{tenantId,withMail?}`; GET `/handovers`; POST `/handovers/{id}/accept`, `/decline`; DELETE `/handovers/{id}` | offer to a tenant one cannot edit → `Handover`; list has incoming and outgoing |
| POST `/documents/{id}/pages` | `{ops:{page:number,rotate?:90\|180\|270,delete?:true}[],version?}` new archive version. `version` is the `version` of the `archive` in `files` whose pages are meant; if there is another one by now, the answer is 409 and nothing changes |
| POST `/documents/{id}/split` `{ranges:[from,to][]}`; POST `/documents/merge` `{ids:string[]}` | → `{ids:string[]}`. Splitting leaves the source as it is. Merging makes a stack: the sources stand behind it as `status: "part"`, are in no list, search or sum for whoever sees the stack, and cannot be changed alone (409 `part_of_stack`). Whoever sees only a part does not learn of the stack: for them it has the status it had, but `canEdit` is false. `aiPolicy: "none"` works on a part and closes the stack; on a stack it closes the parts, and `standard` opens them again, unless one was closed itself (409 `part_without_ai`). Ending a share of the stack ends that of its parts |
| POST `/documents/{id}/apart` | → `{ids}`: the parts come back as they were, the stack goes into the trash. `madeOf: {id,title,pageCount}[]` and `partOf` are in the document |
| GET `/stacks` | → `{open: {id,tenantId,documents:{id,title,pageCount,mime}[],missing:int[],verdict,mixed}[], joined: {id,tenantId,document,parts,at}[]}`: what may belong together, and what aktenfuchs has joined by itself in the last 30 days. `verdict` is what the small model thinks (`yes`, `no`, `unsure`, or empty); it joins nothing. `mixed`: the documents differ in who sees them or in their AI policy. Only of archives the user can edit |
| POST `/stacks/{id}/join` `{ids}`; POST `/stacks/{id}/refuse`; POST `/stacks/{id}/undo` | → `{id}` of the new document; `ids` are two or more of the proposed documents, in any order. What is left out or refused, or taken apart later, is not proposed again. `undo` takes back a join of all proposed documents: the question is open again |
| GET `/duplicates` | → `{open: {id,tenantId,documents:[Paper,Paper],mixed}[]}`: documents that seem to be the same paper, first the one that is better to read. Paper: `{id,title,pageCount,mime,status,date,correspondent,amount,currency,number,source,addedAt,hasEInvoice,digital,only:string[]}`; `digital`: its text was not read from a picture; `only`: words that the other one does not have. Only of archives the user can edit, at most 100 |
| POST `/duplicates/{id}/merge` `{main}`; POST `/duplicates/{id}/refuse` | `main` stays, the other one stands behind it → `{id,copyId}`. A refused pair (204) is not proposed again |
| POST `/documents/{id}/separate` | `id` is the duplicate; undo of `merge` → `{id}` of the main document. Both are as they were, except for what a person has changed since, and the question is open again. A duplicate has `status: "part"` and `duplicateOf`, which only the owner's side gets; the main document lists `duplicates: {id,title,pageCount}[]` |
| POST `/documents/bulk` | `{ids,action:'file'\|'trash'\|'restore'\|'addTags'\|'removeTags'\|'move'\|'share'\|'reprocess'\|'aiPolicy',tagIds?,tenantId?,permission?,withMail?,aiPolicy?}` → `{ok:string[],failed:{id,code}[]}`. `reprocess` leaves out what is being read or was read again within the last hour (`just_read`) |
| GET `/documents/{id}/content/{file\|original\|archive\|rendered\|thumbnail}` | bytes, Range, ETag; `?download=1`; rendered HTML has `Content-Security-Policy: sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:` |
| POST `/documents/{id}/unlock` `{password,remember?:boolean}` | → `{document:DocumentDetail,others:number}`, see Protected files |
| GET `/documents/{id}/text` | → `{pages:{n,text,source}[]}`. The text of the mail that an attachment came with is the last page, with source `mail`; recipients of a share do not get it |
| POST, DELETE `/documents/{id}/links` (`/{linkId}`) | `{kind,targetId?,url?,title?}` |
| CRUD `/tags`, `/correspondents`, `/categories`; POST `/tags/{id}/merge` `{intoId,share?}`, same for correspondents without `share` | query `tenant` |
| GET, POST `/shares`; DELETE `/shares/{id}` | `{subject,subjectId,targetTenantId,permission}` |
| CRUD `/channels`; POST `/channels/{id}/test`; POST `/channels/{id}/scan` `{source:'platen'\|'adf',color:boolean,duplex:boolean}` | test → `{ok,detail}` |
| GET, POST `/pdf-passwords`; DELETE `/pdf-passwords/{id}` | `{tenantId,label,password,sender?}`, password never returned; a new one is tried at once on what waits |
| GET `/search?q=&…document filters` | → `{items:SearchHit[], interpreted:{from?,to?,phrases:string[]}, total, degraded:boolean}` |
| GET `/search/quick?q=` | → `{documents:Document[],tags:Tag[],correspondents:Correspondent[]}` max 5 each |
| GET, POST `/chats`; GET, PATCH, DELETE `/chats/{id}` | GET one → `Chat & {messages:ChatMessage[]}`; list query `q`. POST `{title?,tenantScope?,documentId?,mode?}`, `mode` is `read` if left out. PATCH `{title?,tenantScope?,mode?}`, also while an answer is written |
| POST `/chats/{id}/messages` `{content}` | SSE response, below |
| POST `/chats/{id}/actions/{actionId}` `{confirm:boolean}` | → `ChatMessage` with the new state, also if the action failed. 409 if it is not `open` any more |
| POST `/chats/{id}/actions/{actionId}/undo` | → `ChatMessage`. 409 without `canUndo` |
| GET `/deadlines?from=&to=&done=`; POST `/deadlines` `{documentId,date,note}`; PATCH `/deadlines/{id}` `{done}` | |
| GET, POST `/calendar-token`; POST `/calendar-token/enable` | → `{url,off}`, `off` after a restore until `/enable`; absolute GET `/calendar/{token}.ics` |
| GET `/stats?from=&to=&tenant=&own=` | → `{documentsPerMonth:{month,count}[],spendByCategory:{categoryName,key,total,currency}[],spendByCorrespondent:[],spendPerMonth:{month,total,currency}[],bySource:{kind,count}[],processing:{queued,dead},ai:{month,provider,model,tokens,pages,cost}[]}` |
| GET `/me/ai` | → `MyAi`: own cost of this month, cap, and what stops AI |
| POST `/me/ai/own/models`, `/me/ai/own/test` `{kind:'hetzner'\|'other', baseUrl?, key?, scanKey?, modelChat?, modelExtract?}` | → `{items:string[], problem?}`; → `{usable, items:{what:'chat'\|'tools'\|'structured'\|'meaning'\|'scans', ok, problem?}[]}`. Without `key` the stored one, only for the same address. Sends invented sentences |
| PUT, PATCH, DELETE `/me/ai/own` | PUT takes the same, tests and stores it, or 422 `ai_not_usable`. PATCH `{cap:number\|null}`. All → `MyAi` |
| PATCH `/me/ai/tenants/{id}` `{goes?:'mine'\|'installation', others?:boolean}` | admins of the tenant: whose AI gets its documents, and whether the own AI of others may read what is shared → `MyAi`. Its `tenants[]` say where documents go (`goes`, `owner`, `kind`, `baseUrl`) and who has decided it (`setBy`, `setByMe`, `setAt`) |
| GET, PATCH `/admin/ai`; PUT `/admin/ai/users/{id}` | instance admin only. PATCH `{newUsersAllowed?, ownAllowed?, userCap?, totalCap?}`, null: no cap. `totalCapChosen` is false until somebody has set `totalCap`; `lapsed`: allowed, but it rests until the next login. PUT `{allowed?, capMode?: 'default'\|'none'\|'own', cap?}`. Both → `AiCosts` |
| GET `/tips`; POST `/tips/{key}/dismiss` | → `{items:Tip[]}` |
| GET `/jobs?state=`; POST `/jobs/{id}/retry` | own tenants only |
| GET, POST, DELETE `/push/subscriptions` | browser `PushSubscription` JSON |
| GET, POST `/webhooks`; DELETE `/webhooks/{id}`; POST `/webhooks/{id}/enable`; GET, PUT `/integrations/firefly?tenant=` | per tenant |
| POST `/exports` `{tenantId,format:'zip'\|'tar'\|'iso',volumeSize?,byYear?}`; GET `/exports`; GET `/exports/{id}/volumes/{n}` | background job |
| GET, POST `/admin/users`; PATCH `/admin/users/{id}`; GET `/admin/status` | instance admin only. An `AdminUser` has `waitingSince` while nobody has let the person in, `byGroup` if the sign-on service decides about that, `aiAllowed`, and `signInBy` if they have to sign in again until then. PATCH takes any of `name, password, isAdmin, disabled, aiAllowed, waiting`: `disabled:false` lets somebody in, `disabled:true` refuses or blocks and ends the sessions, `waiting:true` undoes a refusal. 409 if a group of the sign-on service decides |
| GET, PATCH `/admin/access` | `{newAccounts:'wait'\|'start', approvedGroup:string, aiGroup:string}`; PATCH takes `newAccounts`, 409 with a configured group. Instance admin only |
| POST `/mcp` (absolute `/mcp`), GET, POST `/api-tokens`, DELETE `/api-tokens/{id}`, POST `/api-tokens/{id}/enable` | read-only MCP tools; bearer token made by hand or of a connected app. Tokens made by hand take an optional `expiresAt`, and are `off` after a restore until `/enable` |
| GET `/oauth/request?request=`; POST `/oauth/consent` `{request, allow, tenants:string[]\|null}` | for the page `/mcp/connect`, see [Connected apps](#connected-apps). 404 with `MCP_OAUTH=false` |
| GET `/connected-apps`; DELETE `/connected-apps/{id}` | own ones: `{id,name,host,tenants:string[]\|null,connectedAt,lastUsedAt}`; `tenants:null` means all |
| absolute `/healthz`, `/readyz`; `/metrics` on its own listener | |

## SSE

`GET /events`: events `document` `{id,status,step}`, `inbox` `{count}`, `job` `{id,state}`, `deadline`, `ping` every 25 s.

`POST /chats/{id}/messages`: `delta` `{text}`, `tool` `{name,summary}`, `citations` `{items}`, `action` `{action:ChatAction}`, `done` `{message}`, `error` `{code}`. `ping` every 15 seconds; clients ignore events they do not know.

An answer can have several `action` events, each sent when the action is proposed or has ended. One with an `id` that came before replaces it.

### Changes by the assistant

The mode of a chat says what Fips may do. Only the person sets it, and it is checked at the moment of each change.

| `mode` | at once | proposed, with state `open` |
|---|---|---|
| `read` | nothing | nothing |
| `ask` | nothing | every change |
| `edit` | small changes to at most 20 own documents that can be undone | everything else |
| `auto` | everything else | what others get to see, what the AI may read, and what nothing brings back |

- `kind` is the tool and `op` what exactly it does: `change_documents` (`edit`, `tag`), `change_values` (`values`), `file_documents` (`file`, `unfile`), `remove_documents` (`trash`, `restore`, `delete`), `share_documents` (`share`, `permission`, `unshare`, `move`, `handover`, `withdraw`), `process_documents` (`read_again`, `ai_off`), `arrange_pages` (`merge`, `split`, `pages`, `apart`), `answer_proposal` (`duplicate_merge`, `duplicate_refuse`, `duplicate_separate`, `stack_join`, `stack_refuse`, `stack_undo`, `handover_accept`, `handover_decline`), `set_reminder` (`create`, `change`, `done`, `reopen`, `delete`), `link_documents` (`link`, `unlink`). Old chats also have `tag_document` and `create_reminder`, with an empty `op`.
- `summary` says in the language of the person everything that happens. `documents` are the first five, without those that the person cannot open; `count` is the number of all.
- `actions` stand at the answer, or at the question as long as it has none. A new answer to the same question drops the open ones and keeps the others.
- A confirmed action is planned again. If it would reach further or concern others than the person has agreed to, it becomes `failed` with `error:'changed'`. New titles do not matter; the `summary` is then written anew.
- `documents` are the first few, with `ask` all of them. `summary` is empty if one of the documents is deleted or no longer shared.
- `undone` with `error` means that a part stayed as it was, because it had changed since.
- `failed` names single documents that stayed as they were; the action can still be `done`. A `failed` action with `canUndo` has done a part of its work. An undo that does not work puts back the state from before and sets `error`.
- `running` and `undoing` in a loaded chat, if nothing follows: nobody knows how it ended.

## Shared vocabulary

The UI has texts for exactly these values; add new ones on both sides.

- `status=inbox` also returns `processing` documents.
- Tip keys: `deadlines_week`, `missing_attachment` (param `count`), `share_suggested` (`title`, `name`), `handover_waiting` (`count`), `inbox_waiting` (`count`), `channel_error` (`name`), `archive_managed` (`names`): others are in the archive that belongs to the person, `channel_login` (`name`): the sign-in to a mailbox has ended or is refused, its link is the page of the channel, `duplicates_found` (`count`).
- Processing steps: `process decrypt ocr classify embed`. Errors: `pdf_encrypted pdf_broken empty unsupported ai_unavailable ai_not_allowed ai_cap ocr_failed processing_failed too_demanding pages_left left_encrypted left_limit left_broken left_unsupported left_office`. With `left_…` the document is a mail or archive that was kept, with links to what came out of it, because a part could not be taken out; its text names the parts.
- Suggestion reasons: `named_person`, `low_confidence`, `tag_shares`, `other_channel`, `new_owner` (a tag or way in of the new owner is shared), `duplicate` (its duplicate is shared with them).
- History actions: `created filed unfiled updated trashed restored moved shared unshared facts_changed pages_changed policy_changed handover_offered handover_accepted handover_declined reprocessed origin_added unlocked duplicate_of has_duplicate no_duplicate`.
- Push payload, rendered by the server in the user's language: `{title, body, url, tag}`.
- Firefly settings: `{enabled, baseUrl, token?, hasToken}`. Webhook: `{id, tenantId, url, enabled, lastStatus, lastAt}`, `secret` only in the create response.
- The server answers `POST /share-target` with a redirect to `/upload` when no service worker handled it, and sends `Cache-Control: no-cache` for `sw.js`, `index.html`, `theme.js` and the manifest.

## Protected files

- An original with a password, or one that must not be printed or copied, stays as it came. aktenfuchs makes a copy without that and stores it as `archive`. `files[]` has `protection` (`password` or `restricted`) on such an original, and `own: true` on every `archive` that was made here and is not the original itself.
- A new owner. If somebody can read there who could not before, the mail that a document came with stays behind: its text, sender, subject and link. `withMail: true` passes it on. When the document comes back, so does the mail, and undoing a move sends `withMail: true`. A document that is a mail itself always goes as a whole. An archive with `aiPolicyDefault: 'none'` makes the document `none`. Tags that share at the new owner come as suggestions, and an accepted document is in the inbox.
- Filing never shares: a suggested tag that would let others see the document stays a suggestion. Setting it with `tagIds` or `addTagIds` does share.
- Merging tags that would show documents to more people is 409 `would_share` with `fields.with` (names) and `fields.documents` (number), until it comes with `share: true`.
- PATCH `/tenants/{id}` with `aiPolicyDefault: 'none'` and PATCH `/channels/{id}` with `aiPolicy: 'none'` also cover documents that still wait for the AI; with `aiExisting: true` all that are there. The first 200 change at once, the rest in a job.
- Recipients get only the newest version of each file, and no `original` once pages were changed: it holds what the owner has taken out. `content/file` gives them the copy then.
- `content/file` is what people want to have: the copy if the original is protected, otherwise the original. `content/original` is always the original.
- `POST /documents/{id}/unlock` is for documents with `pdf_encrypted` or `left_encrypted`, by an owner. 422 `fields.password: wrong` if the password does not fit, 409 if the document does not wait for one. `others` counts further waiting documents of the same owner that it opened. The password is only stored with `remember`, sealed.
- `sender` of a stored password is an address or `@domain`: it is only tried on what came with mails from there, before the others.
- ZIP files with the old encryption or AES open with a password like PDFs do, and their files become documents with the AI policy of the mail or archive. Files of Word, Excel, PowerPoint and LibreOffice with a password cannot be opened: an upload answers `office_encrypted`, a mail is kept with `left_office`.
- Exports have the copy next to the other documents and the original in `details/…/original-Passwort.pdf` (or `original-gesperrt.pdf`).

## Additions after the settings pages

- **Channel config** keys: smtp `address, allowedSenders[], password`, read-only `smtpHost, smtpPort, smtpSecurity: 'tls'|'starttls'|'none', username` (the full address); imap `host, port, username, password, folder, keyword, moveTo, sinceDays, choose` (makes a list to choose from instead of taking every mail, see below; without `keyword` nothing is marked then); jmap `url, username, password, folder, keyword, moveTo, sinceDays, choose`, where with `choose` the folder `*` means all folders but drafts, sent mails, junk and trash with what is in them; watch `path` (relative to the configured watch root, never outside it); escl `url, certSha256` (the pinned certificate; clear it to accept a new one). Without `allowLocal` only the public internet and what the operator lists in `CHANNEL_ALLOW` can be reached. It stands for a device or server in our own network, only an instance admin may set it (403), and it goes away when anybody else changes `host`, `port` or `url`. This machine, link-local and metadata addresses and `OUTBOUND_DENY` stay closed even then. A refused address and an unknown name get the same answer. `keyword` marks fetched mails, `moveTo` moves them instead. `password` is write-only, `hasPassword` tells if one is set, and leaving it out keeps the old one.
- An smtp channel needs a password or at least one allowed sender, otherwise 422 with `fields.password`. A new one without `password` in the request gets one from the server; `generatePassword: true` makes a new one later. `config.password` is in the answer to that request and in no other. `"password": ""` means none, only allowed senders. Own ones need 12 characters, otherwise `fields.password: too_short`.
- `Me.features.mail`: mail can arrive at smtp channels. If it is false, creating one is 422 with `fields.kind: no_receiver`, and existing ones receive nothing. `GET /channels/guide` → `docs/scan-to-mail.md` as text.
- The server adds a random part to a new or changed smtp `address` (`anna@…` becomes `anna-k7m2xq@…`); read it from the answer. An address never goes to another owner, also after its channel is deleted.
- Only instance admins create `watch` channels or change `path` (403). Admins of the owner may rename them, switch them off and delete them.
- `/channels/{id}/test` and `/scan` answer 429 after 10 calls a minute per user, creating and changing `config` after 30. `/scan` answers 409 with the reason of the device in `message`.
- POST `/categories/{id}/merge` `{intoId}`. PATCH `/shares/{id}` `{permission}`.
- DELETE `/shares/{id}` also works for editors of the target, who then no longer see it (in a group: nobody of the group). The owner finds it in the history. Changing the permission is for the owner only.
- New shares, invitations and offers together: 200 per person and hour. A `bulk` call that shares counts apart from that, as one however many documents it has: 100 calls per hour. After that 429 `rate_limited`. A change that collides with another one at the same moment is 409 `conflict` and can be tried again.
- GET `/documents` and `/search` also take `source` (a `source.kind`) and `own=1`.
- GET `/stats` rows of `spendByCategory` and `spendByCorrespondent` carry `id` (null if several or none). AI cost is in EUR (Mistral list prices in USD are converted with a configurable rate).
- GET `/deadlines` takes `tenant`. Manual reminders: PATCH `/deadlines/{id}` also `{date?,note?,was?}`, where `was:{done?,date?,note?}` is what the sender saw: if it is something else by now, the answer is 409 with the field and `changed`, and nothing is written; DELETE `/deadlines/{id}`; both 409 for derived ones.
- Export `volumeSize` is the largest size of a part in bytes, without it there is one part (ISO: the size of a DVD). `byYear` starts a new part for each year. Every part is complete in itself; its `fromYear` and `toYear` are the years of the documents in it, or null.
- Mailboxes. First `POST /mailboxes/login` or `/sign-in`, then folders and preview, then `POST /channels` with `login`. A login belongs to one user, ends after 40 minutes and makes one channel.
  - `GET /mailboxes` → `{signIn:{google:boolean;microsoft:boolean};server?:{host;name}}`; `server` is the mail server of this instance (`MAIL_SERVER`), for `POST /mailboxes/sign-in` with `auth: 'server'`. `GET /mailboxes/guide` → `docs/mailboxes.md` as text, with the address of this instance.
  - `POST /mailboxes/find` `{address}` → `{provider;host?;port?;own:boolean}`. `provider` is `gmail`, `outlook`, `icloud`, `gmx`, `webde`, `tonline`, `yahoo`, `mailboxorg`, `posteo`, `fastmail`, `other` (only the server is known) or empty. `own`: the address has its own domain.
  - `POST /mailboxes/login` `{provider;kind?;config}` → `{id;kind;provider;username;auth?}`, or `{problem;detail}` without `id` when the mail server refuses. `config` is that of a channel; except for `other` only `username` and `password` count.
  - `POST /mailboxes/sign-in` `{auth:'google'|'microsoft'|'server';address?;channelId?}` → `{url}` to send the browser to. It comes back to `/settings/channels/new` or `/settings/channels/{channelId}` with `?login=<id>` or `?signin=<reason>`, and `auth`. Reasons: `cancelled`, `late`, `scope`, `mailbox`, `operator`, `policy`, `failed`. 409 if the provider is not set up.
  - `POST /mailboxes/server` `{address?;host?;certSha256?;allowLocal?}` → `{host}`: the mail server at which the person can sign in, empty if there is none. `host` may have a port and goes before `address`. Then `POST /mailboxes/sign-in` with `auth: 'server'` and the same `host`, `certSha256` and `allowLocal`, or only with `channelId`. `allowLocal` is for instance admins (403).
  - `GET /mailboxes/client`, without a login: who this instance is, for mail servers (OAuth Client ID Metadata Document).
  - Such a login opens several mailboxes: `GET /mailboxes/{id}/accounts` → list of `{id;name;main:boolean}`. `POST /mailboxes/{id}/channels` `{accounts:{id;tenantId;name?}[]}` makes a jmap channel of each, all or none, and ends the login → 201 with the list of channels. They have `choose` and the folder `*`, so the mails of all folders are only listed. A mailbox that the person has connected already → 409. `POST /channels` does not take such a login. To sign in again, `PATCH /channels/{id}` with `login` as usual; the other channels of the same sign-in work again too.
  - `GET /mailboxes/{id}`; `GET /mailboxes/{id}/folders` → list of `{name;mails:number|null;role?}`; `POST` there `{name}` creates one; `POST /mailboxes/{id}/preview` `{folder;sinceDays}` → `{mails;withAttachments;more}`. The folder routes are there for `/channels/{id}/folders` as well.
  - `POST /channels` takes `login` instead of server, user name and password. `PATCH /channels/{id}` with `login` signs in again; another mailbox is 422 with `fields.login: other_mailbox`.
  - `Channel.mine` is false for a mailbox that somebody else has signed in to. Folders, `config` and password are 403 then; name, rules, switching off and deleting stay open to all admins of the archive. `PATCH` with a `login` of one's own makes it one's own, and a list to choose from starts anew. When the person is no admin of the archive any more or is blocked, the server forgets the login.
  - `config.auth` (`google`, `microsoft`, `server`), `config.accountId` (the mailbox at a JMAP server) and `config.provider` are read-only. With `auth`, server and user name cannot change.
  - `Channel.problem` and `problem` of a test name what is wrong: `login_expired` (sign in again), `login_refused` (password), `mailbox_refused` (signed in, but the mail server says no), `operator`, `folder`. 409 answers of the folder routes have it in `fields.problem`.
  - Choosing mails, for an imap or jmap channel with `config.choose`. Only the person who signed in to the mailbox sees the list, everybody else gets 404, other channels 409. Each mail is `take`, `leave` or `unsure`, and `reason` says why: `you` (decided one by one), `sender` (a rule), `sign` (subject and attachments), `model` (the AI, see `verdict`: `bill`, `contract`, `document`, `nothing`, `unsure`), `open` or `held` (it would fit, but the person does not want one of the companies that write from this address, and the AI has not read yet whose mail it is). The list holds sender, subject, date and names of attachments, never the text. "All mail" also holds what people have sent: with a file or a telling subject such a mail is `open`, otherwise `leave`.
    - `GET /channels/{id}/mails/summary` → `{mine;total;take;unsure;leave;waiting;taken;failed;senders;listedTo;listed;since;open;judging;sifting;unsifted;noAi;waits;unsearched;batches:{id;mails;last}[]}`. `take`, `unsure` and `leave` count what is not ordered. `since`: from then on new mails that fit come by themselves. The first `take` sets it, and `autoFile` of the channel from `off` to `always`. `waits` is why the AI judges nothing at the moment (`ai_cap`, …). `unsearched` counts mails in `leave` in the text of which the mail server has not searched yet; it is asked again with every poll.
    - `GET /channels/{id}/mails?choice&sender&q&limit&cursor` → page of `{key;sender;senderName;subject;sentAt;files[];choice;reason;verdict;ordered;takenAt;problem}`. `choice` is one of the three, `waiting`, `taken` or `failed`. `GET …/mails/senders?choice&q` → the 500 companies with the most such mails, `{sender;senderName;address;addresses;rule;take;unsure;leave;taken;latest;subjects[]}`. `sender` is the company as the AI has read it (its key, `hetzner`), or the address as long as there is none; the filter and a rule take the same. The rule of a company comes before that of an address. `always` holds for the addresses that the company has at that time, `never` for later ones too. 409 if the company has no mails any more.
    - `POST …/mails/decide` `{keys[];decision:'take'|'leave'|null}`, at most 500. `POST …/mails/rule` `{sender;action:'always'|'never'|null;dryRun?}` → `{more;fewer}`, the mails that come or no longer come.
    - `GET …/mails/look?key=` fetches a listed mail from the mailbox, stores nothing and answers `{from;to;text;files:{name;size;show:'pdf'|'image'|''}[]}` with plain text, `GET …/mails/look/{n}?key=` one of its files. `POST …/mails/judge` `{on;senders?}` allows the AI to look at what is `open`, one mail per request: sender, subject, names of attachments and the first 1,500 visible characters. It also reads the company of each sender of mails that fit or stay unclear, from address, name and up to three subjects. With `senders` it also looks for something worth keeping in `leave`: mails that say in their head that they are from a list stay out, about each other sender it is asked once, with up to 15 subjects, and the mails of those that write more than advertising or private chat become `open`. `unsifted` counts the senders that are left. `on: false` ends both. Never for a channel or archive without AI.
    - `POST …/mails/take` → `{batch;mails}` orders all that fit. Their documents are filed at once. `POST …/mails/undo` `{batch}` → `{documents}` puts them into the trash and the mails back on the list. What another taken mail holds as well stays, and what is still being fetched does not come. Both note the whole order at once, answer after 10 seconds at the latest with the expected numbers, and the worker does the rest, also after a restart. An order can be undone, and what is being undone ordered again, at any moment.
  - `/mailboxes/login` and `/sign-in` count like tests (10 a minute per user), the others 40.
- SSE event `channel` `{id}` after a change of status. SSE event `membership` after joins, leaves, handovers and shares of tags or channels: reload everything.
- Tip links: `/settings/people` handovers, `/settings/channels`, `/settings/sharing`, `/settings/jobs`.

## Additions after the search and chat pages

- GET `/search`: explicit `from`/`to` win over a period in the text; `interpreted.periodText` is the recognized wording (`"letztes Jahr"`), and `noPeriod=1` switches recognition off (the user removed the chip). It pages with `cursor` and `nextCursor`; the ranking is computed for the best 500 documents.
- Search result `degradedReason`: `'not_configured'|'provider'|'ai_not_allowed'|'ai_cap'|'ai_own'|'no_meaning'|null`.
- Chat: when the client disconnects or stops, the server stores the partial answer with `stopped:true` on the `ChatMessage`. POST `/chats/{id}/regenerate` replaces the last answer and streams like `/messages`; 409 for a chat without a question. Turns of one chat run one after the other; a question waits up to 45 s for the answer before it, then 409. A person gets two answers at a time, a third waits 10 s, then 429. A stopped answer may also arrive as `done` with `stopped:true`; the stream error `conflict` means that another server took over the turn.
- Bulk `share` also returns `shareIds: string[]`, so that undo can revoke them. Bulk has the action `deletePermanently`, from the trash only.
- `correspondent` and `category` filters take ids. For results across owners the server also includes entries with the same name in other readable tenants.
- Tip keys `share_suggested` and `channel_error` need UI texts.

## Additions for Firefly suggestions, webhooks and push

- Firefly III is only read. A filed invoice is matched by amount, currency, days and counterparty (IBAN and invoice number help), and open ones of the last 120 days twice a day. A clear match becomes a `firefly` link by itself. The others wait here, for editors of the owner:
  - GET `/integrations/firefly/suggestions?tenant=&document=` → `{items:FireflySuggestion[], total}`, best first per document
  - POST `/integrations/firefly/suggestions/{id}/accept` → 204, adds the link and drops the other suggestions of the document; POST `…/{id}/dismiss` → 204, not suggested again
  - `type FireflySuggestion = { id:string; documentId:string; documentTitle:string; transactionId:string; title:string; counterparty:string; amount:string; currency:string; date:string; confidence:number; url:string }`
- PUT `/integrations/firefly`: a new server (`baseUrl` with another origin) needs its token again, else 422 with `fields.token`.
- Addresses of webhooks and Firefly must be public, `https` and on port 443 or 8443, unless `AKTENFUCHS_ALLOW_PRIVATE_HOOKS` is set. Networks in `AKTENFUCHS_OUTBOUND_DENY` are closed in any case. Reasons in `fields.url` / `fields.baseUrl`: `https_required`, `private_address`, `port_not_allowed`, `invalid`. An archive has at most 10 webhooks, the next one is `fields.url: too_many`. One with `enabled:false` lost the person who answers for it, or was switched off by a restore; `/enable` makes the caller the one who answers for it.
- Webhooks and the Firefly settings have `createdBy: {id,name}|null`: who made the webhook, or entered the token. `name` is empty for a disabled user. When this person no longer manages the tenant, the webhook or integration gets `enabled:false`, the token is forgotten, and the other admins get a push message. A webhook cannot be switched on again, make a new one; Firefly needs its token again.
- History of the tenant: `webhook_created`, `webhook_deleted`, `webhook_disabled` with `{id}`; `integration_changed` with `{kind,enabled,newToken}`, `integration_disabled` with `{kind}`. No addresses, since all members may read it.
- One look at Firefly III may take a minute, 10,000 transactions and 32 MiB. If that is not enough, nothing is linked. After a slow answer the next filed invoice waits.
- `firefly` links of a document are only shown to the owner's side.
- GET `/push/subscriptions` → `{items:[{endpoint}]}`, only the caller's. POST with an endpoint that somebody else has registered moves it to the caller: same browser, other person. DELETE with an endpoint that is not the caller's changes nothing and is 204 too.
- POST `/push/subscriptions` takes only the push services of Google, Mozilla, Apple and Microsoft, else 422 with `fields.endpoint`. A user has 20 devices; for a new one, the one goes that was not used for the longest time.
- A webhook gets `POST {event:"document.filed", delivery, at, document:{id,tenantId,title,docDate,correspondent,category,aiPolicy,tags,facts,url}}`. Header `Aktenfuchs-Signature: t=<unix time>,v1=<hex HMAC-SHA256 of "<t>.<body>" with the secret>`; compare it and refuse old times. `Aktenfuchs-Delivery` stays the same when a delivery is tried again. Redirects are not followed; 408, 409, 425, 429 and 5xx are tried again. Documents that file themselves after an import, or after an order of mails that were in the mailbox before it was connected, are not sent.
- Push texts never name a document. Reminders go out between 8 and 20 h of the server's time zone (`TZ`): bills 3 days, notice periods 14 days, warranties 30 days ahead, own reminders on the day.
- GET `/deadlines` returns up to 1000 entries at once. `cancel_by` needs a date in the document, or the end of the contract together with the notice period.
- GET `/calendar-token` is 404 until POST has made one; POST again replaces it.
- GET `/stats`: rows without category or correspondent have the name `–` and `id:null`. `ai` covers the tenants the user manages.
- Tip `deadlines_week` has the param `count` as well.

## Additions for the statistics

Each number is about what the caller may see at this moment. All routes take `from`, `to`, `tenant` and `own` like GET `/stats`, whose `ai` no longer has what other people asked or searched, also not for managers of a tenant.

- GET `/stats/spending` → `{compared: {from,to,beforeFrom,beforeTo}|null, totals: {currency,total,before,count,beforeCount}[], months, categories, correspondents: {id,name,key?,total,before,currency}[], recurring: RecurringCost[]}`. `before` is the same span a year earlier. The later span ends today at the latest, and so does the earlier one a year ago. `compared` is null, and the lists are empty, for more than a year, for the future and without a period. `name` of a month is `YYYY-MM` of the later year.
  - `type RecurringCost = { correspondentId:string|null; name:string; categoryName?:string; categoryKey:string|null; every:'month'|'quarter'|'half_year'|'year'; amount:string; currency:string; perYear:string; varies:boolean; first:string; last:string; count:number; before?:string; since:string|null }`. Found in the bills of the last 26 months, whatever the period, and only as long as they keep coming. `perYear` is an estimate: the last amount, or the average if it `varies`. `before` is the amount until `since`.
- GET `/stats/filing` → `{filed,waitSeconds,recognized,corrected,deadlinesMet,deadlinesLate,deadlinesOpen, inbox,oldestInbox,sharedWithMe:{tenantId,name,count}[],sharedByMe,sharedTo:{tenantId,name,count}[],storage:{tenantId,bytes}[]}`. The first four are about documents that the caller has filed by hand in the period and that are still filed; `waitSeconds` is the median. Deadlines are those that are over, without warranties, without bills that were old when they were imported, and without those of another person with a login. From `inbox` on it is the state of now. `storage` has the files of documents, with previews and trash, but no exports: they would show what another member does.
- GET `/stats/fips` → `{questions,chats,documents,cost}`, only about the caller, for all owners. Deleted chats do not count. `cost` is an estimate in EUR for questions and search by meaning. Searches are not counted, because nothing records them.
- GET `/stats/documents?list=` → `{items:{id,title,tenantId,date,size}[],total}`, at most 200: the documents behind a number. `list`: `filed`, `corrected`, `late`, `open`, `read` (by Fips for the caller), `largest`.

## Additions for backups

For instance admins only, others get 403. The answers have sizes, numbers and times, never names or contents of what others own. Nothing here can read a backup: that takes a recovery key and the program [aktenfuchs-backup](backup.md#get-documents-out-of-a-backup), or a page that talks to the bucket itself.

- GET `/admin/backup` → `{notice: ''|'restored'|'none'|'late'|'problem', keys: RecoveryKey[], ready: boolean, expected: boolean, targets: BackupTarget[], restored: {snapshot, to, restoredAt, resumedAt|null}|null}`. `ready`: two keys were typed in again; before that no backup is made. `expected`: somebody has set up a backup, so a missing target is an alarm; only the command `aktenfuchs backup end` ends it. `notice` is what an administrator has to hear: `none` (no target, and nobody ran `backup end`), `late` (no snapshot for 36 hours), `problem`, `restored` (still paused).
- GET `/admin/backup/restored` → `{to, people:{name,email,admin,blocked}[], members:{archive,name,role,pending}[], shares:{from,to,documents,groups}[]}`, who has access after a restore; 404 if there was none. It names people and archives, never documents or tags.
  - `type RecoveryKey = { id:string; name:string; createdAt:string; confirmedAt:string|null }`
  - `type BackupTarget = { id; name; place:{endpoint,region,bucket,prefix,virtualHost,private?}; enabled; allowUnlocked; lockDays; yearLockDays:number|null; keepDaily; keepWeekly; keepMonthly; hour; createdAt; test:BackupTest|null; protected:boolean; settled:boolean; shortestLock:string|null; running:boolean; progress:{phase,done,total,at}|null; lastOkAt; lastError; lastErrorAt; nextTryAt; checkedAt; provedAt; problems:{check,detail}[]; settings:{versioning,objectLock,cleanupDays,deletesVisible}|null; requested:boolean; snapshots:number; bytes:number }`. Times and `lastError` can be null. `settled` is false until the test was repeated some time after the setup; do not call a target safe before. `phase`: `files`, `tables`, `upload`, `archive`, `finish`, `check`. `check`: `missing`, `hidden`, `changed`, `lock`, `settings`, `unusual`. The access key is in no answer. `settings` is how the bucket was set up when somebody last took that as right; a value that the access key may not read is null, and `cleanupDays: 0` means that no rule deletes old versions. `requested`: somebody wants a snapshot, and no worker has started it yet.
  - `type BackupTest = { at; works; locks; holds; extends; deletes:boolean; unclear?:true; findings:{what,ok,detail?}[] }`. `what`: `store`, `lock`, `delete`, `shorten`, `weaken`, `overwrite`, `hide`, `parts`, `extend`. `holds` (and `protected` of the target) is about what is locked. With `deletes` the access key of the server can delete at once what has no lock or an ended one, so show `shortestLock`, the end of the shortest lock of everything needed, next to it.
- POST `/admin/backup/keys` `{names:string[], existingKey?, publicKeys?:string[]}` → 201 `{keys:(RecoveryKey & {text?})[]}` with `Cache-Control: no-store`. **`text` is in this answer and in no other.** Do not store it in the browser. It fits into the alphanumeric mode of a QR code. The first call needs two names, a later one `existingKey`, which opens the older snapshots for the new keys. Without knowing one, keys can only be added with a command on the server. With `publicKeys`, the public halves from `aktenfuchs-backup key` in the order of the names, the server makes no keys, `text` is missing and the keys count as confirmed. 422 has the field in `fields` and a sentence in `message`.
- POST `/admin/backup/keys/{id}/confirm` `{key}` → 204, after somebody typed or scanned it again. 422 for another key; the message names the group with a mistake.
- DELETE `/admin/backup/keys/{id}` → 204; 409 if fewer than two confirmed keys would be left. Older snapshots stay readable for this key; say so.
- DELETE `/admin/backup/keys` → 204. Forgets recovery keys that never came into use, so that a setup that was left can start over. 409 as soon as two were typed in again or anything was stored: from then on only a recovery key can add others.
- POST `/admin/backup/targets` `{name, place:{endpoint,region,bucket,prefix?,virtualHost?}, accessKeyId, secretAccessKey, allowUnlocked?, lockDays?, yearLockDays?, keepDaily?, keepWeekly?, keepMonthly?, hour?, cleanupDays?}` → 201 `BackupTarget`. It tests the target, which takes some seconds. `cleanupDays` (30 or more) sets the lifecycle rule of the bucket; 422 if it has rules of somebody else. The reason in `fields` is `https_required`, `private_address`, `unreachable`, `wrong_region`, `no_bucket` or `invalid` for `place`, `wrong_access` or `denied` for `accessKeyId`, and `foreign_rules` or `denied` for `cleanupDays`. `place.private` is 422: only the operator can allow private networks, on the command line. A target with `protected:false` is stored, but not used without `allowUnlocked`.
- PATCH `/admin/backup/targets/{id}` with any of `name, enabled, allowUnlocked, lockDays, yearLockDays, keepDaily, keepWeekly, keepMonthly, hour`, `cleanupDays` (as above, for a target that is there already), or `accessKeyId` and `secretAccessKey` together → 204. The place cannot change. A shorter `lockDays` counts for new locks only.
- DELETE `/admin/backup/targets/{id}` → 204. Forgets the target; what is stored stays there.
- POST `/admin/backup/targets/{id}/test` → `BackupTest`. Also takes the settings of the bucket as they are now as right. 422 with `unreachable` for `place` if the store does not answer; the last result then stays.
- POST `/admin/backup/targets/{id}/run` → 202. A worker starts within a minute.
- GET `/admin/backup/targets/{id}/snapshots` → `{items:{id,createdAt,yearly,bytes,addedBytes,documents,files,damaged,unusual:string|null,bad,lockedUntil,checkedAt,provedAt}[]}`, newest first.
- POST `/admin/backup/targets/{id}/sheet` `{accessKeyId, secretAccessKey}` → `{place}` with `Cache-Control: no-store`: the text of the second QR code of the recovery sheet. The access key must only be able to read, otherwise 422 with the reason `can_write`; it is not stored.
- POST `/admin/backup/proof` `{code}` → 204, or 422 with `fields.code`. The code is inside every snapshot.
- POST `/admin/backup/resume` → 204. Ends the pause after a restore.

## Connected apps

aktenfuchs is the OAuth 2.1 authorization server of its own `/mcp`. These paths are absolute, public and answer in the forms of the standards, not in the error form above. Everything else below `/.well-known/` is 404.

| Path | |
|---|---|
| GET `/.well-known/oauth-protected-resource`, also with `/mcp` | RFC 9728 |
| GET `/.well-known/oauth-authorization-server`, `/.well-known/openid-configuration`, also with `/mcp` | RFC 8414 |
| GET `/mcp/authorize` | only `response_type=code` with `code_challenge_method=S256`. Leads to the page `/mcp/connect?request=<word>` |
| POST `/mcp/token` | form; `authorization_code`, `refresh_token`. Public clients only, without a secret |
| POST `/mcp/register` | RFC 7591, JSON. [Limited](operations.md) per address; an app nobody allows is forgotten after a day |
| POST `/mcp/revoke` | RFC 7009 |

- A `client_id` is one from `/mcp/register` or the `https` address of a client ID metadata document.
- Redirect addresses must match exactly; only the port of `localhost`, `127.0.0.1` and `[::1]` is free. `https` or the scheme of a program, never `http` to another machine.
- `resource` may be left out. If it is there, it must be `<BASE_URL>/mcp`.
- A renewal token is good for one use. The same request within a minute gets the same answer, for apps that lost it; later the connection ends.
- `GET /oauth/request` → `{app:{name,host,device,describedAt?}}`, or `{redirect}` with an error for the app. 400 `unknown_app`, `app_unreachable`, `bad_redirect`, `bad_app_request`. `name` is the app's own claim: always show `host`. `device`: a program on the device of the person.
- `POST /oauth/consent` → `{redirect}`, where the browser goes next. An empty `tenants` is 422, a body that is not `application/json` 415.
- `/mcp` only reads. Text from documents comes without links; `url` is ours. `shared_by_others` marks documents of others. `status` is `inbox`, `processing` or `filed`; as a filter `inbox` includes what is being processed. 429 with too many requests or wrong tokens, 413 above 2 MiB.
- `/mcp` speaks the protocol versions 2024-11-05 to 2025-11-25 and 2026-07-28.
