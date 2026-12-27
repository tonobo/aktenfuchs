# Backup and restore

Everything is in two places:

1. **The database.** It holds everything: documents, texts, settings, users.
2. **`AKTENFUCHS_SECRET_KEY`.** It is not in the database. Without it documents are readable, but all stored passwords (mailboxes, PDFs, Firefly III) are lost and push notifications have to be allowed again.

There are two kinds of backup, and you want both:

| | Protects against | Goes back to |
|---|---|---|
| [Encrypted snapshots](#encrypted-snapshots-that-nobody-can-delete) at another place, made by aktenfuchs | mistakes, a broken server, fire, theft, and somebody who takes over the server | any day, week, month or year that is kept |
| A dump or archive of the database, [with compose](#with-compose) or [with CloudNativePG](#with-kubernetes-and-cloudnativepg) | mistakes, a broken database | with CloudNativePG any minute |

A dump on the same server is gone together with the server.

## Encrypted snapshots that nobody can delete

aktenfuchs copies everything once a day into a bucket of an S3 object store: all documents, users, shares and settings of all people and businesses, and `AKTENFUCHS_SECRET_KEY`. Every snapshot is complete, but only what is new is sent. Two things make it safe:

- **The bucket refuses to delete.** With Object Lock in the mode COMPLIANCE nobody can delete or change an object before its time is over, also not with the access key of the server, and not with your account at the provider's console. After that time anybody can whose key may delete versions. So aktenfuchs reads the locks back from the store and makes them longer all the time.
- **The server cannot read it.** It knows only public keys. Reading takes a *recovery key*, which is on paper or in a password manager, but never on the server.

### What it protects against, and what not

| | |
|---|---|
| Somebody encrypts or deletes everything on the server | Protected. The snapshots from before stay. An alarm says that unusually much was changed. |
| Somebody steals the access key of the bucket from the server | They can hide objects behind delete markers and store other things, which raises an alarm. They cannot destroy anything before its lock ends, and they cannot read anything. If the key may delete versions, they can destroy what has no lock or an ended one **at once**, also other things in the same bucket and, with a key for a whole project, in its other buckets. |
| Somebody copies the bucket, or the provider is curious | They see sizes, numbers, times and which objects belong to which snapshot. No names, no contents. |
| The server is taken over and nobody notices for a long time | The attacker sees what is on the server anyway, and later snapshots contain what the attacker puts there. **Old ones stay as they were**, as long as they are kept and locked. With the usual settings the lock is always between 60 and 90 days ahead. Yearly archives can have a longer one. After that time an attacker who still has the access key can delete what is left. **The server's own alarms do not count then**, because the attacker can keep them quiet: let [another machine](#5-let-another-machine-look) look every day. |
| Somebody finds a recovery key | Any single recovery key opens **everything of everybody**, all people and businesses on the server. With the key **and** access to the bucket or a copy they can read everything. Remove the key, see below, and change the access key. |
| All recovery keys are lost | **Nothing helps. Nobody can open the backup.** While the server still runs, set up new keys and a new target. |
| The account at the provider is closed, or not paid | Not protected. The provider may delete a bucket with its locks. Keep a second target at another provider, or a copy on a disk at home. |
| Finished exports for download, and files that no document uses | Not in the backup. |

### 1. Make a bucket

It needs **versioning and Object Lock**. Most providers can switch Object Lock on only when the bucket is made. Do not set a default retention: aktenfuchs sets the time of each object.

**Use a project or account at the provider that has nothing but this bucket.** With many providers an access key has full rights on everything in its project. Then the server, and whoever takes it over, can delete all other buckets there, unless those are locked, too.

If your provider can limit what a key may do, make two access keys:

| Key | May |
|---|---|
| for the server | `s3:ListBucket`, `s3:ListBucketVersions`, `s3:GetObject`, `s3:GetObjectVersion`, `s3:PutObject`, `s3:PutObjectRetention`, `s3:GetObjectRetention`, `s3:DeleteObject`, `s3:AbortMultipartUpload`, and to notice changes `s3:GetBucketVersioning`, `s3:GetBucketObjectLockConfiguration`, `s3:GetLifecycleConfiguration`, `s3:GetBucketPolicy`. **Not** `s3:DeleteObjectVersion`: it does not need that. |
| for reading, on the recovery sheet | `s3:ListBucket`, `s3:ListBucketVersions`, `s3:GetObject`, `s3:GetObjectVersion`, `s3:GetObjectRetention` |

With some providers a policy of the bucket can take away rights that the key has from its project. That helps against mistakes, but do not count on it: a key with full rights can remove the policy, delete, and put the policy back. **A policy that was removed or lifted for a while leaves no trace.** aktenfuchs compares it once a day and sees only what is there at that moment.

So with a key that has full rights **only the time of a lock protects**. A version without a lock, or with one that has ended, can be deleted at once. The test during the setup finds out whether the key can do that, and `aktenfuchs backup status` says so. *Protected* means only that the last test could not delete, shorten or weaken what is locked; look at the date until which everything is locked as well.

aktenfuchs decides which snapshots go, and hides what none of them needs. A **lifecycle rule** of the bucket then deletes hidden versions later: `NoncurrentVersionExpiration` with at least 30 days, and `ExpiredObjectDeleteMarker`. Without it nothing is lost, but the bucket only grows. `--cleanup-days 30` sets it for you, if the key may `s3:PutLifecycleConfiguration` during the setup. If the bucket has other rules, it refuses, and you add this one yourself. **Never use a rule that deletes objects by their age** (`Expiration` with `Days`): a file from the first day still belongs to the newest snapshot. aktenfuchs reports such a rule.

### 2. Set it up

**In the web app:** *Settings, Administration, Backup*. An administrator enters the address and the access key of the bucket, reads what the test has found, names at least two recovery keys, and keeps and confirms one after the other. Nothing else is needed.

- A key is shown once, as text and as a QR code, to print, copy or save. Then it is typed or pasted in again **from where it was kept**. Until two keys are confirmed there is no backup, and the page says so.
- Whoever leaves the page before that is asked first. The server cannot show the key again. Afterwards the page offers to confirm the keys that were kept, or to start with new ones; that is possible only as long as nothing has been backed up.
- **The browser is one more place that sees the keys**, next to the server and a proxy that ends TLS in front of it. The page keeps them in memory only, not in its storage, cache or addresses, and drops them after the confirmation. The clipboard, the downloads folder and the queue of a printer are yours to clean up. Use a computer or phone that you trust, without foreign browser extensions. If that is not good enough, [make the keys elsewhere](#recovery-keys-that-the-server-never-sees).

These are only on the command line: ending the backup on purpose (`backup end`), targets in your own network, keys that the server never sees, and other times for locks and snapshots.

**On the command line:**

```sh
aktenfuchs backup setup                                            # asks for everything
docker compose exec app aktenfuchs backup setup                    # with compose
kubectl -n aktenfuchs exec -it deploy/aktenfuchs-worker -- aktenfuchs backup setup   # with Kubernetes
```

1. It makes two recovery keys and shows each one **once**. Print or write them down, then type them in again. **These keys are made on the server and typed into it.** aktenfuchs does not store them, but whoever controls the server at that moment can see them. If you do not want that, make them on [another computer](#recovery-keys-that-the-server-never-sees) first.
2. It asks for the address and the access key of the bucket. In scripts use `--access-key-file`. There is no flag for the key itself, since other users of the machine could see it.
3. It stores a few small objects and one of 16 MiB, which is sent in parts, and then tries to delete, overwrite, shorten and weaken them. Some stores forget the lock of an object that was sent in parts; aktenfuchs reads every lock back and sets it again. Only what is still there afterwards counts, not what the store answers. A target that does not hold is not used, unless you insist with `--allow-unlocked`. The test runs again a day later, because a new bucket can behave differently at first, and then every month. The objects stay locked for some minutes, in the folder `test`. A test that breaks off because the store cannot be reached changes nothing: the last result stays.

Until there is a backup, and whenever the newest snapshot is older than 36 hours or a check finds something, administrators see a note on the start page. If you really want none, or back up in another way, run `aktenfuchs backup end`.

| Flag | |
|---|---|
| `--lock-days 90` | how long nobody can delete an object, at least 45. When a third is over, aktenfuchs makes the lock of everything that is still needed longer, so at least 30 days are always left. |
| `--year-lock-days` | the same for yearly archives, for example 3650. **You pay for that time, and nobody can shorten it.** |
| `--keep-daily 7 --keep-weekly 5 --keep-monthly 12` | which snapshots stay. The first one of every year stays for good. |
| `--hour 2` | when it runs, in the time zone of the server (`TZ`) |
| `--cleanup-days 30` | set the lifecycle rule |
| `--private` | the target is in your own network |

The first snapshot of a year is a **yearly archive**. It also has a [readable export](#exports-are-something-else) of each person and business as a ZIP file.

**Space:** the first snapshot is about as large as all files. Later ones add only what is new and some MB of tables. Each yearly archive adds about the size of all documents once more, and stays for good: with 5 GB of files, the first snapshot needs about 10 GB, and every year adds 5 GB and the new documents. On a fast computer without a real network, 5 GB took 100 seconds, and the next day 3.

The role `worker` makes the snapshots. It needs free space in its temporary directory for the compressed tables without the files, for new files of up to 512 MB, and for the texts and pages that aktenfuchs generates for a yearly archive. What belongs to the snapshot is encrypted there. **While a yearly archive is made, titles and texts of the documents are there in readable form**; the files themselves and the ZIP files are not. The temporary files have no name, so nothing is left when the process ends, also after a crash; the space on the disk is not overwritten. Use an encrypted disk or a `tmpfs` if that matters. One stopped in the middle goes on where it was. If one fails, it is tried again every hour.

#### Recovery keys that the server never sees

On another computer, once for each key:

```sh
aktenfuchs-backup key               # shows a key, has it typed in again, and then shows its public half
```

Then on the server:

```sh
aktenfuchs backup setup --public-keys                          # asks for the two public halves instead of making keys
aktenfuchs backup key add --public-keys --names Safe           # later; asks for an existing recovery key
aktenfuchs backup key add --public-keys --from-now-on --names Safe
```

A public half starts with `AFP1-`, is one line of about 1,600 characters and no secret. Compare the id that both programs show. With `--from-now-on`, which exists only as a command and not in the web app, nobody types a recovery key into the server at all. The new key then opens only later snapshots, and the next one is sent as a whole. Never use `backup verify` or `backup proof` with a key **on the server** either: run `aktenfuchs-backup verify` elsewhere and enter only its code.

The server makes the key pair that a snapshot is encrypted for, seals its private half for the recovery keys, and forgets it. A server that was taken over **before** the setup could keep it, or send something useless. Only `verify` with a recovery key shows the second.

### 3. Keep the recovery keys

- At least two, in **different places**: printed in a safe, with somebody you trust, in a password manager.
- A password manager that runs on the same server or in the same cluster **must not be the only place**. If the server is gone, so is the key.
- Next to the key, write down where the bucket is and which version of aktenfuchs runs. A restore needs four things: a recovery key, the address of the bucket, an access key that can read, and aktenfuchs in the version of the snapshot or newer. The address is endpoint, region and name, as `setup` and `status` show them. The program finds the folder in the bucket by itself. The *recovery sheet* can have this as a second code, with the access key for reading: in the web app under *Sheet for emergencies*. **A sheet with both codes is enough to read everything.** Keep it like the documents themselves. If you want two halves, print the codes on two sheets and keep them apart. aktenfuchs refuses an access key that can write.

The web app adds, confirms and removes keys on the same page. On the command line:

```sh
aktenfuchs backup key add --names "Safe,Parents"     # an existing key opens the older snapshots for the new ones
aktenfuchs backup key confirm --name Safe            # type one in again
aktenfuchs backup key remove --name Parents
```

After `key remove` the next snapshot is encrypted for a new key pair and sent as a whole. **The removed key still opens the snapshots from before**, because nobody can change those.

### 4. Prove that it works

Every month, best on another computer:

```sh
aktenfuchs backup verify            # reads and decrypts the newest snapshot, writes nothing
aktenfuchs backup proof             # enter the code that verify has shown
```

The code can also be entered in the web app, under *Confirm a test*. It is inside the encrypted snapshot, so only somebody with a recovery key knows it. After 30 days without a proof there is an alert. Once a year, also [restore](#restore-a-server) into an empty database.

aktenfuchs itself checks after each snapshot, without any recovery key, whether every object is there and visible, whether the bucket is set up as before, and whether 25 random objects still have their checksum. It reads the locks of all manifests and key files and of a seventh of the objects, at least 200, from the store, so every lock is read once a week. One that is shorter than before is set again and reported.

### 5. Let another machine look

Whoever takes over the server can also keep its alarms green. **Then only a check from outside counts.** Run this every day on a machine that the server cannot reach, with an access key that can only read:

```sh
aktenfuchs-backup check --endpoint https://s3.example.org --region eu-1 --bucket my-backup --access-key-file /etc/aktenfuchs-check/access
```

It needs no recovery key. It looks at when the store got the newest snapshot (`--max-age 36h`), whether everything that snapshot wants to keep is there and nothing was hidden or replaced, and reads **every** lock (`--min-lock-days 28`). If something is wrong, it says so and ends with status 1. That is one request for each object. With a systemd timer:

```ini
# /etc/systemd/system/aktenfuchs-check.service
[Service]
Type=oneshot
DynamicUser=yes
LoadCredential=access:/etc/aktenfuchs-check/access
ExecStart=/usr/local/bin/aktenfuchs-backup check --endpoint https://s3.example.org --region eu-1 --bucket my-backup --access-key-file %d/access

# /etc/systemd/system/aktenfuchs-check.timer
[Timer]
OnCalendar=08:00
Persistent=true
[Install]
WantedBy=timers.target
```

Make sure that you hear of it: add `OnFailure=` with a unit that sends a message, or run it from cron, which mails the output (`aktenfuchs-backup check … >/tmp/out || cat /tmp/out`). Once in a while make it fail with `--max-age 1m`.

It cannot see whether a snapshot can be opened or has sensible contents, since that takes a recovery key. So also run `aktenfuchs-backup verify` by hand every month, on another computer.

### Get documents out of a backup

With a recovery key, on any computer, without a server:

```sh
aktenfuchs-backup list                                             # snapshots
aktenfuchs-backup list --documents --search Stadtwerke             # documents of the newest one
aktenfuchs-backup extract --to documents                           # all documents, by owner, year and sender
aktenfuchs-backup extract --zip 2025.zip --year 2025 --tenant Anna
aktenfuchs-backup extract --archives --snapshot 20260101           # the ZIP files of a yearly archive
```

The same commands are in the server as `aktenfuchs backup list` and so on. The program asks where the backup is: enter the second code of the sheet, the address of the object store (it then asks for the rest), or the path of a folder with a copy. You can also use `--dir`, `--place-file`, or `--endpoint`, `--region`, `--bucket`, `--prefix` and `--access-key-file`. **What it writes is not encrypted.**

#### On a Windows PC

You need one file, `aktenfuchs-backup-windows-amd64.exe` (`arm64` for computers with a Snapdragon processor), and nothing else. `make backup-tools` builds it into `bin/`, also for macOS and Linux. **Keep a copy with your recovery keys**, not only on the server.

1. Double-click it. The file is not signed, so Windows may warn: *More info*, *Run anyway*.
2. Enter the second code of the sheet or the address of the object store, or drag the folder with a copy into the window. Press Enter.
3. Paste the recovery key with a right click. It is not shown. Press Enter.
4. The documents are in the new folder `aktenfuchs-documents` next to the program.

For more, open a terminal in this folder (right click, *Open in Terminal*) and use the commands above with `.\aktenfuchs-backup-windows-amd64.exe`. macOS refuses to open a program from the internet by double click: allow it in *Privacy & Security*, or run `xattr -d com.apple.quarantine` on it.

A phone cannot open the backup, whatever key you have: you need a computer with Windows, macOS or Linux.

### Restore a server

Into a **new, empty** database, before the server has run for the first time. Tables that `aktenfuchs migrate` has made already do no harm, unless the snapshot comes from an older version than they do; then make a new database. If it breaks off, just do it again. The version of aktenfuchs must be the same as that of the snapshot (`list` shows it) or newer.

1. Set up the new installation with new passwords and a new `AKTENFUCHS_SECRET_KEY`, but **do not start it**.
2. Restore:

   ```sh
   docker compose build restore && docker compose run --rm restore      # with compose; starts only the database
   ```

   With Kubernetes apply the secrets, the database and the network policies, but not the job `migrate` or any role. Then start a pod with a terminal and delete it afterwards:

   ```yaml
   apiVersion: v1
   kind: Pod
   metadata:
     name: aktenfuchs-restore
     labels: {app.kubernetes.io/name: aktenfuchs, app.kubernetes.io/component: restore}
   spec:
     restartPolicy: Never
     automountServiceAccountToken: false
     securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, seccompProfile: {type: RuntimeDefault}}
     containers:
       - name: restore
         image: registry.example.org/aktenfuchs:1.0 # yours
         command: [sleep, "86400"]
         env:
           - {name: AKTENFUCHS_DATABASE_URL, valueFrom: {secretKeyRef: {name: aktenfuchs, key: AKTENFUCHS_DATABASE_URL}}}
           - {name: AKTENFUCHS_SECRET_KEY, valueFrom: {secretKeyRef: {name: aktenfuchs, key: AKTENFUCHS_SECRET_KEY}}}
           - {name: AKTENFUCHS_MIGRATE_DATABASE_URL, valueFrom: {secretKeyRef: {name: aktenfuchs-db-app, key: uri}}}
         securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
   ```

   ```sh
   kubectl exec -it aktenfuchs-restore -- aktenfuchs backup restore --secret-key-file -
   ```

   Use `exec` and not `attach` or the log of a pod: it shows a secret, and what `exec` shows is not logged. The restore uses the owner of the database and the login of the server, no superuser. The network policy of the example allows only port 443 to the internet; an object store on another port needs a rule of its own, also for the worker.
3. It asks for the place and a recovery key, restores everything in one transaction, checks all references, and shows the old `AKTENFUCHS_SECRET_KEY`. **Set this key** before you start the server. With another one all stored passwords are lost. Without `--secret-key-file -` the key is written to a new file. If it got lost, [the program without aktenfuchs](#without-aktenfuchs) writes it into its output folder. **If the restore says that everything is restored but the update failed, do not restore again**: solve what it names and run `aktenfuchs migrate`.
4. Start the server and look around. Everybody has to log in again. **Fetching mail, webhooks, Firefly III and reminders are switched off**, because the old server may still run and both would do the same twice.
5. **Look through who has access.** The server is back at the moment of the snapshot, so whatever was ended after it counts again: shares, members of archives and groups, blocked people, old passwords, documents set to "without AI". Nobody but you can know that. The command prints a list of people, members and shares, and administrators find it under Settings > Administration > Backup. Everybody gets a note in the app until they confirm it.

   What lets in whoever has a secret, or sends documents away, does not come back by itself: tokens, calendar addresses, webhooks and Firefly III are off until their owner switches them on again under Settings > Connections. Connected apps and notifications have to be set up again. Handovers that were open at that moment are withdrawn, because whoever accepts one owns the document from then on; offer it again if you still want it.
6. If the sign-on service was lost and set up again, too: `aktenfuchs relink --all`, otherwise it refuses everybody who had an account. See [Accounts and addresses](configuration.md#accounts-and-addresses).
7. When the old server is gone: `aktenfuchs backup resume`, or the button below that list.
8. Set up a backup for the new server, with new recovery keys. It gets its own folder in the bucket and never touches the old one.

To go back in time use `--snapshot`. After an attack use `--at 2026-05-31T12:00` with a time before it: then the backup looks as it did at that moment, whatever was hidden or stored since. This works for `list`, `verify` and `extract`, too.

### When the check of a target finds something

`aktenfuchs backup status` shows it. First of all: **nothing that is locked is lost.** Do not delete anything, do not remove the target, and do not set it up again.

| Check | Means | Do |
|---|---|---|
| `hidden` | Somebody deleted or overwrote something with an access key. aktenfuchs never does that with what it needs. | Assume that the server or its access key was stolen. Take the server off the network, make a new access key at the provider, and read the backup from another computer with `--at`. |
| `missing`, `changed` | Objects are gone or have other contents, although they were locked. | Ask the provider. Run `verify --all` with a recovery key to see which snapshots are sound. What the server still has is sent again with the next snapshot. |
| `lock` | A lock is shorter than it was, less than two thirds of it are left, or the target does not hold any more. aktenfuchs sets a lock again by itself; the message stays for seven days. | Look at the last error in `status`: if locks cannot be made longer, find out why before they end. If a lock got shorter, or the target does not hold, do not rely on this bucket and add a target with another one. |
| `settings` | Lifecycle rule, versioning, Object Lock or the access policy of the bucket changed. | If it was you, *Test the protection again* in the web app takes the new state as right. Otherwise as with `hidden`. |
| `unusual` | More than 50 files and a tenth of all were deleted or replaced since the snapshot before, or half of all documents changed. | Was it you, for example with an import or a large move? Then wait, it ends after seven days. If not, look at the history, and get the documents from an older snapshot. |

### Without aktenfuchs

[`docs/backup-decrypt/main.go`](backup-decrypt/main.go) is a program of about 250 lines that decrypts a snapshot from a copy of the bucket. It uses only the standard library of Go. A test of aktenfuchs runs it. Keep a copy with your keys.

```sh
go run main.go FOLDER KEYFILE OUTPUT
```

It writes the documents, all tables as CSV files, the archives and the secret key. The format, in short:

- `keys/<key pair>/<recovery key>.json`: the private key of a key pair, sealed for a recovery key with HPKE (RFC 9180). The KEM is MLKEM768-X25519, which should also withstand quantum computers.
- `snapshots/<id>`: a line with the key pair and an Ed25519 signature, then JSON. It names all objects with size and SHA-256.
- `objects/<random name>`: pieces of 1 MiB with AES-256-GCM. The key comes from HPKE, the nonce is the number of the piece.
- The object `contents` of a snapshot lists tables (CSV), files and an index of the documents.

## With compose

A dump contains your documents in readable form. Encrypt it before it leaves your home.

```sh
deploy/compose/backup.sh /path/to/backups     # or: make backup
```

This writes a consistent dump while aktenfuchs is running. Run it every night with cron or a systemd timer, and copy the directory away with a tool of your choice that encrypts and keeps older versions, for example restic. The script does not delete old dumps.

### Prove that it works

A backup that was never restored is a hope. This restores a dump into a second, separate copy and does not touch the running installation:

```sh
deploy/compose/restore-check.sh /path/to/backups/aktenfuchs-….dump
```

It passes only if the restore has no error, the application gets ready with it, and every stored file matches its checksum. It also prints the number of documents and the date of the newest one: compare them with the app. The copy is removed at the end. It needs free disk space of about twice the size of your archive. Do this after setting up the backup and then every few months.

### Restore

```sh
deploy/compose/restore.sh --yes /path/to/backups/aktenfuchs-….dump
```

This **replaces the current database**. On a new machine, first check out the same or a newer version, run `make env`, and put your old `AKTENFUCHS_SECRET_KEY` into `.env`. The database passwords may be new.

Before the app starts, the script runs `aktenfuchs backup restored`, which switches off the same as [a restore from a snapshot](#restore-a-server): look through step 5 there, then run `docker compose exec app aktenfuchs backup resume`. Until then no mail is fetched and nothing is sent.

## With Kubernetes and CloudNativePG

Let CloudNativePG archive continuously to an object store. You can then go back to any moment, but [not without the command below](#go-back-in-time). Follow its [backup guide](https://cloudnative-pg.io/docs/current/backup) and add a schedule; keep the secret `aktenfuchs` in your secret manager.

The check is the same idea: every few months, create a second `Cluster` with `bootstrap.recovery` from the archive in a namespace of its own, and point a copy of `web` at it. Start only the role `web`: `worker` and `ingest` would fetch your mail and call webhooks a second time. In the restored database, this query must return 0:

```sql
select count(*) from blobs b where b.sha256 is distinct from (
  select encode(sha256(coalesce(string_agg(c.data, ''::bytea order by c.idx), ''::bytea)), 'hex')
  from blob_chunks c where c.tenant_id = b.tenant_id and c.sha256 = b.sha256);
```

The recovered cluster brings its roles and passwords along, so the old `AKTENFUCHS_DATABASE_URL` stays valid apart from the host name.

### Go back in time

Whatever somebody has ended since that moment works again in the recovered database: logins, tokens, connected apps, webhooks, devices. So **no role of aktenfuchs may run on it before this command**:

1. Stop `web`, `worker` and `ingest` (`kubectl scale … --replicas=0`; pause Argo CD or Flux first).
2. Recover the new `Cluster` with `bootstrap.recovery`, and point the secrets to it. Run `aktenfuchs migrate` if the program is newer than the database.
3. Start the pod of [Restore a server](#restore-a-server), with these secrets, and run in it, with the moment you went back to:

   ```sh
   kubectl exec -it aktenfuchs-restore -- aktenfuchs backup restored --to 2026-05-31T12:00:00Z
   ```

   It logs everybody out, switches off tokens, calendar addresses, webhooks and Firefly III, removes connected apps and devices, withdraws open handovers, pauses mail and reminders, and lists who has access.
4. Start the roles again, look through the list as in step 5 there, and run `aktenfuchs backup resume`.

The same command is right after every other way to put back the database, such as `pg_restore` by hand or a snapshot of the disk.

## Exports are something else

`aktenfuchs export` and the export in the settings write the documents one person or business owns as normal files, with a searchable page that opens in every browser. That is for reading without aktenfuchs, in ten years or on another computer. It does not hold users, sharing, chats, channels, the trash or settings, so it does not replace the database backup.

**An export is not encrypted.** It includes documents without AI. Keep it like the papers themselves.

```sh
aktenfuchs export --tenant Anna --output /exports/anna                               # a directory
aktenfuchs export --all --format zip --output /exports/2026-01                       # a ZIP file for everybody
aktenfuchs export --tenant Anna --format zip --by-year --output /exports/years       # a ZIP file for each year
aktenfuchs export --tenant Anna --iso --volume-size 4.7G --output /exports/discs     # images for DVDs
aktenfuchs export --tenant Anna --format tar --output - | zstd > anna.tar.zst        # packed
```

| Flag | |
|---|---|
| `--tenant`, `--all` | name or id of a person or business, or all of them |
| `--output` | a directory, for plain files a new or empty one; `-` writes one ZIP or tar file to standard output |
| `--format` | `dir` (default), `zip`, `tar` or `iso`; `--iso` is short for the last one |
| `--volume-size` | splits into parts of at most this size, for example `700M`, `4.7G` or `25G`. Each part can be read and searched alone. Not for `dir`. |
| `--by-year` | starts a new part for each year, by the date of the documents. Together with `--volume-size`, a large year has several parts. Not for `dir`. |
| `--since` | only documents that are new or of which anything in the export has changed since a day (`2026-01-31`), a time or a duration (`7d`): text, files, facts, tags, links, deadlines, history |

What is inside:

| | |
|---|---|
| `2025/Stadtwerke-Beispiel/2025-03-14_Stadtwerke-Beispiel_Stromrechnung.pdf` | the documents, by year and sender. They open without the page, on a phone, too. If a document had a password, this is the version of aktenfuchs without it, and the original that still has it is `details/…/original-Passwort.pdf`. |
| `index.html` | the page that searches titles, tags and texts |
| `list.html` | a plain list with links, for browsers that do not run the scripts of `index.html` |
| `README.txt` | what this is and how to use it, in German and English |
| `details/`, `search/`, `manifest.json`, `SHA256SUMS` | everything else that is known about the documents, for `index.html` and `aktenfuchs import` |

**ZIP files open on Windows, macOS, Linux, Android and iOS.** Unpack them first: opened inside the ZIP file, `index.html` cannot reach the documents and says so. All names work on Windows, are different without regard to upper and lower case, and leave room for the folder you unpack into. Files over 4 GB and more than 65,535 files need ZIP64, which some older programs cannot read; smaller parts avoid it. For phones, make parts of 500 MB, as the settings do by default. iOS does not run the scripts of a page in the Files app, so use the folders or `list.html` there.

To keep encrypted copies elsewhere, let a tool such as restic read the directory. The command ends with an error if a stored file is damaged, but still exports all others.

The export in the settings is made by the role `worker` and downloaded from the role `web`:

- **Without `AKTENFUCHS_EXPORT_DIR`** the finished files are kept in the database. No shared disk is needed, so this is the right choice for Kubernetes. The limit is 2 GB for one export; a larger one fails with a message that says so. The worker needs as much free space in its temporary directory as the export has.
- **With `AKTENFUCHS_EXPORT_DIR`** they are written there, without a limit. If `web` and `worker` are two processes, it must be one directory for both. If it is not, the download says so.

Finished exports are deleted after seven days, and within about an hour after the person or business, or the user who made them, is deleted. In the database, the space of a very new export is freed the next night.

### Read an export back in

```sh
aktenfuchs import --tenant Anna --dry-run /exports/anna
aktenfuchs import --tenant Anna /exports/anna
```

Tags, facts, links, history, text and the setting "no AI" come back as they were, for the owner of your choice. Name all parts at once, as directories, ZIP or tar files; mount or unpack ISO images first. Exports of older versions, which had a folder for each document, can still be read. Files that are already there are skipped, so you can stop and repeat it. Files that lie in the trash of the owner are not restored; the command names them, so you can restore them there. Values and suggested tags that somebody has removed stay away, also when the document is read again; for exports from before this was written that holds for values only. A damaged original makes only its document fail. If the end of a ZIP file is missing, for example after a download that broke off, nothing in it can be read: download it again. Other damaged files, such as PDFs and thumbnails, are left out and made again, and the command lists them. Shares are not part of an export. If a tag is shared, its documents are visible to the others again, and the command names these tags.

## When the integrity check finds something

Every night aktenfuchs compares files with their checksums and looks for files that belong to nothing or are missing. If it reports damaged or missing files:

1. Stop deleting old backups. The damage may be older than the newest one.
2. Run `aktenfuchs check` for the list (compose: `docker compose exec app aktenfuchs check`). It reads every file, names damaged ones by document id, and ends with exit code 1 if there is a problem. `--sample 1000` reads only the files that were not checked for longest.
3. Check disk and memory of the database server. A file does not change by itself.
4. If you have an [export](#exports-are-something-else) from before the damage, take the content from there:

   ```sh
   aktenfuchs check --repair-from /exports/anna
   ```

   This looks for each damaged file in the export by its checksum, originals included, and writes it back. Only content with exactly the right checksum is taken. Give the option several times for several directories, ZIP or tar files; mount or unpack ISO images first. The report names what was repaired and what is still damaged.
5. Without such an export, run the restore check on older dumps until one passes. [Restore](#restore) that dump into a second installation, for example on another computer, make an export there with `aktenfuchs export --all --output …`, and use its directories with `--repair-from` on the running installation.

If only thumbnails, PDFs or search data are missing, `aktenfuchs check --repair` makes them again from the originals. It never changes an original.

The nightly check reads up to 500 files or 2 GB of each person or business, so that every file has its turn, and deletes files that no document has used for a day.
