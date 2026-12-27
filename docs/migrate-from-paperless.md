# Moving from paperless-ngx

You can run both next to each other for as long as you like. The import only reads the export of paperless-ngx and never changes paperless.

## What comes along

| paperless-ngx | aktenfuchs |
|---|---|
| original files | unchanged |
| recognized text | taken over, no new text recognition. Documents without text are read again. |
| title, date, date added, correspondent, tags | the same; tags can be renamed, merged and dropped |
| document types | tags or categories |
| custom fields | amounts, dates, numbers and links of the document; links between documents are restored. A value that does not fit, such as "about 30" for an amount, is kept as text, and the report names it. |
| notes, archive serial number | text and number of the document |
| owner | the person or business the document belongs to |
| groups | shares with a group, a person or a business, or a business that owns the documents |
| archive files, thumbnails | made anew; the PDF of Office files is taken over |
| versions of a document (paperless 3) | the newest file, with title and tags of the document |
| access for single users | **not** taken over, the report lists these documents |
| trash | **not** taken over |
| storage paths | **not** taken over, the documents are the same without them |
| workflows, mail rules, saved views, users, passwords | **not** taken over, set them up again |

Tags that only marked a processing step, such as "to be checked by AI", should stay behind: aktenfuchs has a status for that.

## Before you start

1. **Create the people, businesses and groups** in aktenfuchs. The import assigns documents to them.
2. **Decide who owns what.** In aktenfuchs, every document belongs to exactly one person or business and can be shared. Look for documents without an owner in paperless and decide where they go.
3. **Decide what stays without AI.** The rules must be ready *before* the import: afterwards the texts go to the AI provider, and that cannot be taken back. See [ai-and-privacy.md](ai-and-privacy.md).
4. **Make a backup** of both systems.

## Export from paperless

```sh
docker compose exec webserver document_exporter ../export
```

This is the paperless command for a standard Docker installation; [its documentation](https://docs.paperless-ngx.com/administration/#exporter) explains the options. The import reads directories and `--zip` files, also with `--split-manifest` and `--use-folder-prefix`. Only `--data-only` does not work, because the files are missing. A passphrase does no harm: it only encrypts passwords, which are not taken over.

## Import

Make the export readable for aktenfuchs. With compose, mount it read-only into the container and run the commands there, in a directory you can write to.

### 1. Write the mapping file

```sh
aktenfuchs import-paperless --write-mapping mapping.json /import
```

The file lists the owners, groups, tags, document types and custom fields of your export with the number of documents, and explains each part. Lines that start with `//` are comments. Replace every `"?"`.

| Part | Says |
|---|---|
| `owners`, `noOwner` | who gets the documents of a user, by name or id; `"-"` leaves them behind |
| `groups` | `{"share": "Parents", "permission": "read"}` or `{"owner": "Example Shop"}` |
| `assign` | other owners for some documents, for example `{"to": "Child", "tags": ["school*"]}` |
| `noAI` | documents that never go to an AI provider, for example `{"tags": ["medical*"]}` |
| `tags`, `dropTags`, `mailTags` | new names, tags to drop, tags that say which mailbox a document came from |
| `correspondents`, `documentTypes`, `customFields` | new names and places |
| `notes`, `archiveNumber` | the names they get, `"-"` drops them |
| `keepInbox` | documents with an inbox tag stay in the inbox (`true`), or all are filed |
| `classify` | ask the AI for what paperless does not know, such as category and amounts |
| `timeZone` | the time zone of paperless |
| `source` | the name of this paperless. If you import from two installations, give each its own: the numbers of their documents are the same. |

In `assign` and `noAI`, a rule fits if all its conditions do: `owners`, `groups`, `tags`, `correspondents`, `documentTypes`, `titles`, `documents` (numbers in paperless). `*` stands for any text, upper and lower case do not matter, and the names are those of paperless, also of tags you drop.

### 2. Dry run

```sh
aktenfuchs import-paperless --mapping mapping.json --dry-run /import
```

This reads all files, compares them with the checksums of paperless and changes nothing. The report says how many documents each person gets, how many of them without AI, which tags stay behind, and which documents (by number in paperless) are missing, damaged, too large, in the trash of aktenfuchs or there already, and which values do not fit. The import itself says the same. Repeat it until there are no open points: with open points nothing is imported. A rule under `noAI` that fits no document is an open point as well, because it is probably a typing error.

If a tag is shared in aktenfuchs, its imported documents are visible to the others at once. The report names these tags.

### 3. Try a few documents

```sh
aktenfuchs import-paperless --mapping mapping.json --limit 20 /import
```

Look at them in the app. If one has the wrong owner, correct the mapping **and** move the document by hand: what was imported once stays where it is. The next dry run lists the documents whose owner in the mapping is another one now, until you have moved them.

### 4. Import everything

```sh
aktenfuchs import-paperless --mapping mapping.json /import
```

- It takes at most 200 MB per minute, change that with `--rate` (0: no limit).
- You can stop it with Ctrl+C and start the same command again. It goes on where it was.
- What was imported once is not imported again, even if you delete it, move it or give it to somebody else in aktenfuchs. Later changes in paperless are not taken over, with one exception: a new `noAI` rule also applies to documents that are already here.
- If the same file was there before, for example uploaded by hand, it stays as it is. The report lists it. If it lies in the trash, it is not imported: restore it or delete it for good, and start the import again.
- Files larger than `MAX_UPLOAD_MB` are not imported. Raise the limit and start the import again.
- Nobody is notified, webhooks are not called, and dates that have passed are not reminded of.

### 5. Let the AI catch up

Amounts, categories and the search by meaning are added in the background. With 100 requests a minute, thousands of documents take hours; the queue is visible in the settings.

## Check the result

- Compare the number of documents per person with paperless. The report of the import explains the difference: duplicates, missing files, trash and older versions.
- Run `aktenfuchs check` once the queue is empty.
- Open some documents of each kind: a scan, a mail, a long contract, one with custom fields.
- Log in as a second person and make sure that they see what they should, and nothing else.
- Look for three documents you know well, by a word in the text.

## Switch over

Move the ways in one at a time, starting with the least important one:

1. Point the scanner to its new address, see [scan-to-mail.md](scan-to-mail.md).
2. Switch off the mail rule in paperless, then add the mailbox to aktenfuchs. Two systems on the same folder take mails away from each other.
3. Run the export and the import once more for what arrived in between.
4. Watch it for a few weeks, with a working [backup](backup.md), before you shut down paperless. Keep its last export.
