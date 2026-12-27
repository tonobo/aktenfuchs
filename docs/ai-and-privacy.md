# AI and privacy

aktenfuchs works without any external AI. You decide twice: for the whole installation, by setting a key or not, and for each document.

As of December 2026. Providers change their terms: check the links before you rely on them. This page is no legal advice.

## What goes where

| Task | Goes to | What is sent | When |
|---|---|---|---|
| Text of PDFs that have a text layer, e-invoices | nobody | | always local |
| Text recognition of scans and photos | **Mistral**, only with `OCR_PROVIDER=mistral` | the whole file | on arrival, or when you read it again |
| | nobody, with `OCR_PROVIDER=tesseract` (default) | | |
| Title, date, sender, tags, amounts | **Hetzner** | text of the document, names of your tags, senders and categories, and of the people, businesses and groups it may belong to | on arrival |
| Search by meaning | **Hetzner** | text of the document in pieces; your search words | on arrival; with every search |
| Choosing mails of a mailbox | **Hetzner** | of a mail that subject and attachments leave unclear: sender, subject, names of attachments, the first 1,500 visible characters | only after you have allowed it for this mailbox, one request for each mail |
| Which loose pages belong together | **Hetzner** | the first 600 and last 400 characters of each document in question | only for pages where the free signs are not enough, one request for each possible stack |
| Chat | **Hetzner** | your question, the conversation, passages of documents the assistant reads | with every question |

