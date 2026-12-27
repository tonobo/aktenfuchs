# aktenfuchs

<img src="web/public/icons/icon.svg" alt="" width="96">

**The document archive for your household that files things by itself.** Scan a letter, forward a bill, take a photo: aktenfuchs reads it, names it, tags it and finds it again. Ask it questions, and it answers with sources. It runs on your own machine.

- **Everything comes in on its own:** upload, phone camera, Android share menu, mailboxes, scan-to-mail from the printer, network scanners, watch folders.
- **Read and sorted:** title, date, sender, tags, amounts and deadlines. German e-invoices (ZUGFeRD, Factur-X, XRechnung) are read exactly, not guessed.
- **Found again:** search by words, by meaning and by exact numbers. Or ask in the chat: "What did we pay for electricity in 2025?"
- **Yours, and shared when you want:** everybody has an archive of their own. Share a document, a tag or everything from one mailbox with another person or a group.
- **Your rules for AI:** external AI is optional. Mark a document "without AI" and its content never leaves your server.
- **Easy to run:** one Go binary and one Postgres database, files included. German and English, light and dark, on phone and desktop.

| | |
|---|---|
| ![The archive: documents by month, with sender, tags, amount and who else sees them](docs/images/archive.png) | ![A document: its pages next to title, sender, date and the recognised details](docs/images/document.png) |
| ![The chat answers a question and links the page it found the answer on](docs/images/chat.png) | ![Statistics: spending by month, by category and by sender](docs/images/statistics.png) |

<p align="center">
<img src="docs/images/phone-inbox.png" alt="The inbox on a phone" width="260">
<img src="docs/images/phone-deadlines-dark.png" alt="Deadlines on a phone, in dark mode" width="260">
</p>

## Try it

You need Docker and `make`.

```sh
make demo
```

This builds the image, starts an invented family with their documents and prints the logins. Open <http://localhost:8080>. The AI in the demo is a fake one, so nothing leaves your machine and no key is needed. `make demo-down` removes everything.

## Install it

```sh
make env   # writes .env with random secrets
make up    # http://localhost:8080, the login is in .env
```

Then add a certificate and a domain, connect your printer and mailboxes, and switch on AI if you like:

| Guide | |
|---|---|
| [Operations](docs/operations.md) | Compose, Kubernetes, updates, metrics and alerts |
| [Settings](docs/configuration.md) | every environment variable |
| [AI and privacy](docs/ai-and-privacy.md) | what goes to which provider, and how to keep documents at home |
| [Scan to mail](docs/scan-to-mail.md) | connect a printer, with notes for Kyocera |
| [Backup and restore](docs/backup.md) | and how to prove that a backup works |
| [Moving from paperless-ngx](docs/migrate-from-paperless.md) | |

## Browsers

The web app needs Safari 16.4 (iPhone with iOS 16.4), Chrome or Edge 111, Firefox 128 or newer. Without `https` it opens too, but installing it, working offline, the camera view and push messages need a certificate; only `localhost` works without.

## Develop

Go 1.27, Node 22 and Docker; for the PDF and OCR tests also `poppler`, `qpdf` and `tesseract` with German.

```sh
make dev     # server and web app with reload on http://localhost:5173
make test    # needs the database of "make db"
make e2e     # the whole app in a browser, against the demo; needs it too
make lint
```

`make` lists all targets. Start reading with [architecture](docs/architecture.md), the [API](docs/api.md), the [design system](docs/design-system.md) and [why each dependency is there](docs/dependencies.md).
