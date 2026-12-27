# Settings

All settings are environment variables with the prefix `AKTENFUCHS_`. For each one, `<NAME>_FILE` may name a file that holds the value, for mounted secrets. An empty value means the default. A wrong value stops the start with a message that names the variable.

`compose.yaml` passes on the variables listed there; add others you need to its list.

## Required

| Variable | Meaning |
|---|---|
| `DATABASE_URL` | Postgres URL of the application login |
| `SECRET_KEY` | base64 of 32 random bytes, from `openssl rand -base64 32`. Encrypts stored passwords. **Keep a copy: without it they are lost** |

## Server

| Variable | Default | Meaning |
|---|---|---|
| `BASE_URL` | `http://localhost:8080` | public address |
| `MIGRATE_DATABASE_URL` | `DATABASE_URL` | URL of the owner, for `migrate` |
| `DATABASE_MAX_CONNS` | `10` | connections per process |
| `LISTEN` | `:8080` | web server |
| `METRICS_LISTEN` | `:9090` | metrics and probes, `off` disables them |
| `METRICS_USERS` | `20` | metrics such as cost are shown by id for so many people with the highest values; `0`: for nobody |
| `TRUSTED_PROXIES` | `0` | number of reverse proxies in front. Too high a number lets clients invent their address |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `LOG_FORMAT` | `json` | or `text` |
| `MAX_UPLOAD_MB` | `100` | largest file |
| `JOB_WORKERS` | `4` | jobs at the same time per worker. Two places are kept for reading documents, up to 16 of the others sort them with the AI. 20 are enough to use up `AI_REQUESTS_PER_MINUTE` in a large import |
| `TEMP_DIR` | system | scratch space for whole files |
| `EXPORT_DIR` | | where exports are written |
| `WATCH_ROOT` | | watch folders must lie below it |
| `ALLOW_PRIVATE_HOOKS` | `false` | lets webhooks, Firefly III, push and AI providers of people reach private addresses, but not this machine (`localhost`) and addresses such as 169.254.169.254, where clouds hand out credentials |
| `OUTBOUND_DENY` | | networks that no address entered by a user may lead to, comma-separated, e.g. `192.0.2.0/24,2001:db8::/32`. See below |
| `CHANNEL_ALLOW` | | printers, scanners and mail servers in your own network that everybody's ways in may reach, e.g. `192.0.2.7:443,192.0.2.8`. See [Ways in](#ways-in) |
| `VAPID_SUBJECT` | `BASE_URL` | contact for push services, `mailto:` or `https:` |

Webhooks, Firefly III, push services, AI providers of people, mail servers and scanners are addresses that users enter. Private networks are closed; `ALLOW_PRIVATE_HOOKS` opens them for the first four, `CHANNEL_ALLOW` opens single addresses for mail servers and scanners. If your nodes, services or databases have public addresses, as in some clusters, list those networks in `OUTBOUND_DENY`. It applies to the address of every connection, also when it is written as an IPv6 address that leads to IPv4, and `ALLOW_PRIVATE_HOOKS` does not lift it. Only an entry of `CHANNEL_ALLOW` with a single address and a port does, for mailboxes and scanners: this way a mail server on a denied node stays reachable on its port 993. Webhooks, Firefly III, push and AI providers also use only the ports 443 and 8443, unless `ALLOW_PRIVATE_HOOKS` is set.

One variable has no prefix: `TZ`, for example `Europe/Berlin`. It decides what "today" is, to which day a document that arrives at night belongs, and when reminders are sent. The default is the time zone of the machine, in containers UTC. The time zone of the database server does not matter. Use a name of the IANA database that the database server knows too; if the zone of the machine has no such name, UTC is used.

## Login

