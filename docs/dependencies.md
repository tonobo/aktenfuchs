# Dependencies

The rule: the Go standard library first. A module is allowed only if the standard library has nothing for the job and writing it ourselves would be a risk. New ones need a reason in this file.

## Go modules

| Module | For | Why not ourselves |
|---|---|---|
| `github.com/jackc/pgx/v5` | Postgres | the standard library has no driver |
| `github.com/emersion/go-smtp` | receiving mail | a protocol with many odd clients, open to the network |
| `github.com/emersion/go-sasl` | login for SMTP and IMAP | used by the two mail modules |
| `github.com/emersion/go-message` | reading mails | nested parts, encodings and old character sets |
| `github.com/emersion/go-imap/v2` | fetching mailboxes | a large protocol. Still a beta: update with care |
| `github.com/coreos/go-oidc/v3` | single sign-on | checking tokens must be right |
| `golang.org/x/oauth2` | single sign-on | belongs to go-oidc |
| `github.com/prometheus/client_golang` | metrics | the reference implementation |
| `golang.org/x/text` | character sets, Unicode normalization | not in the standard library |
| `golang.org/x/image` | WebP, TIFF and BMP, scaling | not in the standard library |
| `golang.org/x/sys` | hiding a typed recovery key on Linux, macOS and Windows | three system calls that the standard library does not have; pgx and others need the module anyway |
| `golang.org/x/net` | parsing HTML in mails | only the package `html` |

Written on the standard library instead of using a module: routing, configuration, migrations, job queue, vectors as text, e-invoices, Web Push, JMAP, eSCL, ISO 9660, S3 and the encryption of backups, session handling and encryption of secrets.

## Programs

Called as separate processes, with a time limit and a private directory:

| Program | For |
|---|---|
| `pdftotext`, `pdftoppm`, `pdfinfo`, `pdfdetach` (poppler) | text, page images, attachments of PDFs |
| `qpdf` | repair, decrypt, split and merge PDFs |
| `tesseract` with `deu`, `eng`, `osd` | text recognition on your own server |

Optional: [Gotenberg](https://gotenberg.dev) as a separate service, to convert Office files.

## Postgres extensions

`vector` (pgvector) for the search by meaning, `pg_trgm` for names with typing errors.

## Web app

React, TanStack Router and Query, Radix UI (accessible dialogs and menus), Tailwind CSS, i18next, pdf.js, Lucide icons and the typeface Instrument Sans, all built into the binary. The app loads nothing from other servers. Exact versions are in [`web/package.json`](../web/package.json). Charts, document scanning, the service worker and the fox are our own code.

## Images

| Image | For |
|---|---|
| `alpine` | base of our image |
| `node`, `golang` | building only |
| `pgvector/pgvector`, `ghcr.io/cloudnative-pg/postgresql` (`standard`) | Postgres with pgvector |
| `gotenberg/gotenberg` (`libreoffice`) | optional |