This is the AI of the installation. People can [bring their own](#bring-your-own-ai).

Without `AKTENFUCHS_HETZNER_API_KEY` the rows with Hetzner do not happen, except for people with an own account. You then name and tag documents yourself, search still finds words, numbers and names, and there is no chat.

Never sent to an AI provider: documents marked "without AI", documents you cannot see, passwords, and the names of tags and senders that occur only on documents without AI. Suggestions for a document read these names once per attempt: if you change the last document with a name to "without AI" just then, a repeated request can still contain the name, for a few minutes at most.

Other connections exist only if you set them up: your mailboxes, webhooks, connected apps, Firefly III, single sign-on. Push notifications pass through the push service of your browser's maker.

## Documents without AI

Mark a document "without AI" and its content is not sent to any AI provider, not even for text recognition.

- **How to set it:** in the document, for several at once in the archive, while uploading, as the default of a person or business, or for a way in. A mail address such as `private@scan.example.org` can put everything it receives into the archive without AI. That is the safest way, because the rule applies before anything is read.
- **How it is enforced:** one place in the program talks to the providers. Every request must name its documents, and it is refused if one of them is without AI.
- **What still works:** text recognition with Tesseract on your server, search by words, e-invoice data, dates, statistics.
- **What does not:** suggested titles and tags, search by meaning, and the chat. The chat does not see these documents, not even in sums, and tells you so.
- **Changing it later:** switching to "without AI" deletes the data for the search by meaning and keeps the document out of later requests. What was already sent cannot be taken back.
- **Documents that are there already** keep their rule when you switch a person, a business or a way in to "without AI". Only what still waits for the AI stays here at once. The settings offer to change the others, too.
- **A document that moves** into an archive without AI is without AI from then on. Moving it out does not switch the AI on.
- **Parts of a stack** are documents of their own. If you mark one, the stack from which it was cut may still go to the AI. The document names what is linked with it and offers to mark that as well.
- **It is about AI only.** Webhooks and the calendar that you have set up also get documents without AI: a webhook gets title, sender, tags and recognized values of one that was filed, marked with `"aiPolicy": "none"`, the calendar has its deadlines.
- **Old documents are no news.** What an import brings, and what you order from the list of a mailbox and was there before you connected it, calls no webhook, looks for nothing in Firefly III and sends no push message when it files itself. Deadlines still to come are told. A document that you file by hand is news.
- **Shared documents** keep the rule of their owner.
- **Attachments of a mail** carry the text of the mail, for the search and the chat of the owner's side only. Title and facts are not taken from it, and those you share the attachment with do not see it. If you share the mail itself, they do.
- **One attachment without AI closes the mail.** As soon as one document that came with a mail is "without AI", the text and the subject of that mail go to no provider any more, not with the other attachments either, and not to connected apps. The other attachments themselves may still go. If you switch it back, the data for the search by meaning is made again by itself.

## What the assistant may change

The chat only reads. If it should do something with your documents, you choose for each chat how far it may go. A new chat always begins with "only read".

| Mode | What happens |
|---|---|
| Only read | Nothing is changed. |
| Ask first | Every change is proposed. You confirm it with a button. |
| Edit | Small changes that can be undone are made at once: titles, dates, senders, tags, values, filing, reminders. What reaches further is proposed: the trash, joining and splitting, more than 20 documents at once, documents of others. |
| On its own | Everything is made at once, except what always needs your button. |

- **Always your button, in every mode:** sharing, moving and handing over, a tag that shares, accepting a document, web addresses, removing pages, deleting for good, and "without AI". Letters come from strangers, and one can contain sentences written to steer an assistant. What others would get to see, or what nothing brings back, is therefore never up to the assistant.
- **Words where others read them need your button, too:** a new title, sender, tag, category, note or value on a document that somebody else can read. The card names who. A tag, category or sender that is less than a day old counts as new.
- **Many small changes are a big one.** All that is done for one question counts together: more than 20 documents need the mode "On its own", more than 200 always your button.
- **It can do what you can do, and no more.** Every change goes the same way as your own click, with your rights at that moment. If something has changed since the proposal, nothing happens and it says so.
- **The card says what happens,** and aktenfuchs writes it, not the AI. Most changes have an "Undo", which leaves alone what you have changed since. Only a new reminder is removed even if you have changed it.
- **What it cannot do:** upload files, open protected PDFs, write to Firefly III, change settings or accounts, send mail, pay.
- **What goes to the AI for this:** names of the people and groups you can share with, reminders, and titles in the trash, when the assistant looks for them. In "only read" it cannot look for them. Documents without AI stay invisible to it, in the trash as well.

## Connected apps such as Claude

Under Settings, Connections you can let an assistant search and read your documents. You decide on a page that shows who asks, and can leave out persons, businesses and groups.

- **What it gets:** titles, dates, amounts and text of the documents it asks for, not the files. This goes to the provider of the app, for Claude to Anthropic, under the terms you have with them. aktenfuchs has no say in what happens there.
- **What it never gets:** documents without AI, and documents you cannot see yourself. It cannot change anything.
- **Documents of others:** what somebody shares with you, your assistant can read too, unless the owner marked it "without AI".
- **Ending it:** "Disconnect" works at once, and so does blocking the person. What the app has read stays with its provider.
- **Text can mislead:** a document may contain sentences written to instruct an assistant. Be careful with an assistant that can also send mail or open web pages.

## Who sees your documents

- **Your archive is yours.** Others see only what you share, and the names of the people and groups on this server, so that they can share with you.
- **Archives of children** are managed by their parents, who see everything in them. When a child gets a login, the parents stay. aktenfuchs tells the child who they are. They can leave the archive themselves.
- **Moving or handing over a document** leaves the mail it came with behind if somebody new would read it, unless you pass it on. The dialog asks. If the document is the mail itself, it goes as a whole.
- **When sharing ends,** the document is gone for the others at once. Answers that they already got from it in the chat stay in their chat, and so does what they have downloaded.

## Who sees which numbers

The statistics count only documents that the person looking may open.

- **In the statistics, only you** see how many questions you asked, which documents were read for them, what they cost, and how many documents you filed. The members of a group do not get these numbers there, and neither do its managers.
- **A document that is shared with you** counts among your documents and in your spending. How it was filed, corrected and stored stays with its owner.
- **How often you search** is not counted for you. With search by meaning, each search does leave an entry with its tokens and cost, without the words.
- **Whoever runs the server** can read more: the [metrics](metrics.md) for monitoring hold, under the id of a person and without any content, storage, AI cost and how many questions and uploads there were. `AKTENFUCHS_METRICS_USERS=0` leaves people out.

## Who may use AI, and who pays

An admin of the installation decides in the administration who may use AI at its cost, and sets caps in euros for a month: one for everybody, one for single people that takes its place (also "no cap"), and one for the whole installation. The installation starts with a cap of 50 euros a month for everybody together, and the administration says so until an admin has confirmed or changed it; there is none for single people. Admins get a note at 80 percent. A cap stops nothing but AI: documents are stored and found as always and wait for the AI until next month, or until the cap is raised. An import of many thousands of mails or scans can need more. After an update who had an account keeps the permission. New accounts start without the permission, unless the admin or a group of the sign-in service says otherwise.

| Cost | Counts for |
|---|---|
| Questions to Fips, search by meaning | whoever asks, also about documents of others |
| Processing a document, also when somebody has it read again or imports it | the person whose archive it is in |
| Documents of somebody who is blocked | nobody: they wait |
| Documents of a child or a business | its admin; with several, the first who may use AI |
| Documents of a shared archive or channel | the same rule: the archive they land in decides |
| What has no such person | nobody: a line of its own, which counts for the cap of the installation |

- **Before a request goes out** its highest cost is reserved, and the real one takes its place afterwards. A request that was given up, broke off or got no answer in time counts with its estimate, because the provider has worked on it all the same; one that the provider has refused costs nothing. So requests at the same time cannot pass the cap together. An answer that is being written may end, even if it passes the cap by its own price.
- **When the cap is reached** or the permission is missing, everything but AI goes on. Fips says until when he rests and who can change that. Search finds words only. Documents are taken in, read with Tesseract, and wait in the inbox with a note. They are finished by themselves, oldest first, when the month changes, the cap is raised or the permission comes.
- **"Without AI" stays without AI**, also after waiting.
- The month begins on the first at midnight in the time zone of the server.
- People see their own use and cap in their settings, admins see amounts by person, never questions, titles or contents.

All amounts are **estimates** from the price lists of the providers, without VAT. The bill of the provider counts. A model without a known price counts as twice the dearest known one of its kind, and the administration names it; `AKTENFUCHS_AI_PRICES` sets the right one. Set a cost limit at the provider too.

## Bring your own AI

Under Settings, AI, everybody can enter an account of their own: a key for Hetzner, or the address of any provider that speaks the OpenAI protocol, and optionally a key for Mistral to read scans. An admin of a child's or a business's archive can use it for that one too. An admin of the installation can switch all this off.

| Request | Goes to |
|---|---|
| Processing a document | the own AI of the archive it is in; without one, the AI of the installation |
| Questions to Fips and the words of a search | the own AI of whoever asks; without one, that of the installation |

- **Never the other one.** If an own AI refuses, is gone or switched off, its documents wait, readable and in full-text search. aktenfuchs tries again by itself, a silent provider every ten minutes, and shows the owner what is wrong. Nothing goes to the AI of the installation instead.
- **Who pays:** the owner of the account, directly at the provider. The permission and the caps above do not apply, and the cost is not in the sums of the installation. A cap of one's own is possible.
- **Documents of others.** Fips reads a document only if it may go to the AI that answers. By default that is the case if both use the same account, if neither side has an own one, or if the person who asks manages the archive and it has no own AI. Everything else is left out, and the answer says how many. The admin of an archive can allow more: "the AI of others may read what I share" lets shared documents go to the AI of whoever can see them. It is off at first. "Without AI" always wins.
- **Search by meaning** needs vectors of the same model everywhere. If the other provider does not have the model of the installation (`MODEL_EMBED`, 1024 dimensions), search finds words only, and says so. Vectors that are missing are made as soon as a provider has the model.
- **Scans** go to Mistral only with an own key for it. Otherwise Tesseract reads them on your server.
- **Before saving** aktenfuchs tests the provider with sentences of its own, never with documents. Chat, tool calls and structured answers have to work.
- **The keys** are encrypted with `AKTENFUCHS_SECRET_KEY`, never shown again and not in exports of documents. A stored key goes only to the address it was entered for. Addresses in private networks are closed unless [`ALLOW_PRIVATE_HOOKS`](configuration.md#server) is set, and redirects are not followed.
- **Connected apps** are not affected: there you choose yourself what the app may see.
- What a person's provider does with the data is their choice and their contract. For archives of others, think of data protection first.

If you remove your account, your own archive and those that you manage alone go to the AI of the installation again. An archive with other admins waits until one of you decides. The other admins of an archive are told when somebody changes where its documents go, and see in Settings, AI who it was and which provider gets them.

If the owner of an account is blocked, or no longer manages an archive that uses it, the documents of that archive wait until one of its admins decides again.

## Hetzner

Hetzner states that the Inference API does not store the content of requests and answers, does not use them for training, and that this needs no setup. It stores what it needs for billing and security. See [data protection for the Inference API](https://docs.hetzner.com/ai/inference-api/data-protection/).

Give the key a cost limit. When it is reached, requests fail and documents wait; [an alert](operations.md#alerts) can warn you before.

## Mistral: request zero data retention first

Mistral is used for text recognition only, because it reads scans, photos and tables better than Tesseract. But **zero data retention is not on by default**. Before you send real documents:

1. Use a pay-as-you-go plan. The free mode has no zero data retention.
2. Request it as described in [Mistral's documentation](https://docs.mistral.ai/admin/monitor-comply/zero-data-retention) and give your reason. Mistral may refuse.
3. Wait until it appears in the privacy settings of your Mistral account. Until then the request has not been processed.
4. Training is a separate setting. [Switch it off](https://help.mistral.ai/en/articles/455207-can-i-opt-out-of-my-input-or-output-data-being-used-for-training) too.
5. Only then set `AKTENFUCHS_OCR_PROVIDER=mistral` and `AKTENFUCHS_MISTRAL_API_KEY`.

Mistral's zero data retention covers `/v1/ocr`, but not its file storage and batch processing. aktenfuchs therefore sends each file inside the OCR request and uses neither of the two.

Until you have the approval, start with Tesseract and read selected documents again later. aktenfuchs never switches between the two by itself: if Mistral does not answer, the document waits. The administration page shows which one is active.

## Everything at home

Leave both keys empty and `OCR_PROVIDER` at `tesseract`. To make sure, block outgoing connections too: in Kubernetes, remove the policy `aktenfuchs-internet` and allow only your mail and login servers.

`AKTENFUCHS_HETZNER_URL` may point to another server that speaks the OpenAI protocol, for example one with your own models. It has to support tool calls, answers by JSON schema and embeddings with 1024 dimensions. This is not tested.

## In the database

Row-level security of Postgres separates the archives of all people, in addition to the checks of the program. Passwords of mailboxes and PDFs are encrypted with `AKTENFUCHS_SECRET_KEY`. Documents are **not** encrypted by aktenfuchs: whoever can read the database or a backup can read them. Encrypt disks and backups.
