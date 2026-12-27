# Operations

aktenfuchs is one binary and one Postgres database. Files, search index and job queue are in the database, so there is nothing else to back up except the secret key.

| What | Where |
|---|---|
| One machine | [`compose.yaml`](../compose.yaml), below |
| Kubernetes | [`deploy/kubernetes`](../deploy/kubernetes), below |
| All settings | [configuration.md](configuration.md) |
| Backup and restore | [backup.md](backup.md) |

## Processes

`aktenfuchs serve --roles web,worker,ingest` runs everything. The roles can also run apart:

| Role | Does | Replicas |
|---|---|---|
| `web` | user interface, API, chat | as many as you like |
| `worker` | reads documents, talks to the AI, nightly checks | more are possible; jobs are handed out once |
| `ingest` | receives mail, fetches mailboxes and watch folders | one is enough, more are safe; each counts failed SMTP logins on its own |

`aktenfuchs migrate` brings the database schema up to date. It is safe to run it again. Run it before the new version starts; a new version that starts earlier waits for it. If a table is in use, for example by a dump, it tries again for some minutes and then fails without a change: end what holds the table and run it again.

Two addresses matter to a monitor. They answer on the metrics port (9090) in every role:

- `/healthz`: the process is alive. Also on the web port.
- `/readyz`: the database answers and has all migrations of this version. Until then the process waits and does no work. Only on the web port if the metrics port is off.

The metrics listener has no login and shows numbers, never contents. Do not publish it; without enforced network policies every pod of the cluster can read it.

## Database

Postgres 18 with the extensions `vector` (pgvector) and `pg_trgm`. Two logins keep the application small:

| Login | Attributes | Used by |
|---|---|---|
| `aktenfuchs_owner` | owns the database, `createrole` | `migrate` only |
| `aktenfuchs_login` | `noinherit`, owns nothing | `serve` and all other commands |

The migration creates the roles `aktenfuchs_app`, `_jobs`, `_ingress`, `_auth`, `_events`, `_metrics` and `_internal`, and lets the login switch to them. Neither login may be superuser or have `bypassrls`: row-level security separates the tenants, and those two ignore it. A superuser has to create the extensions once; [`init-db.sh`](../deploy/compose/init-db.sh) shows all of it.

A pooler such as PgBouncer in transaction mode works.

## One machine with Docker Compose

```sh
make env     # writes .env with random secrets
make up      # builds the image and starts everything
```

Open <http://localhost:8080>. The login is in `.env`, as `AKTENFUCHS_ADMIN_EMAIL` and `AKTENFUCHS_ADMIN_PASSWORD`.

- **From other devices:** put a reverse proxy with a certificate in front and set `AKTENFUCHS_BASE_URL` and `AKTENFUCHS_TRUSTED_PROXIES=1`. Phones need `https` for the camera, installing the app and notifications. The proxy has to accept large uploads (100 MB by default) and must not buffer responses, or live updates and chat answers arrive late.
- **Office previews:** remove the comment signs of the two `office` lines in `.env`.
- **Scanning to mail:** see [scan-to-mail.md](scan-to-mail.md).
- **Update:** `git pull && make backup && make up`. The migration runs first.
- **Watch folder and exports** are the volumes `watch` and `exports`. Mount a directory instead with a `compose.override.yaml`; it must be writable for user 10001.

## Connected apps

Under Settings, Connections people find the address `<BASE_URL>/mcp` and the steps for Claude. For this to work:

- **`AKTENFUCHS_BASE_URL`** is exactly the address people use, with `https`. Apps compare it with what the server says about itself.
- **The proxy passes these paths** unchanged, and without a login of its own in front: `/mcp` and everything below it, and `/.well-known/oauth-protected-resource`, `/.well-known/oauth-authorization-server` and `/.well-known/openid-configuration`, each also with `/mcp` at the end. The header `Authorization` must arrive. A proxy that answers `/.well-known/` itself, for certificates for example, should do so only for `/.well-known/acme-challenge/`.
- **From the internet:** the Claude apps on the web, on phones and on computers do not call your server themselves. Anthropic does, so it needs a public IPv4 address and port 443, and must not redirect to another host. Anthropic names [the networks it calls from](https://platform.claude.com/docs/en/api/ip-addresses); if you allow only these, remember that all its customers share them. Claude Code calls from the computer it runs on, so your own network is enough.
- **To the internet:** an app may describe itself at an `https` address, which aktenfuchs then reads, as Claude's do. The rules for webhooks apply: no private networks, nothing from `OUTBOUND_DENY`. If this fails, connecting ends with a message.
- **`AKTENFUCHS_TRUSTED_PROXIES`** is right. New apps and wrong tokens are limited per address, and with a wrong number everybody has the address of the proxy.

The limits, which cannot be changed:

| What | Limit |
|---|---|
| New apps | in 15 minutes 20 per IPv4 address or IPv6 /64, and 60 per IPv6 /48. After 500 in all, everybody still gets 2 |
| Apps that nobody has allowed yet | 1000. A new one takes the place of the oldest from the network with the most |
| Wrong tokens at `/mcp` | 60 at once, then one a second, per IPv4 address or IPv6 /64. Then only tokens that were right within the last hour get in from there |
| Requests to `/mcp` | 200 at once, then 10 a second, per person. Each message of a batch counts. The web app has its own limit |

Access tokens last an hour. The app renews them, and after 60 days without use it has to ask again. If the approval of a person comes from a group and the last login is longer ago than `OIDC_GROUPS_TTL`, the app is told that the person has to sign in again; then the same connection goes on. Codes and tokens are stored only as hashes. If a code or an old renewal token is used a second time, somebody may have copied it: the connection ends at once, and `aktenfuchs_oauth_tokens_total{result="reused"}` counts it. `make check-deploy` cannot test your proxy, but this can; both answers must be JSON:

```sh
curl https://akten.example.org/.well-known/oauth-protected-resource/mcp
curl https://akten.example.org/.well-known/oauth-authorization-server
```

## Kubernetes

[`deploy/kubernetes/example`](../deploy/kubernetes/example) is a complete installation with [CloudNativePG](https://cloudnative-pg.io), written against version 1.31. `base` has the application; `components/gotenberg` and `components/monitoring` are optional. The example expects the CloudNativePG operator, an ingress controller, an address for services of type `LoadBalancer` and the Prometheus operator.

1. Copy `example` and change every `example.org`, the image, the sizes and the namespace labels in the network policies.
2. Create the namespace and the secrets of `secrets.example.yaml`. The password in `init.sql` and in `AKTENFUCHS_DATABASE_URL` is the same.
3. Apply it:

```sh
kubectl delete job aktenfuchs-migrate -n aktenfuchs --ignore-not-found
kubectl apply -k path/to/your/copy
```

**Stop the old `worker` first if the update has migrations that change what the AI may read** (the notes of the version say so; `0027_ai_review.sql` is one). Otherwise a program that does not know the new rule still runs for a while after the migration, and may send the AI what is closed now, more than once and at your cost:

```sh
kubectl scale deployment aktenfuchs-worker -n aktenfuchs --replicas=0
kubectl wait --for=delete pod -n aktenfuchs -l app.kubernetes.io/component=worker --timeout=5m
```

Nothing is lost meanwhile, documents only wait. Applying the new version starts it again; if your copy does not set `replicas`, scale it back.

A Job cannot be changed, so every update starts with the first line. With Argo CD or Flux, make the Job a hook instead.

Things to know:

- **Network policies** close everything and then open DNS, the database and, for the internet, ports 443 and 993. Private networks are closed: a scanner, mail server or login server at home needs a rule, and the example has one as a comment. Your network plugin must support policies.
- **`ingest` runs once** and stops before its successor starts.
- **`/tmp`** holds uploads and scratch files of the PDF tools, on the disk of the node. Each server process works in a directory of its own there, `aktenfuchs-work-…`, and removes those of killed ones when it starts. The rest of the file system is read-only.
- **Exports from the app** are kept in the database, up to 2 GB each. For larger ones set `AKTENFUCHS_EXPORT_DIR` to one directory that `web` and `worker` share, which needs a `ReadWriteMany` volume.
- **Database roles:** if you manage `aktenfuchs_login` with CloudNativePG, list its memberships too. Otherwise the operator revokes them and every request fails.

`make check-deploy` validates all these files without a cluster.

## Metrics

[metrics.md](metrics.md) lists every metric with its meaning, its labels and how to add it up. `make check-deploy` fails if that list, the alerts, the dashboards and the code in [`internal/metrics`](../internal/metrics) disagree about a name.

- Scrape every process, not the service in front: each counts for itself. Every 30 seconds is enough. A scrape takes some milliseconds, and little more than two seconds at most.
- Labels never hold names, titles or addresses. Channels and people appear with their ids. Whoever can read the monitor sees how much each id uses and costs; `METRICS_USERS=0` leaves people out.
- What comes from the database is the same in every process: use `max`, not `sum`.

## Dashboards

The component `monitoring` brings seven dashboards for Grafana, without plugins (made with Grafana 12.3). They link to each other.

| Dashboard | Question |
|---|---|
| Overview | Is everything fine? |
| Use | Who uses it, how much, and how good is the recognition? People by id |
| Fips and AI | What does the AI cost, for what and for whom, does it answer, and which other programs use the tools (MCP)? |
| Performance | Is it fast, does the work get done, and what does it need? |
| Database | Is Postgres well, what is slow, what needs the space? |
| Import | Do documents arrive from everywhere, and do other systems answer? |
| Backups | Could the documents be brought back? |

Every panel says in its description what is good and what to do. A panel without data says why. Some panels need more than aktenfuchs: CloudNativePG for replicas and the write-ahead log, the kubelet (`container_*`, `kubelet_volume_stats_*`) and kube-state-metrics for containers and volumes. The variable for the database cluster starts with `aktenfuchs-db`.

The files are in [`dashboards`](../deploy/kubernetes/components/monitoring/dashboards), one ConfigMap each. The sidecar of Grafana finds them by the label `grafana_dashboard`. With the Grafana operator, make one resource for each ConfigMap:

```yaml
apiVersion: grafana.integreatly.org/v1beta1
kind: GrafanaDashboard
metadata:
  name: aktenfuchs-overview # -use, -fips, -performance, -database, -import, -backups
spec:
  folder: aktenfuchs
  allowCrossNamespaceImport: true # if Grafana runs in another namespace
  instanceSelector:
    matchLabels: {dashboards: grafana} # the labels of your Grafana
  configMapRef:
    name: aktenfuchs-dashboard-overview # in the same namespace as this resource
    key: aktenfuchs-overview.json
```

Do not edit the JSON files: change the panels in [`deploy/dashboards`](../deploy/dashboards) and run `make dashboards`.

## Alerts

[`rules.yaml`](../deploy/kubernetes/components/monitoring/rules.yaml) comes with the same component. Without the operator of Prometheus, copy the part below `spec` into a rules file.

| Alert | What to do |
|---|---|
| `AktenfuchsDown`, `AktenfuchsDatabaseUnreachable` | Check the pods, Postgres and the migration. |
| `AktenfuchsRoleDown` | Look at the pods of the role: does the image exist, does it crash? If you leave the role out on purpose, delete its line in the rule. |
| `AktenfuchsRestartsWork` | The log names the reason, for example a port that is taken or a certificate that cannot be read. |
| `AktenfuchsRequestErrors` | Search the log for `"level":"ERROR"`. |
| `AktenfuchsQueueStuck` | Is a worker running? If only AI jobs wait, see the AI alerts. |
| `AktenfuchsJobsDead` | Open the jobs in the settings, fix the reason, repeat them. People see only those of their own archives; the log of the worker names all. The alert ends a day after the last one gave up. |
| `AktenfuchsMailFetchStale`, `AktenfuchsChannelFailing` | Test the channel in the settings. Passwords expire, mail servers change. |
| `AktenfuchsAIErrors` | Check key, cost limit and the status page of the provider. Documents wait and are processed later. |
| `AktenfuchsAICostNearLimit` | Raise the limit at the provider, or lower the use. aktenfuchs does not know your limit: the 8 in the rule is 80 % of 10 a month, so change it to fit. |
| `AktenfuchsAICapNear` | Look in the administration who uses how much, and raise the cap if that is right. Nothing but AI stops at the cap. |
| `AktenfuchsIntegrityErrors` | A file changed on disk or is missing. **Keep your old backups**, then follow [backup.md](backup.md#when-the-integrity-check-finds-something). |
| `AktenfuchsIntegrityCheckMissing` | Is a worker running at night? |
| `AktenfuchsBackupNever` | [Set up a backup](backup.md). If another program makes one, `aktenfuchs backup end` ends the alert. |
| `AktenfuchsBackupLate` | `aktenfuchs backup status` shows the reason. It is tried again every hour. |
| `AktenfuchsBackupCheckMissing` | The check of the target does not come to an end. The log of the worker names the reason. |
| `AktenfuchsBackupProblem` | Somebody or something changed the backup or its bucket, or far more was deleted here than usual. Follow [backup.md](backup.md#when-the-check-of-a-target-finds-something) **before** you delete anything. |
| `AktenfuchsBackupUnprotected` | The target would let somebody delete the backup. Use a bucket with Object Lock. |
| `AktenfuchsBackupGone` | A backup was set up, and no target is switched on. Did an admin remove it? The alert ends with a new target, or with `aktenfuchs backup end` if there shall be none. |
| `AktenfuchsBackupLockShort` | Something that is needed can be deleted in less than 28 days. `aktenfuchs backup status` shows why its lock is not made longer. |
| `AktenfuchsBackupFailing` | A snapshot, the care for old ones or the check fails. `aktenfuchs backup status` names the step. |
| `AktenfuchsPeriodicTaskFailing` | The last run of a periodic task failed. The log of the worker names the reason. |
| `AktenfuchsPeriodicTaskLate` | Is a worker running? A task that hangs is stopped after 24 hours; a restart of the worker does it at once. |
| `AktenfuchsBackupNotProved` | Run `aktenfuchs backup verify` with a recovery key and enter its code. |
| `AktenfuchsIngestFailures` | The log names the reason. |
| `AktenfuchsMailCertificateEnds` | Is the renewal of the certificate for receiving mail broken, or does `ingest` still use the old one? |
| `AktenfuchsTempDiskFull` | Free the disk of the node, or give `/tmp` more room. |
| `AktenfuchsDatabaseDiskFull` | Enlarge the volume of Postgres. All documents are in it, so compare the free space with the size of an import before you start one. If your cluster is not called `aktenfuchs-db`, change the name in the rule. |
| `AktenfuchsDatabaseVacuum` | Look for a transaction that has been open for days (`pg_stat_activity`) or a replication slot that nobody uses (`pg_replication_slots`). |
| `AktenfuchsDatabaseConnections` | Lower `DATABASE_MAX_CONNS`, or raise `max_connections` of Postgres. |
| `AktenfuchsNumbersMissing` | The log names the reason. Until then the alerts that use these numbers are blind. |
| `AktenfuchsLoginFailures` | Somebody may be guessing passwords. Logins are slowed down by themselves; consider single sign-on. |