| Variable | Default | Meaning |
|---|---|---|
| `ADMIN_EMAIL`, `ADMIN_PASSWORD` | | create the first administrator. Without a password, but with single sign-on: whoever signs in with this verified address becomes administrator as long as there is none and `OIDC_ADMIN_GROUP` is empty |
| `LOCAL_LOGIN` | `true` without OIDC | login with a password. Too many wrong ones make new devices wait; a browser that has signed in with this address before may go on, so that nobody can lock somebody out from elsewhere |
| `SESSION_TTL` | `720h` | how long a session lasts without use |
| `SESSION_MAX` | `2160h`, with OIDC `168h` | how long at most. Only a new login asks the single sign-on service again, so this is how long somebody removed there may still get in. Disabling the person in aktenfuchs works at once |
| `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | | single sign-on. The redirect address is `<BASE_URL>/api/v1/auth/callback` |
| `OIDC_SCOPES` | `openid profile email` | |
| `OIDC_GROUPS_CLAIM` | `groups` | |
| `OIDC_TRUST_EMAIL` | `false` | accept addresses the service does not call verified (some never do, such as Authentik by default). Only if people cannot choose their address there, otherwise anybody could become somebody else here. aktenfuchs links an account to a person of the service once; another person with the same address is refused, see [Accounts and addresses](#accounts-and-addresses) |
| `OIDC_ALLOWED_GROUP` | | only members may log in, see [New accounts](#new-accounts) |
| `OIDC_ADMIN_GROUP` | | members administrate the instance, and never wait for approval |
| `OIDC_APPROVED_GROUP` | | members may come in, everybody else waits, see [New accounts](#new-accounts) |
| `OIDC_AI_GROUP` | | members may use AI at the cost of the installation, everybody else who signs in this way may not |
| `OIDC_GROUPS_TTL` | `720h` | how long what a group gives counts after a login, see [New accounts](#new-accounts) |
| `OIDC_GROUP_MAP` | | JSON, invites groups to tenants: `{"family":{"tenant":"<id>","role":"viewer"}}` |
| `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | | lets people sign in to their Gmail mailbox instead of making an app password, see [mailboxes.md](mailboxes.md) |
| `MICROSOFT_CLIENT_ID`, `MICROSOFT_CLIENT_SECRET` | | needed for mailboxes at Outlook.com and Microsoft 365, see [mailboxes.md](mailboxes.md) |
| `MAIL_SERVER`, `MAIL_SERVER_NAME` | | your own mail server, e.g. `mail.example.org`, and what to call it. It becomes a tile of its own, with which people sign in there without typing an address. What it needs: [mailboxes.md](mailboxes.md#mail-servers-with-a-sign-in-of-their-own) |

### Connected apps

People can connect Claude and other assistants that speak MCP with `<BASE_URL>/mcp` and sign in through the browser. aktenfuchs hands out the access itself; your single sign-on service only signs the person in, as for the app.

| Variable | Default | Meaning |
|---|---|---|
| `MCP_OAUTH` | `true` | `false`: no app can be connected by signing in, and those that are lose access until it is on again. Tokens made by hand under Settings, Connections still work |

What your proxy and network need: [operations.md](operations.md#connected-apps).

### New accounts

Somebody who signs in through single sign-on for the first time gets an account, but waits until an administrator lets them in. Until then they see one page and can do nothing else. Administrators get a tip, a message on devices that allow it, and a number at the settings. Under Settings > Administration they let people in or refuse them, and decide whether the person may use AI at the cost of the installation. There they can also choose that new accounts start at once.

Nobody waits who was created by an administrator there, who administrates the instance, or who already had an account before this version.

Instead of people, groups of the sign-on service can decide:

| | `OIDC_APPROVED_GROUP` empty | `OIDC_APPROVED_GROUP` set |
|---|---|---|
| comes in | who is approved in aktenfuchs | members of the group, and people whom an administrator created |
| leaves the group | | waits again from the next login on |
| blocked in aktenfuchs | stays out | stays out, whatever the group says |

`OIDC_ALLOWED_GROUP` is stricter: who is not in it cannot even log in and nobody hears of them. When somebody who had an account tries to log in after leaving it, all their access ends at once, tokens and calendar included.

**How fast a change takes effect.** aktenfuchs sees the groups only at a login.

- Added to a group: at the next login. The waiting page offers it.
- Removed from a group: when the session ends, which takes up to `SESSION_MAX`, by default 7 days. API tokens, calendar addresses and connected apps never log in, so they work until `OIDC_GROUPS_TTL` after the last login, by default 30 days, and then rest.
- Blocked in aktenfuchs, under Settings > Administration: at once, with all sessions and tokens. Tokens and connected apps are kept and work again if the person is let in again. Channels of an archive rest while none of its members may come in; in an archive with another admin the login of the blocked person to a mailbox is forgotten. Use this if it has to be fast.

**The last login must be recent.** What `OIDC_ALLOWED_GROUP`, `OIDC_APPROVED_GROUP` or `OIDC_AI_GROUP` gives counts for `OIDC_GROUPS_TTL` after the last login through the sign-on service. The app and one notification remind people in the last 7 days (with a shorter setting: in its last quarter). After that, until the next login:

- sessions, API tokens, the calendar and connected apps are refused; API tokens and apps get the reason as an answer
- notifications are not sent. Reminders that fall due in the meantime come after the login
- webhooks and the connection to Firefly that the person has set up send nothing. Webhooks catch up after the login; Firefly looks at older documents again in its daily run
- AI at the cost of the installation is off for them
- **mailboxes, mail addresses, printers and folders go on**: everything is stored, only what needs AI waits and goes on after the login

Without `OIDC_ISSUER` the groups count for nothing: whoever goes back to passwords ends all these limits. Block people who are not to come back first.

Nothing is deleted or switched off. If only `OIDC_AI_GROUP` is set, only AI rests. The limit does not apply to instance admins, to people without a login through the sign-on service, or without these groups; people whom an admin has invited have none for access, except with `OIDC_ALLOWED_GROUP`. A login with a password that somebody has beside the sign-on service does not ask the groups, so it does not make the time longer: they still count for `OIDC_GROUPS_TTL` after the last login through the service, and the password works until then. When you set a group for the first time, the time begins then for everybody. `OIDC_ADMIN_GROUP` has no such limit: whoever leaves it stays admin until the next login, so take that right away in the app. The last admin stays one in any case, otherwise nobody could manage the installation; the log says so.

**Without any of these groups aktenfuchs never hears that somebody was removed from the sign-on service**. Only new logins through it end; a password in aktenfuchs, tokens, calendar and connected apps go on. Block the person under Settings > Administration as well.

### Accounts and addresses

An administrator adds people in the settings, or with `aktenfuchs user-add --name Anna --email anna@example.org`. They get an archive of their own and sign in through the service with this address.

An account belongs to one person of the sign-on service, not to a mail address. If the address of a person changes there, it changes in aktenfuchs at the next login, unless somebody else here has it, or it is that of `ADMIN_EMAIL`. If an address is given to somebody new, that person does **not** get into the account of the one before: the login is refused, and the log names the command below.

If the sign-on service was set up again, or a person was made there anew, everybody looks new. Then allow the next login with the same address to take over the account:

```sh
aktenfuchs relink anna@example.org   # one person
aktenfuchs relink --all              # everybody, after the service was set up again
```

Do that only when you know that the address still belongs to the same person.

**Authentik.** Create the groups (for example `aktenfuchs-users` and `aktenfuchs-ai`) under Directory > Groups and add people. The scope `profile`, which aktenfuchs asks for by default, already sends their names in the claim `groups`. Then set `AKTENFUCHS_OIDC_APPROVED_GROUP=aktenfuchs-users` and `AKTENFUCHS_OIDC_AI_GROUP=aktenfuchs-ai`. Names are compared exactly. **Add the people who already use aktenfuchs before you set the variable**, otherwise they wait after their next login.

## AI and OCR

Read [ai-and-privacy.md](ai-and-privacy.md) first.

| Variable | Default | Meaning |
|---|---|---|
| `HETZNER_API_KEY` | | empty: no AI |
| `HETZNER_URL` | `https://inference.hetzner.com/v1` | |
| `MODEL_CHAT` | `zai-org/GLM-5.3` | answers in the chat |
| `MODEL_EXTRACT` | `zai-org/GLM-5.3-Flash` | title, tags, amounts, titles of chats |
| `MODEL_SORT` | as `MODEL_EXTRACT` | quick questions: which mails matter, which pages belong together |
| `MODEL_CHAT_EFFORT`, `MODEL_EXTRACT_EFFORT`, `MODEL_SORT_EFFORT` | `low`, for Qwen `none` | how much the model thinks, see [below](#models-and-effort). `MODEL_SORT_EFFORT` follows `MODEL_EXTRACT_EFFORT` as long as the model is the same |
| `MODEL_EMBED` | `BAAI/bge-m3` | must return 1024 dimensions |
| `AI_REQUESTS_PER_MINUTE` | `100` | per provider, all models together. Lists of mails take four fifths of it at most |
| `EUR_PER_USD` | `0.9` | converts prices in dollars for the [caps](ai-and-privacy.md#who-may-use-ai-and-who-pays). An estimate, not a daily rate |
| `AI_PRICES` | | prices of models that aktenfuchs does not know or that have changed, as JSON by model: `{"some-model":{"in":0.5,"cached":0.1,"out":2}}` per million tokens, `{"some-ocr":{"page":4}}` per 1000 pages, in the currency of the provider |
| `OCR_PROVIDER` | `tesseract` | or `mistral` |
| `MISTRAL_API_KEY` | | required for `mistral` |
| `MISTRAL_URL` | `https://api.mistral.ai/v1` | |
| `MODEL_OCR` | `mistral-ocr-latest` | |
| `TESSERACT_LANG` | what is installed of `deu+eng` | |
| `GOTENBERG_URL` | | converts Office files; empty: no preview |

### Models and effort

For `MODEL_EXTRACT` we recommend `Qwen/Qwen4-35B-A3B`: in our tests it read nearly every amount, while GLM Flash often wrote the name of a field instead, which aktenfuchs drops.

Thinking counts as output, so it costs money and time. aktenfuchs always sends an effort to Hetzner, because GLM thinks a lot without one. The words do not mean the same for every model. As tried at Hetzner on 2026-12-27:

| Model | Accepts | Remark |
|---|---|---|
| `zai-org/GLM-5.3`, `zai-org/GLM-5.3-Flash` | `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max` | `low` thinks least. `none` thinks about as much as without a setting |
| `Qwen/Qwen4-35B-A3B` | `none`, `low`, `high`, `xhigh` | `none` does not think |
| `Aleph-Alpha/Bienenelfe-1`, `Aleph-Alpha/Kolibri-1` | all of GLM | `none` does not think |

`MODEL_EXTRACT` and `MODEL_SORT` are asked with temperature 0, so that the same question gets the same answer. aktenfuchs does not start with an effort that the model refuses. The settings are for the AI of the installation; own accounts at Hetzner get the same models and efforts, [accounts of other providers](ai-and-privacy.md#bring-your-own-ai) get no effort. With more than `low`, an answer may be four times as long, and the [caps](ai-and-privacy.md#who-may-use-ai-and-who-pays) reserve that much before each request. A model that aktenfuchs has no price for needs `AI_PRICES`.

## Receiving mail

| Variable | Default | Meaning |
|---|---|---|
| `SMTP_LISTEN` | | for example `:2525`; empty: no mail server |
| `SMTP_TLS_LISTEN` | | TLS from the first byte, for example `:2465` |
| `SMTP_DOMAIN` | `localhost` | name in the greeting |
| `SMTP_TLS_CERT`, `SMTP_TLS_KEY` | | paths of certificate and key; a renewed certificate is picked up without a restart |
| `SMTP_PUBLIC` | | what people type into a printer, as `security://host:port` with `tls`, `starttls` or `none`, for example `starttls://scan.example.org:587`. The app shows it with each address. A wrong value stops the start |
| `SMTP_INSECURE_AUTH` | `false` | allow logins without TLS. Without it and without a certificate nobody can log in, and only addresses with allowed senders and no password receive mail |

The app offers printers and mail addresses only if the process with the role `web` knows that mail can arrive: one of `SMTP_LISTEN`, `SMTP_TLS_LISTEN` or `SMTP_PUBLIC` has to be set there. If the role `ingest` runs in a process of its own, only that one listens, so set `SMTP_PUBLIC` for `web` too.

The server speaks TLS 1.2 and 1.3. A mail may have at most 20 recipients. Failed logins are slowed down and then refused for 15 minutes, counted in each process: after 10 for one user from one address, after 100 for one user, and after 200 from one address, which many devices may share. Without a login, an address is also refused after 50 wrong recipients.

## Ways in

Mailboxes, folders and scanners are set up in the app. Besides the fields there, the API takes these keys in `config`:

| Key | Kinds | Default | Meaning |
|---|---|---|---|
| `keyword` | `imap`, `jmap` | `aktenfuchs` | mark on fetched mails |
| `moveTo` | `imap`, `jmap` | | move fetched mails to this folder instead of marking them. An IMAP server must support `MOVE` |
| `sinceDays` | `imap`, `jmap` | `30` | how far back the first fetch goes. Mails that arrive in the folder later are taken whatever their date |
| `folders` | `jmap` | | a list of folders to look through, instead of `folder`. Only with `choose` and without `moveTo`. `folder` `*` means all but drafts, sent mails, junk and trash |
| `choose` | `imap`, `jmap` | `false` | makes a list of the mails in the folder, from which the person who signed in chooses. Nothing comes by itself before that; afterwards new mails that fit are filed at once, unless the way in is set to something else. Words in subject and file names sort the list, and an AI only if that person allows it. Without `keyword` and `moveTo` the mailbox is opened read-only |
| `certSha256` | `imap`, `jmap`, `escl` | | SHA-256 fingerprint of a certificate to accept for this way in only, for self-signed ones. The test names it |
| `allowLocal` | `imap`, `jmap`, `escl` | `false` | the address is a device or server in our own network. Only for administrators of the instance; the owner loses it by changing the address |

aktenfuchs never deletes a mail. Connections go to the public internet only, or with `allowLocal` also to private networks. They never go to the server itself, to link-local addresses, where clouds keep their credentials, or to `OUTBOUND_DENY`, with the exception named there. Redirects are not followed.

`allowLocal` is only for ways in of owners that an administrator of the instance manages. Nobody sees the ways in of another adult, administrators included. So that everybody can use the scanner at home, name it in `CHANNEL_ALLOW`: addresses or networks, comma-separated, with a port if possible, IPv6 with a port in brackets (`[2001:db8::7]:443`). It is for mailboxes and scanners, not for webhooks, push services or Firefly III. An entry without a port opens all ports of the device, its administration page included. Name single devices rather than the whole network, because everybody with an account can reach what is listed. This server itself and link-local addresses stay closed, and so does `OUTBOUND_DENY`, unless the entry is a single address with a port. Names are not possible, so give the device a fixed address. JMAP without TLS still needs `allowLocal`.

Only administrators of the instance choose folders to watch, and only for owners they manage: themselves, children, a business. Everybody else uses [scan-to-mail](scan-to-mail.md).

The mail server takes 100 connections per port and 5 per address; when half of them are in use, one per address. Without a login or an accepted recipient a connection ends after a minute, otherwise after 20 minutes, or after a minute of silence.

`DEMO` marks the instance as a demo and is set by `aktenfuchs demo`.
