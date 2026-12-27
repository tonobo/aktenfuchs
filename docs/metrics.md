# Metrics

Every process answers `GET /metrics` on the metrics port (9090) in the format of Prometheus. How to run a monitor, and what the alerts want from you, is in [operations.md](operations.md#metrics). This is the list of everything there is.

## Rules

- **No content.** Labels hold ids and fixed words. Never names, addresses, titles, file names, search text or SQL.
- **People are ids.** Only metrics that begin with `user_` have the label `user`. They come from the database, for the `METRICS_USERS` (20) people with the highest values; the rest is `other`. `none` is what belongs to no person with a login: groups, businesses, children, deleted people. When somebody is deleted, their series end within ten minutes. `METRICS_USERS=0` leaves all of them out.
- **Two sources, two ways to add up.**

| Kind | Comes from | Use |
|---|---|---|
| C | counter in a process, starts again at 0 with it | `sum by (…) (rate(x[5m]))`, `sum by (…) (increase(x[1h]))` |
| H | histogram in a process | `histogram_quantile(0.95, sum by (le, …) (rate(x_bucket[5m])))` |
| S | summary in a process, without quantiles | `sum(rate(x_sum[5m])) / sum(rate(x_count[5m]))` |
| G | state of a process | `sum`, or as it says |
| D | the database, the same in every process | `max by (…) (x)`, **never** `sum` over processes |
| DC | a counter of Postgres | `max by (…) (rate(x[5m]))` |

  To add up a D metric over a label, take the maximum first: `sum(max by (status) (aktenfuchs_documents))`.
- **What must survive a restart comes from the database**, such as cost by user. It has the label `window`: `1d`, `7d`, `30d` up to now, and for AI also `month` (since the first of the month) and `total`. Windows overlap: always choose one.
- Existing names, labels and values stay. New values of a label may come.

Numbers from the database are read in groups. Each group has its own transaction and time limit, and its result is kept for a while (below). A scrape waits half a second at most, two for `queue`, and then serves what is there; the rest comes with the next one. So one slow query neither blocks the scrape nor takes other numbers along. A group that fails keeps its last result for 15 minutes and then disappears; `queue` disappears at once.

| Group | Read again after | Has |
|---|---|---|
| `queue` | 5 s | jobs, periodic tasks, channels |
| `activity` | 15 s | connections, locks, transactions |
| `documents` | 1 min | documents, inbox, files, connections to other systems |
| `backup` | 1 min | backups |
| `use` | 5 min | people, actions, recognition, sharing, exports |
| `postgres` | 5 min | sizes and statistics of tables and indexes |
| `ai` | 10 min | cost and tokens; reads all of `ai_usage` because of the window `total`, 1.5 s for 200,000 requests |

## Process and version

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_build_info` | G | `version`, `goversion` | always 1 | Which version runs, is a rollout complete? |
| `aktenfuchs_background_restarts_total` | C | `name` | background work that failed and was started again | Does something crash in circles? |
| `aktenfuchs_temp_bytes` | G | `state`: `free`, `total` | disk of the directory for temporary files; `min` over processes | Can uploads and PDF tools still write? |
| `aktenfuchs_metrics_group_up` | G | `group` | 1 if the group could be read the last time | Can I trust the numbers? |
| `aktenfuchs_metrics_group_age_seconds` | G | `group` | age of the numbers of a group | |
| `aktenfuchs_metrics_group_duration_seconds` | G | `group` | how long the last reading took | What does monitoring cost? |

The client library adds `go_*` (memory, garbage collection, goroutines) and `process_*` (CPU, memory, files, start time) without our prefix.

## Requests

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_http_requests_total` | C | `method`, `route`, `status` | requests; `route` is the pattern, not the path | How much is asked, what fails? |
| `aktenfuchs_http_request_duration_seconds` | H | `method`, `route` | time to answer, without event streams | Which routes are slow? |
| `aktenfuchs_http_requests_in_flight` | G | | requests being answered, without event streams | Does work pile up? |
| `aktenfuchs_http_panics_total` | C | | handlers that crashed | |
| `aktenfuchs_rate_limited_total` | C | `limit`: `user`, `address`, `login`, `chat`, `search`, `smtp` | requests turned down by a limit of our own | Do limits hit real people? |
| `aktenfuchs_event_streams` | G | | browsers that listen for changes | How many have the app open? |
| `aktenfuchs_event_streams_dropped_total` | C | | streams ended because the browser was too slow | |
| `aktenfuchs_events_total` | C | `type`: `document`, `job`, `deadline`, `channel`, `membership`, `other` | events that a web process has read; every one reads all | |

## Sign-in

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_logins_total` | C | `method`: `password`, `oidc`; `result`: `ok`, `refused`, `limited` | attempts to sign in | Do people get in? Is somebody guessing? |
| `aktenfuchs_login_failures_total` | C | | those that failed, in all | |
| `aktenfuchs_sessions` | D | | sign-ins that are still valid | |

## Use

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_users` | D | `state`: `active`, `disabled` | people with a login | |
| `aktenfuchs_tenants` | D | `kind`: `person`, `business`, `virtual` | owners of documents, and groups | |
| `aktenfuchs_active_users` | D | `activity`, `window`: `1d`, `7d`, `30d` | different people who did something. `activity`: `any`, `question`, `upload`, `file`, `edit`, `share`, `trash`, `search` | How many use it a day, week, month, and for what? |
| `aktenfuchs_actions` | D | `action`, `by`: `person`, `machine`; `window`: `1d`, `7d`, `30d` | entries of the history; `action` is one of the list below | What is done with it? |
| `aktenfuchs_user_actions` | D | `user`, `action`: `question`, `upload`, `file`, `edit`, `share`, `trash`; `window` | the same by person | Who uses it most? |
| `aktenfuchs_user_documents` | D | `user` | documents that belong to a person, without the trash | |
| `aktenfuchs_user_storage_bytes` | D | `user` | their files | Who needs the space? |
| `aktenfuchs_shares` | D | `subject`: `document`, `tag`, `channel` | shares in force | Is sharing used? |
| `aktenfuchs_handovers` | D | `state`: `open`, `accepted`, `declined`, `withdrawn` | documents offered to somebody else | |
| `aktenfuchs_deadlines` | D | `kind`: `due`, `cancel_by`, `warranty`, `reminder`; `state`: `open`, `overdue`, `done` | deadlines | |
| `aktenfuchs_exports` | D | `format`: `zip`, `tar`, `iso`; `state`: `queued`, `running`, `done`, `failed` | exports that are kept | |
| `aktenfuchs_export_bytes` | D | | their size | |
| `aktenfuchs_push_devices` | D | | devices that get notifications | |

`any` means: a session or an API token was used, or one of the actions happened. Sessions note their use once an hour and are gone after a sign-out, so somebody who only looked at something and then signed out is missing. `search` counts people whose search asked the provider for its meaning. Whoever deletes a chat takes its questions out of these numbers.

Actions: `created`, `filed`, `unfiled`, `updated`, `trashed`, `restored`, `deleted`, `moved`, `shared`, `unshared`, `facts_changed`, `pages_changed`, `policy_changed`, `handover_offered`, `handover_accepted`, `handover_declined`, `reprocessed`, `origin_added`, and those about tenants and settings: `tenant_…`, `member_…`, `webhook_…`, `integration_…`, `pdf_password_…`.

## Documents and recognition

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_documents` | D | `status`: `processing`, `inbox`, `filed`, `trashed` | documents | How much is there? |
| `aktenfuchs_documents_by_source` | D | `source`: a source kind of [api.md](api.md) | those outside the trash | How do documents arrive? |
| `aktenfuchs_documents_by_policy` | D | `policy`: `standard`, `none` | those outside the trash, `none`: not for the AI | |
| `aktenfuchs_document_pages` | D | | their pages | |
| `aktenfuchs_documents_with_problem` | D | `problem`: a problem of [api.md](api.md) | documents that show a problem | What could not be read? |
| `aktenfuchs_inbox_documents` | D | `age`: `1d`, `7d`, `30d`, `older` | documents in the inbox, by the time since they arrived: up to a day, a week, a month, longer. Each counts once | How much waits, and how old is it? |
| `aktenfuchs_inbox_oldest_seconds` | D | | how long the oldest one has waited | |
| `aktenfuchs_time_to_file_seconds` | D | `quantile`: `0.5`, `0.9` | from arrival to filed, for documents filed in the last 30 days, without imports | How long does it take people? |
| `aktenfuchs_documents_filed_total` | C | `by`: `person`, `machine` | documents filed | How much files itself? |
| `aktenfuchs_document_ready_seconds` | H | `source` | from arrival until it waits in the inbox or is filed: all processing with all waiting | How long until I can work with it? |
| `aktenfuchs_recognized_documents` | D | `result`: `kept`, `changed` | documents filed in the last 30 days, without imports: `kept` if a person has corrected none of the fields below | How much is right without help? |
| `aktenfuchs_recognized_fields` | D | `field`: `title`, `date`, `correspondent`, `category`; `result`: `kept`, `changed`, `added`, `missing` | the same by field. `added`: nothing was found and a person entered it. `missing`: empty to this day | What is recognized badly? |
| `aktenfuchs_ingested_documents_total` | C | `source` | new documents | |
| `aktenfuchs_ingest_failures_total` | C | `source` | files not taken in | |
| `aktenfuchs_ingest_refusals_total` | C | `reason`: `too_large`, `empty`, `unsupported`, `internal` | the same by reason | Why? |
| `aktenfuchs_ingest_duplicates_total` | C | | files that were already there | |
| `aktenfuchs_ingest_file_bytes` | H | `source` | size of the files that arrive, 10 kB to 1 GB | How large are uploads? Is the limit right? |
| `aktenfuchs_ocr_pages_total` | C | `provider`: `mistral`, `tesseract` | recognized pages | |
| `aktenfuchs_ocr_confidence` | H | `provider` | how sure the recognition is of a page, 0 to 1 | Are scans good enough? |
| `aktenfuchs_extraction_confidence` | H | | how sure the AI is of title, date and sender, 0 to 1 | |

## Processing, jobs and tools

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_processing_step_duration_seconds` | H | `step`: `open`, `files`, `read`, `ocr`, `conclude`, `classify`, `embed` | one step for one document: make a PDF, store it with a thumbnail, read the pages (with `ocr`), cut into passages, ask the AI, get the vectors | Which step is slow? |
| `aktenfuchs_tool_duration_seconds` | H | `tool`: `qpdf`, `pdfinfo`, `pdftotext`, `pdftoppm`, `tesseract`, `gotenberg` | one run of a program; `pdftoppm` draws pages and thumbnails, `gotenberg` converts Office files | |
| `aktenfuchs_tool_runs_total` | C | `tool`; `result`: `ok`, `failed`, `timeout`, `canceled` | runs; `failed` is often the fault of the file | Is a tool missing or a file stuck? |
| `aktenfuchs_job_results_total` | C | `kind`, `result`: `ok`, `retry`, `dead` | finished job runs | |
| `aktenfuchs_job_duration_seconds` | H | `kind` | run time of jobs | |
| `aktenfuchs_job_queue_delay_seconds` | H | `kind` | from the time a job was due to its start, for every run | Are there enough workers? |
| `aktenfuchs_job_slots` | G | `state`: `busy`, `total` | jobs that run, and that may run at once | |
| `aktenfuchs_job_leases_lost_total` | C | | work that was stopped because the database did not hear from it in time | |
| `aktenfuchs_jobs` | D | `kind`, `state`: `queued`, `running`, `dead` | unfinished and dead jobs | What waits, what gave up? |
| `aktenfuchs_job_oldest_queued_seconds` | D | `kind` | how long the oldest due job has waited | |
| `aktenfuchs_periodic_last_run_timestamp_seconds` | D | `task` | end of the last run, or when the task became known if none has ended | Does housekeeping run? |
| `aktenfuchs_periodic_failing` | D | `task` | 1 if the last run failed | |
| `aktenfuchs_periodic_duration_seconds` | S | `task` | run time | |

Scans, exports, webhooks, notifications and matches with Firefly are jobs of the kinds `scan`, `export`, `webhook`, `push.send` and `firefly.match`.

## AI

`feature` says what for: `chat` (Fips, with the titles of chats), `search` (the meaning of a query, also when Fips searches), `extract` (title, facts, tags), `embed` (vectors of documents), `ocr`. `provider` is `hetzner` or `mistral`. Requests to [accounts of people](ai-and-privacy.md#bring-your-own-ai) have `own` as provider and model, so that nobody's provider shows, and they are not in the metrics of use and cost.

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_ai_usage_cost` | D | `feature`, `provider`, `model`, `currency`: `EUR`, `USD`; `window` | estimated cost without VAT, from the books | What does AI cost, and what for? |
| `aktenfuchs_ai_usage_tokens` | D | `feature`, `provider`, `model`, `direction`: `in`, `cached`, `out`; `window` | tokens. `cached` is a part of `in` | |
| `aktenfuchs_ai_usage_requests` | D | `feature`, `provider`, `model`, `window` | answers that were paid for | |
| `aktenfuchs_ai_usage_pages` | D | `provider`, `model`, `window` | pages read by the provider | |
| `aktenfuchs_user_ai_cost` | D | `user`, `feature`, `currency`, `window` | cost by person: who asked, and for documents whose they are | Who costs what? |
| `aktenfuchs_user_ai_tokens` | D | `user`, `direction`: `in`, `cached`, `out`; `window` | tokens by person | |
| `aktenfuchs_ai_requests_total` | C | `provider`, `model`, `feature`, `result`: `ok`, `error`, `rate_limited` | requests to providers, every try counts | |
| `aktenfuchs_ai_request_failures_total` | C | `provider`, `model`, `reason`: `rate_limited`, `budget`, `key`, `timeout`, `outage`, `connection`, `refused`, `missing`, `answer`, `canceled` | why they failed. `answer`: it broke off or makes no sense; `canceled`: the person left or pressed stop | Is it our key, the budget or the provider? |
| `aktenfuchs_ai_request_duration_seconds` | H | `provider`, `model`, `feature` | their duration | |
| `aktenfuchs_ai_first_token_seconds` | H | `provider`, `model` | from sending a chat request to the first piece of the answer | How fast is the model? |
| `aktenfuchs_ai_wait_seconds` | H | `model` | wait for a free place under `AI_REQUESTS_PER_MINUTE` | Is our own limit too low? |
| `aktenfuchs_ai_queue_full_total` | C | `model` | requests given up because no place was free in 30 s | |
| `aktenfuchs_ai_requests_in_flight` | G | `provider` | requests that run | |
| `aktenfuchs_ai_tokens_total` | C | `provider`, `model`, `feature`, `direction`: `in`, `out` | tokens | |
| `aktenfuchs_ai_cached_tokens_total` | C | `provider`, `model`, `feature` | the part of `in` that was cached and cheaper | Does the cache work? |
| `aktenfuchs_ai_cost_total` | C | `provider`, `model`, `feature`, `currency` | estimated cost, for rates and alerts | |
| `aktenfuchs_ai_unpriced_requests_total` | C | `provider`, `model` | answers of a model whose price we do not know: they count as twice the dearest known model of their kind | Is the cost complete? |

The permission and the caps count in euros, with prices in dollars converted at `AKTENFUCHS_EUR_PER_USD`:

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_ai_cap_cost` | D | | estimated cost of this month in euros, as the caps see it | |
| `aktenfuchs_ai_cap` | D | | the cap of the installation in euros, missing without one | How much is left? |
| `aktenfuchs_ai_cap_unassigned_cost` | D | | the part of the cost that belongs to nobody with a login | |
| `aktenfuchs_ai_cap_reserved` | D | | estimates of requests that run now | |
| `aktenfuchs_ai_cap_waiting_documents` | D | | documents that wait and go on by themselves | |
| `aktenfuchs_user_ai_cap_cost` | D | `user` | cost of this month in euros by who pays | |
| `aktenfuchs_user_ai_cap` | D | `user` | the cap that counts for them, missing without one | Who is close to the limit? |
| `aktenfuchs_ai_cap_refusals_total` | C | `purpose`: `chat`, `document`, `search`; `reason`: `not_allowed`, `cap`, `cap_total`, `busy` | requests that did not go out | |

## Fips, the chat

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_chat_messages_total` | C | | questions | |
| `aktenfuchs_chat_answers_total` | C | `result`: `done`, `stopped`, `error`; `again`: `true`, `false` | answers. `stopped`: by the person, or they left; `again`: asked for a new one | Are people happy with the answers? |
| `aktenfuchs_chat_first_text_seconds` | H | | from the question to the first words on the screen, with all tools before | How long do people look at nothing? |
| `aktenfuchs_chat_answer_duration_seconds` | H | | from the question to the end | |
| `aktenfuchs_chat_steps` | H | | requests to the model for one answer, 8 at most | |
| `aktenfuchs_chat_running` | G | | answers being written | |
| `aktenfuchs_chat_tool_calls_total` | C | `tool`, `result`: `ok`, `note`, `error` | tools that Fips used. `note`: it could not be done as asked and Fips was told. `tool` is a tool of ours or `unknown` | What does Fips do? Does a tool fail? |
| `aktenfuchs_chat_tool_duration_seconds` | H | `tool` | | |
| `aktenfuchs_chat_actions` | D | `kind`: the tool, for example `change_documents`, `remove_documents`, `share_documents`; `state`: `open`, `running`, `done`, `failed`, `rejected`, `undoing`, `undone` | changes that Fips proposed or made | Are they welcome? Many `undone` or `failed` mean trouble. |
| `aktenfuchs_mcp_calls_total` | C | `tool`; `access`: `oauth` (a connected app), `token` (made by hand); `result` as above | the same tools, used by other programs over MCP | Does anybody work with it? |
| `aktenfuchs_mcp_call_duration_seconds` | H | `tool` | | |
| `aktenfuchs_mcp_connections` | D | `kind`: `oauth`, `token` | connected apps and tokens in force | |
| `aktenfuchs_oauth_authorizations_total` | C | `result`: `allowed`, `refused`, `invalid` | apps that asked a person for access. `refused`: by the person | |
| `aktenfuchs_oauth_tokens_total` | C | `grant`: `code`, `refresh`; `result`: `ok`, `refused`, `reused`, `stale` | connected apps that asked for a token. `stale`: the person has to sign in again first, see `OIDC_GROUPS_TTL`. `reused`: a code or a refresh token came a second time, so somebody may have copied it; the connection was ended | Is `reused` above 0? Then look into the log. |
| `aktenfuchs_oauth_registrations_total` | C | `result`: `ok`, `refused`, `limited` | apps that introduced themselves; everybody can do that | Does somebody flood us? |

## Search

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_search_duration_seconds` | H | | searches with their results, without those of the palette | |
| `aktenfuchs_searches_total` | C | `kind`: `page`, `quick`, `tool`; `result`: `ok`, `empty`, `degraded`, `error` | searches by people, at every key in the palette, and by Fips or MCP. `degraded`: by words only | Do people find something? |
| `aktenfuchs_search_phase_duration_seconds` | H | `phase`: `text`, `embed`, `near`, `load` | words in the database; wait for the vector after that; nearest passages; passages and documents of the page | Where does the time go? |
| `aktenfuchs_search_degraded_total` | C | `reason`: `timeout`, `limit`, `provider`, `not_configured` | why it was by words only | |
| `aktenfuchs_search_vectors_total` | C | `result`: `hit`, `miss` | vectors of queries that were remembered | |

## Channels and mail

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_channels` | D | `kind`, `state`: `ok`, `failing`, `off` | ways in | |
| `aktenfuchs_channel_last_success_timestamp_seconds` | D | `channel`, `kind`: `jmap`, `imap`, `watch`, `escl` | last successful fetch, also when there was nothing new | Is mail still fetched? |
| `aktenfuchs_channel_failing` | D | `channel`, `kind` | 1 if the last attempt failed | |
| `aktenfuchs_channel_problem` | D | `channel`, `kind`, `problem`: `login_expired`, `login_refused`, `mailbox_refused`, `operator`, `folder` | 1 while there is such a problem. `login_expired`: the owner has to sign in again | Whose mailbox needs a new sign-in? |
| `aktenfuchs_channel_polls_total` | C | `kind`, `result`: `ok`, `error` | fetches | |
| `aktenfuchs_channel_poll_duration_seconds` | H | `kind` | | Which kind of server is slow? |
| `aktenfuchs_mails_total` | C | `via`: `imap`, `jmap`, `smtp`; `result`: `taken`, `known`, `refused`, `failed` | mails seen; a `failed` one is tried again | |
| `aktenfuchs_mailbox_token_refreshes_total` | C | `provider`: `google`, `microsoft`, `server` (the mail server itself, whichever it is); `result`: `ok`, `ended`, `operator`, `error` | renewals of sign-ins. `ended`: only the owner can fix it; `operator`: the registration of this server is no longer accepted | |
| `aktenfuchs_smtp_connections` | G | | open connections to the mail receiver | |
| `aktenfuchs_smtp_logins_total` | C | `result`: `ok`, `refused`, `limited`, `error` | sign-ins of printers | Is somebody guessing? |
| `aktenfuchs_smtp_recipients_refused_total` | C | `reason`: `unknown`, `not_ready`, `login`, `sender` | recipients not accepted: no such address, a channel without password and senders, no sign-in, sender not on the list | Why does the printer not get through? |
| `aktenfuchs_smtp_certificate_expiry_timestamp_seconds` | G | | end of the certificate for receiving mail; `min` | When will printers stop? |

## Other systems

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_connections` | D | `kind`: `webhook`, `firefly`; `state`: `ok`, `failing`, `off` | what is set up | |
| `aktenfuchs_outbound_requests_total` | C | `target`: `push`, `webhook`, `firefly`; `result`: `2xx`, `3xx`, `4xx`, `5xx`, `blocked`, `error` | requests. `blocked`: the address is in a private network | Does it arrive? |
| `aktenfuchs_outbound_request_duration_seconds` | H | `target` | | Is it slow? |
| `aktenfuchs_push_messages_total` | C | `service`: `google`, `mozilla`, `apple`, `microsoft`, `other`; `result`: `delivered`, `gone`, `retry`, `refused` | notifications by device. `gone`: it does not exist any more | |
| `aktenfuchs_firefly_suggestions` | D | `state`: `open`, `accepted`, `dismissed` | transactions somebody should look at | |

## Database, seen from here

`module` is the part of the program that asked, named like its directory in `internal`.

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_db_query_duration_seconds` | H | `module` | one statement, with reading its rows | Which part is slow? |
| `aktenfuchs_db_transaction_duration_seconds` | H | `module` | one transaction, without the wait for a connection | Who keeps connections? |
| `aktenfuchs_db_errors_total` | C | `module`, `reason`: `deadlock`, `serialization`, `lock_timeout`, `timeout`, `conflict`, `permission`, `connection`, `canceled`, `other` | statements that failed. `conflict` and `permission` can be normal: a file is there already, a right is missing | |
| `aktenfuchs_db_pool_connections` | G | `state`: `used`, `idle`, `opening`, `max` | connections of the pool of a process | Is `DATABASE_MAX_CONNS` enough? |
| `aktenfuchs_db_pool_wait_seconds` | H | | wait for a connection | |
| `aktenfuchs_db_pool_waits_total` | C | | times that no connection was free | |
| `aktenfuchs_db_pool_canceled_total` | C | | waits that were given up | |

## Database, seen from inside

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_database_up` | D | | 1 if the group `queue` could be read just now | Does the database answer? |
| `aktenfuchs_database_connections` | D | `state`: `active`, `waiting`, `idle`, `idle_in_transaction` | connections of our login. `waiting`: for a lock | |
| `aktenfuchs_database_connections_max` | D | | what Postgres allows, for all | |
| `aktenfuchs_database_locks_waiting` | D | | locks that somebody waits for | Do they block each other? |
| `aktenfuchs_database_oldest_transaction_seconds` | D | | the longest open transaction of our login | What holds back the cleanup? |
| `aktenfuchs_database_bytes` | D | | size of all tables and indexes, also those of Postgres | How fast does it grow? |
| `aktenfuchs_database_transaction_id_age` | D | | transactions since the oldest frozen one; at 2 billion Postgres stops | Does vacuum keep up? |
| `aktenfuchs_database_transactions_total` | DC | `result`: `commit`, `rollback` | | |
| `aktenfuchs_database_blocks_total` | DC | `from`: `cache`, `disk` | blocks read | Is there enough memory? |
| `aktenfuchs_database_deadlocks_total` | DC | | | |
| `aktenfuchs_database_temp_bytes_total` | DC | | sorted on disk for want of memory | |
| `aktenfuchs_table_bytes` | D | `table`, `part`: `rows`, `long_values`, `indexes` | the 30 largest tables; the rest is `other` | What needs the space? |
| `aktenfuchs_table_rows` | D | `table`, `state`: `live`, `dead` | rows as Postgres estimates them, the same tables | Does vacuum keep up? |
| `aktenfuchs_table_scans_total` | DC | `table`, `by`: `index`, `all` | how the tables are read; `all`: from beginning to end | Is an index missing? |
| `aktenfuchs_table_vacuumed_timestamp_seconds` | D | `table` | last vacuum, missing if there was none | |
| `aktenfuchs_index_bytes` | D | `index` | the 20 largest indexes | |
| `aktenfuchs_index_scans_total` | DC | `index` | their use | Is one useless? |

## Files, integrity and backups

| Metric | Kind | Labels | Meaning | Question |
|---|---|---|---|---|
| `aktenfuchs_blobs` | D | | stored files | |
| `aktenfuchs_blob_bytes` | D | | their size | How fast does it grow? |
| `aktenfuchs_files` | D | `kind`: `original`, `archive`, `rendered`, `thumbnail`, `page_image` | files of documents; equal ones share a blob | |
| `aktenfuchs_file_bytes` | D | `kind` | their size | What needs the space? |
| `aktenfuchs_integrity_errors` | G | `check`: `hash`, `orphan`, `missing` | problems found by the last nightly check, 0 when all is well | |
| `aktenfuchs_integrity_last_run_timestamp_seconds` | G | | end of that check, 0 after a restart; look back in time | |
| `aktenfuchs_backup_expected` | D | | 1 if somebody has set up a backup and has not ended it with a command | |
| `aktenfuchs_backup_ended` | D | | 1 if an admin has said with `aktenfuchs backup end` that there shall be no backup | |
| `aktenfuchs_backup_targets` | D | | targets that are switched on; 0 without any | |
| `aktenfuchs_backup_enabled` | D | `target` | 1 if the target is switched on | |
| `aktenfuchs_backup_failing` | D | `target` | 1 if the last run failed, or what comes after a snapshot | |
| `aktenfuchs_backup_lock_until_timestamp_seconds` | D | `target` | end of the shortest lock of what the snapshots need, missing if the target says nothing | |
| `aktenfuchs_backup_last_success_timestamp_seconds` | D | `target` | last stored snapshot, or the setup if there is none | |
| `aktenfuchs_backup_last_check_timestamp_seconds` | D | `target` | last check of the target | |
| `aktenfuchs_backup_last_proof_timestamp_seconds` | D | `target` | last time somebody opened a snapshot with a recovery key | |
| `aktenfuchs_backup_protected` | D | `target` | 1 if the last test could not delete what is locked there | |
| `aktenfuchs_backup_snapshots` | D | `target` | snapshots | |
| `aktenfuchs_backup_bytes` | D | `target` | size of all objects | |
| `aktenfuchs_backup_problem` | D | `target`, `check`: `missing`, `hidden`, `changed`, `lock`, `settings`, `unusual` | 1 if the last check found something | |

## Queries to begin with

```promql
# People who used it this week, and for what
max by (activity) (aktenfuchs_active_users{window="7d"})
# Share of documents that were right without help
max(aktenfuchs_recognized_documents{result="kept"}) / sum(max by (result) (aktenfuchs_recognized_documents))
# What Fips costs this month
sum by (currency) (max by (model, currency) (aktenfuchs_ai_usage_cost{feature="chat", window="month"}))
# The ten people with the highest cost in 30 days
topk(10, sum by (user, currency) (max by (user, feature, currency) (aktenfuchs_user_ai_cost{window="30d"})))
# Growth of the files, per week
max(aktenfuchs_blob_bytes) - max(aktenfuchs_blob_bytes offset 7d)
# Share of rows that wait for vacuum
max by (table) (aktenfuchs_table_rows{state="dead"}) / on (table) sum by (table) (max by (table, state) (aktenfuchs_table_rows))
```
