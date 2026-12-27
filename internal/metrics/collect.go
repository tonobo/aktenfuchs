package metrics

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"aktenfuchs/internal/db"
)

const (
	queueWait  = 2 * time.Second        // longest wait of a scrape for the group queue
	othersWait = 500 * time.Millisecond // and for the others; they come with the next one
	keepOld    = 15 * time.Minute       // so long a group that fails keeps its numbers
	atOnce     = 2                      // groups being read, besides queue
	readLimit  = 30 * time.Second       // for one group

	topTables, topIndexes = 30, 20

	none  = "none"  // the user of what belongs to nobody
	other = "other" // the rest behind the largest
)

var (
	descGroupUp   = desc("metrics_group_up", "1 if this group of numbers could be read the last time.", "group")
	descGroupAge  = desc("metrics_group_age_seconds", "Age of the numbers of a group.", "group")
	descGroupTime = desc("metrics_group_duration_seconds", "How long the last reading of a group took.", "group")

	descUp              = desc("database_up", "1 if the database could be read just now.")
	descJobs            = desc("jobs", "Unfinished and dead jobs.", "kind", "state")
	descOldest          = desc("job_oldest_queued_seconds", "How long the oldest due job has been waiting.", "kind")
	descPeriodicFailing = desc("periodic_failing", "1 if the last run of a periodic task failed.", "task")
	descPeriodicRun     = desc("periodic_last_run_timestamp_seconds", "End of the last run of a periodic task, or when it became known if none has ended.", "task")
	descChannelOK       = desc("channel_last_success_timestamp_seconds", "Last successful fetch of a channel.", "channel", "kind")
	descChannelError    = desc("channel_failing", "1 if the last fetch of a channel failed.", "channel", "kind")
	descChannels        = desc("channels", "Ways in for documents.", "kind", "state")
	descChannelProblem  = desc("channel_problem", "1 while a channel has this problem.", "channel", "kind", "problem")

	descDocuments     = desc("documents", "Documents by status.", "status")
	descBySource      = desc("documents_by_source", "Documents outside the trash by the way they came.", "source")
	descByPolicy      = desc("documents_by_policy", "Documents outside the trash by what the AI may do.", "policy")
	descWithProblem   = desc("documents_with_problem", "Documents that show a problem.", "problem")
	descPages         = desc("document_pages", "Pages of the documents outside the trash.")
	descInbox         = desc("inbox_documents", "Documents in the inbox by the time since they arrived.", "age")
	descInboxOldest   = desc("inbox_oldest_seconds", "How long the oldest document has been in the inbox.")
	descBlobs         = desc("blobs", "Stored files.")
	descBlobBytes     = desc("blob_bytes", "Size of all stored files.")
	descFiles         = desc("files", "Files of documents.", "kind")
	descFileBytes     = desc("file_bytes", "Size of the files of documents.", "kind")
	descConnections   = desc("connections", "Other systems that are set up.", "kind", "state")
	descBackupTargets = desc("backup_targets", "Targets for backups that are switched on.")

	descBackupOK        = desc("backup_last_success_timestamp_seconds", "Last stored snapshot, or the setup if there is none.", "target")
	descBackupChecked   = desc("backup_last_check_timestamp_seconds", "Last check of the target, or the setup.", "target")
	descBackupProved    = desc("backup_last_proof_timestamp_seconds", "Last time somebody opened a snapshot with a recovery key, or the setup.", "target")
	descBackupProtected = desc("backup_protected", "1 if the last test could not delete what is locked there. It says nothing about locks that have ended.", "target")
	descBackupSnapshots = desc("backup_snapshots", "Snapshots at the target.", "target")
	descBackupBytes     = desc("backup_bytes", "Size of all objects at the target.", "target")
	descBackupExpected  = desc("backup_expected", "1 if somebody has set up a backup and has not ended it with a command.")
	descBackupEnded     = desc("backup_ended", "1 if an admin has said with a command that there shall be no backup.")
	descBackupEnabled   = desc("backup_enabled", "1 if the target is switched on.", "target")
	descBackupLock      = desc("backup_lock_until_timestamp_seconds", "End of the shortest lock of what the snapshots need, as the target says.", "target")
	descBackupFailing   = desc("backup_failing", "1 if the last run failed, or what comes after a snapshot.", "target")
	descBackupProblems  = desc("backup_problem", "1 if the last check of the target found something.", "target", "check")

	descMCPConnections = desc("mcp_connections", "Ways into /mcp that are in force: connected apps and tokens made by hand.", "kind")

	descActive       = desc("active_users", "Different people who did something.", "activity", "window")
	descActions      = desc("actions", "Entries of the history.", "action", "by", "window")
	descUserActions  = desc("user_actions", "What a person did.", "user", "action", "window")
	descUserDocs     = desc("user_documents", "Documents of a person outside the trash.", "user")
	descUserStorage  = desc("user_storage_bytes", "Size of the files of a person.", "user")
	descTimeToFile   = desc("time_to_file_seconds", "From arrival to filed by a person, in the last 30 days.", "quantile")
	descRecognized   = desc("recognized_documents", "Documents filed in the last 30 days by whether a person corrected something.", "result")
	descRecognizedBy = desc("recognized_fields", "Fields of these documents by what became of the recognized value.", "field", "result")

	// counts are the metrics of the view metrics_counts: name and labels.
	counts = map[string]*prometheus.Desc{
		"users":               desc("users", "People with a login.", "state"),
		"tenants":             desc("tenants", "Owners of documents, and groups.", "kind"),
		"sessions":            desc("sessions", "Sign-ins that are still valid."),
		"push_devices":        desc("push_devices", "Devices that get notifications."),
		"shares":              desc("shares", "Shares in force.", "subject"),
		"handovers":           desc("handovers", "Documents offered to somebody else.", "state"),
		"deadlines":           desc("deadlines", "Deadlines.", "kind", "state"),
		"exports":             desc("exports", "Exports that are kept.", "format", "state"),
		"export_bytes":        desc("export_bytes", "Size of the exports."),
		"chat_actions":        desc("chat_actions", "Proposals of the assistant.", "kind", "state"),
		"firefly_suggestions": desc("firefly_suggestions", "Transactions that somebody should look at.", "state"),
	}

	descAICost       = desc("ai_usage_cost", "Estimated cost of AI from the books.", "feature", "provider", "model", "currency", "window")
	descAITokens     = desc("ai_usage_tokens", "Tokens from the books; cached is a part of in.", "feature", "provider", "model", "direction", "window")
	descAIRequests   = desc("ai_usage_requests", "Answers from the books.", "feature", "provider", "model", "window")
	descAIPages      = desc("ai_usage_pages", "Pages read by the provider, from the books.", "provider", "model", "window")
	descUserAICost   = desc("user_ai_cost", "Estimated cost of AI for a person.", "user", "feature", "currency", "window")
	descUserAITokens = desc("user_ai_tokens", "Tokens used for a person; cached is a part of in.", "user", "direction", "window")

	descCapCost       = desc("ai_cap_cost", "Estimated cost of this month in euros, for the cap of the installation.")
	descCap           = desc("ai_cap", "Monthly cap of the installation in euros, if there is one.")
	descCapUnassigned = desc("ai_cap_unassigned_cost", "The part of it that belongs to nobody.")
	descCapReserved   = desc("ai_cap_reserved", "What requests on their way can cost at most, in euros.")
	descCapWaiting    = desc("ai_cap_waiting_documents", "Documents that wait for the permission or for room below a cap.")
	descUserCapCost   = desc("user_ai_cap_cost", "Estimated cost of this month in euros that a person pays for.", "user")
	descUserCap       = desc("user_ai_cap", "Monthly cap of a person in euros, if there is one.", "user")

	descSessions      = desc("database_connections", "Connections of our login.", "state")
	descSessionsMax   = desc("database_connections_max", "Connections that Postgres allows, for all.")
	descLocksWaiting  = desc("database_locks_waiting", "Locks that somebody waits for.")
	descOldestTx      = desc("database_oldest_transaction_seconds", "Age of the longest open transaction of our login.")
	descDatabaseBytes = desc("database_bytes", "Size of all tables and indexes.")
	descDatabaseAge   = desc("database_transaction_id_age", "Transactions since the oldest frozen one.")
	descDatabaseTx    = desc("database_transactions_total", "Transactions.", "result")
	descDatabaseReads = desc("database_blocks_total", "Blocks read.", "from")
	descDeadlocks     = desc("database_deadlocks_total", "Deadlocks.")
	descTempBytes     = desc("database_temp_bytes_total", "Written to temporary files for want of memory.")
	descTableBytes    = desc("table_bytes", "Size of a table.", "table", "part")
	descTableRows     = desc("table_rows", "Rows as Postgres estimates them.", "table", "state")
	descTableScans    = desc("table_scans_total", "How a table is read.", "table", "by")
	descTableVacuum   = desc("table_vacuumed_timestamp_seconds", "Last vacuum of a table.", "table")
	descIndexBytes    = desc("index_bytes", "Size of an index.", "index")
	descIndexScans    = desc("index_scans_total", "Use of an index.", "index")

	descPool         = desc("db_pool_connections", "Connections of the pool of this process.", "state")
	descPoolWaits    = desc("db_pool_waits_total", "Times that no connection was free.")
	descPoolCanceled = desc("db_pool_canceled_total", "Waits for a connection that were given up.")

	// backupChecks are those of the module backup.
	backupChecks = []string{"missing", "hidden", "changed", "lock", "settings", "unusual"}

	activities     = []string{"any", "question", "upload", "file", "edit", "share", "trash", "search"}
	userActivities = activities[1 : len(activities)-1] // those that can be counted
	windows        = []string{"1d", "7d", "30d"}
)

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc(prometheus.BuildFQName(namespace, "", name), help, labels, nil)
}

// reading is one reading of a group.
type reading struct {
	ctx   context.Context
	tx    pgx.Tx
	users int
	found []prometheus.Metric
}

func (r *reading) gauge(d *prometheus.Desc, v float64, labels ...string) {
	r.found = append(r.found, prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...))
}

func (r *reading) counter(d *prometheus.Desc, v float64, labels ...string) {
	r.found = append(r.found, prometheus.MustNewConstMetric(d, prometheus.CounterValue, v, labels...))
}

// each calls fn for each row, after its values have been put into into.
func (r *reading) each(sql string, into []any, fn func()) error {
	rows, err := r.tx.Query(r.ctx, sql)
	if err != nil {
		return err
	}
	_, err = pgx.ForEachRow(rows, into, func() error { fn(); return nil })
	return err
}

// group is a part of the numbers with a transaction and a cache of its own.
type group struct {
	name string
	ttl  time.Duration
	read func(r *reading) error

	// Below is protected by collector.mu.
	found   []prometheus.Metric
	at      time.Time // of the last success
	tried   time.Time
	took    time.Duration
	ok      bool
	running chan struct{} // closed when the reading has ended, else nil
}

// collector reads the metrics_* views and the statistics of Postgres. A scrape
// starts the groups that are old, waits a little and takes what is there.
type collector struct {
	ctx    context.Context
	db     *db.DB
	users  int
	slots  chan struct{}
	groups []*group // the first one decides about database_up

	mu sync.Mutex
}

func newCollector(ctx context.Context, d *db.DB, users int) *collector {
	return &collector{ctx: ctx, db: d, users: users, slots: make(chan struct{}, atOnce), groups: []*group{
		{name: "queue", ttl: 5 * time.Second, read: readQueue},
		{name: "activity", ttl: 15 * time.Second, read: readActivity},
		{name: "documents", ttl: time.Minute, read: readDocuments},
		{name: "backup", ttl: time.Minute, read: readBackup},
		{name: "use", ttl: 5 * time.Minute, read: readUse},
		{name: "postgres", ttl: 5 * time.Minute, read: readPostgres},
		{name: "ai", ttl: 10 * time.Minute, read: readAI},
		{name: "caps", ttl: time.Minute, read: readCaps},
	}}
}

// Describe sends nothing: which series there are depends on the data.
func (c *collector) Describe(chan<- *prometheus.Desc) {}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	begin := time.Now()
	var running []chan struct{} // by group, nil if it does not run
	c.mu.Lock()
	for i, g := range c.groups {
		if g.running == nil && time.Since(g.tried) >= g.ttl {
			g.running, g.tried = make(chan struct{}), begin
			go c.refresh(g, i > 0)
		}
		running = append(running, g.running)
	}
	c.mu.Unlock()
	for i, done := range running {
		if done == nil {
			continue
		}
		limit := othersWait
		if i == 0 {
			limit = queueWait
		}
		enough := time.NewTimer(limit - time.Since(begin))
		select {
		case <-done:
		case <-enough.C:
		}
		enough.Stop()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	for i, g := range c.groups {
		gauge(descGroupUp, bit(g.ok), g.name)
		gauge(descGroupTime, g.took.Seconds(), g.name)
		if !g.at.IsZero() {
			gauge(descGroupAge, time.Since(g.at).Seconds(), g.name)
		}
		fresh := !g.at.IsZero() && time.Since(g.at) < keepOld
		if i == 0 {
			// Alerts look at these: nothing old, also while the database hangs.
			fresh = g.ok && time.Since(g.at) < g.ttl+queueWait
			gauge(descUp, bit(fresh))
		}
		if fresh {
			for _, m := range g.found {
				ch <- m
			}
		}
	}
}

func (c *collector) refresh(g *group, queue bool) {
	if queue {
		select {
		case c.slots <- struct{}{}:
			defer func() { <-c.slots }()
		case <-c.ctx.Done():
			return
		}
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(c.ctx, readLimit)
	defer cancel()
	r := &reading{users: c.users}
	err := c.db.System(ctx, db.Metrics, func(ctx context.Context, tx pgx.Tx) (err error) {
		defer func() { // a mistake here must not end the process
			if p := recover(); p != nil {
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		// So that Postgres stops, too, when we do.
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true), set_config('lock_timeout', '1s', true),
				set_config('jit', 'off', true)`,
			readLimit.String()); err != nil {
			return err
		}
		r.ctx, r.tx = ctx, tx
		return g.read(r)
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	g.took, g.ok = time.Since(start), err == nil
	if err == nil {
		g.found, g.at = r.found, time.Now()
	}
	close(g.running)
	g.running = nil
}

func bit(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func readQueue(r *reading) error {
	var a, b string
	var n, at float64
	var failing bool
	if err := r.each(`select kind, state, n, oldest_seconds from metrics_jobs`, []any{&a, &b, &n, &at}, func() {
		r.gauge(descJobs, n, a, b)
		if b == "queued" {
			r.gauge(descOldest, at, a)
		}
	}); err != nil {
		return err
	}
	if err := r.each(`select name, failing from metrics_periodic`, []any{&a, &failing}, func() { r.gauge(descPeriodicFailing, bit(failing), a) }); err != nil {
		return err
	}
	if err := r.each(`select name, last_run from metrics_periodic_runs`, []any{&a, &at}, func() { r.gauge(descPeriodicRun, at, a) }); err != nil {
		return err
	}
	if err := r.each(`select id::text, kind, last_ok, failing from metrics_channels`, []any{&a, &b, &at, &failing}, func() {
		r.gauge(descChannelOK, at, a, b)
		r.gauge(descChannelError, bit(failing), a, b)
	}); err != nil {
		return err
	}
	if err := r.each(`select kind, state, n from metrics_channel_states`, []any{&a, &b, &n}, func() { r.gauge(descChannels, n, a, b) }); err != nil {
		return err
	}
	var problem string
	return r.each(`select id::text, kind, problem from metrics_channel_problems`, []any{&a, &b, &problem}, func() { r.gauge(descChannelProblem, 1, a, b, problem) })
}

func readDocuments(r *reading) error {
	var a, b string
	var problem *string
	var n, m float64
	if err := r.each(`select status, n from metrics_documents`, []any{&a, &n}, func() { r.gauge(descDocuments, n, a) }); err != nil {
		return err
	}
	pages := 0.0
	source, policy, problems := map[string]float64{}, map[string]float64{}, map[string]float64{}
	if err := r.each(`select source, policy, problem, n, pages from metrics_library`, []any{&a, &b, &problem, &n, &m}, func() {
		source[a] += n
		policy[b] += n
		if problem != nil {
			problems[*problem] += n
		}
		pages += m
	}); err != nil {
		return err
	}
	for d, values := range map[*prometheus.Desc]map[string]float64{descBySource: source, descByPolicy: policy, descWithProblem: problems} {
		for label, v := range values {
			r.gauge(d, v, label)
		}
	}
	r.gauge(descPages, pages)

	inbox, oldest := map[string]float64{"1d": 0, "7d": 0, "30d": 0, "older": 0}, 0.0
	if err := r.each(`select age, n, oldest_seconds from metrics_inbox`, []any{&a, &n, &m}, func() {
		inbox[a] = n
		oldest = max(oldest, m)
	}); err != nil {
		return err
	}
	for age, v := range inbox {
		r.gauge(descInbox, v, age)
	}
	r.gauge(descInboxOldest, oldest)
	if err := r.each(`select n, bytes from metrics_blobs`, []any{&n, &m}, func() {
		r.gauge(descBlobs, n)
		r.gauge(descBlobBytes, m)
	}); err != nil {
		return err
	}
	if err := r.each(`select kind, n, bytes from metrics_files`, []any{&a, &n, &m}, func() {
		r.gauge(descFiles, n, a)
		r.gauge(descFileBytes, m, a)
	}); err != nil {
		return err
	}
	return r.each(`select kind, state, n from metrics_connections`, []any{&a, &b, &n}, func() { r.gauge(descConnections, n, a, b) })
}

func readBackup(r *reading) error {
	var id string
	var ok, checked, proved, snapshots, bytes float64
	var protected, enabled, failing bool
	var lock *float64
	var problems []string
	targets := 0
	if err := r.each(`select id::text, last_ok, checked, proved, protected, snapshots, bytes, array(select p ->> 'check' from jsonb_array_elements(problems) p),
			enabled, shortest_lock, failing from metrics_backup`,
		[]any{&id, &ok, &checked, &proved, &protected, &snapshots, &bytes, &problems, &enabled, &lock, &failing}, func() {
			if enabled {
				targets++
			}
			r.gauge(descBackupEnabled, bit(enabled), id)
			r.gauge(descBackupFailing, bit(failing), id)
			if lock != nil {
				r.gauge(descBackupLock, *lock, id)
			}
			r.gauge(descBackupOK, ok, id)
			r.gauge(descBackupChecked, checked, id)
			r.gauge(descBackupProved, proved, id)
			r.gauge(descBackupProtected, bit(protected), id)
			r.gauge(descBackupSnapshots, snapshots, id)
			r.gauge(descBackupBytes, bytes, id)
			for _, check := range backupChecks {
				r.gauge(descBackupProblems, bit(slices.Contains(problems, check)), id, check)
			}
		}); err != nil {
		return err
	}
	r.gauge(descBackupTargets, float64(targets))
	var ended bool
	return r.each(`select expected, ended from metrics_backup_expected`, []any{&enabled, &ended}, func() {
		r.gauge(descBackupExpected, bit(enabled))
		r.gauge(descBackupEnded, bit(ended))
	})
}

func readUse(r *reading) error {
	var a, b, c *string
	var n float64
	if err := r.each(`select metric, a, b, n from metrics_counts`, []any{&a, &b, &c, &n}, func() {
		var labels []string
		for _, l := range []*string{b, c} {
			if l != nil {
				labels = append(labels, *l)
			}
		}
		r.gauge(counts[*a], n, labels...)
	}); err != nil {
		return err
	}

	var name string
	var person bool
	var in [3]float64 // by window
	if err := r.each(`select action, by_person, d1, d7, d30 from metrics_actions`, []any{&name, &person, &in[0], &in[1], &in[2]}, func() {
		by := map[bool]string{true: "person", false: "machine"}[person]
		for i, w := range windows {
			r.gauge(descActions, in[i], name, by, w)
		}
	}); err != nil {
		return err
	}

	people := map[[2]string]map[string]bool{} // by activity and window
	actions := newRanking(r.users)
	if err := r.each(`select user_id::text, activity, d1, d7, d30 from metrics_user_activity`, []any{&b, &name, &in[0], &in[1], &in[2]}, func() {
		for i, w := range windows {
			if in[i] == 0 {
				continue
			}
			for _, activity := range []string{"any", name} {
				key := [2]string{activity, w}
				if people[key] == nil {
					people[key] = map[string]bool{}
				}
				people[key][*b] = true
			}
			if slices.Contains(userActivities, name) {
				actions.add(b, w, in[i], name, w)
			}
		}
	}); err != nil {
		return err
	}
	for _, activity := range activities {
		for _, w := range windows {
			r.gauge(descActive, float64(len(people[[2]string{activity, w}])), activity, w)
		}
	}
	actions.emit(r, descUserActions)

	documents, storage := newRanking(r.users), newRanking(r.users)
	var bytes float64
	if err := r.each(`select user_id::text, documents, bytes from metrics_user_archive`, []any{&b, &n, &bytes}, func() {
		documents.add(b, "", n)
		storage.add(b, "", bytes)
	}); err != nil {
		return err
	}
	documents.emit(r, descUserDocs)
	storage.emit(r, descUserStorage)

	if err := r.each(`select kind, n from metrics_mcp_connections`, []any{&name, &n}, func() {
		r.gauge(descMCPConnections, n, name)
	}); err != nil {
		return err
	}

	var quantiles []float64
	if err := r.each(`select seconds from metrics_filing`, []any{&quantiles}, func() {
		if len(quantiles) == 2 {
			r.gauge(descTimeToFile, quantiles[0], "0.5")
			r.gauge(descTimeToFile, quantiles[1], "0.9")
		}
	}); err != nil {
		return err
	}
	return r.each(`select field, result, n from metrics_recognition`, []any{&b, &name, &n}, func() {
		if b == nil {
			r.gauge(descRecognized, n, name)
		} else {
			r.gauge(descRecognizedBy, n, *b, name)
		}
	})
}

func readAI(r *reading) error {
	var user *string
	var feature, provider, model, currency, window string
	var requests, in, cached, out, pages, cost float64
	sums := map[*prometheus.Desc]map[[5]string]float64{}
	add := func(d *prometheus.Desc, v float64, labels ...string) {
		if sums[d] == nil {
			sums[d] = map[[5]string]float64{}
		}
		var key [5]string
		copy(key[:], labels)
		sums[d][key] += v
	}
	costs, tokens := newRanking(r.users), newRanking(r.users)
	if err := r.each(`select user_id::text, feature, provider, model, currency, win, requests, tokens_in, tokens_cached, tokens_out, pages, cost from metrics_ai_usage`,
		[]any{&user, &feature, &provider, &model, &currency, &window, &requests, &in, &cached, &out, &pages, &cost}, func() {
			add(descAICost, cost, feature, provider, model, currency, window)
			add(descAIRequests, requests, feature, provider, model, window)
			if pages > 0 {
				add(descAIPages, pages, provider, model, window)
			}
			costs.add(user, window, cost, feature, currency, window)
			for direction, v := range map[string]float64{"in": in, "cached": cached, "out": out} {
				if in+out > 0 {
					add(descAITokens, v, feature, provider, model, direction, window)
					tokens.add(user, window, v, direction, window)
				}
			}
		}); err != nil {
		return err
	}
	for d, values := range sums {
		n := map[*prometheus.Desc]int{descAICost: 5, descAITokens: 5, descAIRequests: 4, descAIPages: 3}[d]
		for labels, v := range values {
			r.gauge(d, v, labels[:n]...)
		}
	}
	costs.emit(r, descUserAICost)
	tokens.emit(r, descUserAITokens)
	return nil
}

// readCaps compares the cost of this month with the caps, in euros.
func readCaps(r *reading) error {
	var user *string
	var cost float64
	var limit *float64
	if err := r.each(fmt.Sprintf(`(select user_id::text, cost_eur, cap_eur from metrics_ai_caps where user_id is not null and (cost_eur > 0 or cap_eur is not null)
			order by cost_eur desc, user_id limit %d) union all select null, cost_eur, cap_eur from metrics_ai_caps where user_id is null`, r.users),
		[]any{&user, &cost, &limit}, func() {
			d, dc, labels := descCapCost, descCap, []string{}
			if user != nil {
				d, dc, labels = descUserCapCost, descUserCap, []string{*user}
			}
			r.gauge(d, cost, labels...)
			if limit != nil {
				r.gauge(dc, *limit, labels...)
			}
		}); err != nil {
		return err
	}
	var unassigned, reserved, waiting float64
	return r.each(`select unassigned_eur, reserved_eur, waiting_documents from metrics_ai_cap_state`, []any{&unassigned, &reserved, &waiting}, func() {
		r.gauge(descCapUnassigned, unassigned)
		r.gauge(descCapReserved, reserved)
		r.gauge(descCapWaiting, waiting)
	})
}

// ranking keeps the series of the people with the highest values and adds up
// the rest, so that their number is limited.
type ranking struct {
	n      int
	totals map[string]map[string]float64 // by class and user
	rows   []ranked
}

type ranked struct {
	user, class string
	v           float64
	labels      []string
}

func newRanking(n int) *ranking { return &ranking{n: n, totals: map[string]map[string]float64{}} }

// add takes a value. Each class, such as a window, has a ranking of its own.
func (k *ranking) add(user *string, class string, v float64, labels ...string) {
	id := none
	if user != nil {
		id = *user
		if k.totals[class] == nil {
			k.totals[class] = map[string]float64{}
		}
		k.totals[class][id] += v
	}
	k.rows = append(k.rows, ranked{id, class, v, labels})
}

func (k *ranking) emit(r *reading, d *prometheus.Desc) {
	if k.n <= 0 {
		return
	}
	top := map[string]map[string]bool{}
	for class, totals := range k.totals {
		ids := slices.SortedFunc(maps.Keys(totals), func(a, b string) int {
			return cmp.Or(cmp.Compare(totals[b], totals[a]), cmp.Compare(a, b))
		})
		top[class] = map[string]bool{none: true}
		for _, id := range ids[:min(k.n, len(ids))] {
			top[class][id] = true
		}
	}
	type key struct{ user, a, b, c string }
	sums := map[key]float64{}
	n := 0
	for _, row := range k.rows {
		user := row.user
		if user != none && !top[row.class][user] {
			user = other
		}
		var l [3]string
		n = copy(l[:], row.labels)
		sums[key{user, l[0], l[1], l[2]}] += row.v
	}
	for key, v := range sums {
		r.gauge(d, v, []string{key.user, key.a, key.b, key.c}[:n+1]...)
	}
}

func readActivity(r *reading) error {
	var a string
	var n, limit float64
	if err := r.each(`select count(*), current_setting('max_connections')::float8 from pg_locks
		where not granted and (database is null or database in (0, (select oid from pg_database where datname = current_database())))`,
		[]any{&n, &limit}, func() {
			r.gauge(descLocksWaiting, n)
			r.gauge(descSessionsMax, limit)
		}); err != nil {
		return err
	}
	// Only the login itself may see what its connections do. It has no right to
	// any table.
	if _, err := r.tx.Exec(r.ctx, `select set_config('role', 'none', true)`); err != nil {
		return err
	}
	states, oldest := map[string]float64{"active": 0, "waiting": 0, "idle": 0, "idle_in_transaction": 0}, 0.0
	var age float64
	if err := r.each(`select case when state = 'active' and wait_event_type = 'Lock' then 'waiting' when state like 'idle in transaction%' then 'idle_in_transaction'
				when state = 'idle' then 'idle' else 'active' end, count(*), coalesce(extract(epoch from max(clock_timestamp() - xact_start)), 0)::float8
			from pg_stat_activity where usename = session_user and datname = current_database() and pid <> pg_backend_pid() group by 1`,
		[]any{&a, &n, &age}, func() {
			states[a] = n
			oldest = max(oldest, age)
		}); err != nil {
		return err
	}
	for state, v := range states {
		r.gauge(descSessions, v, state)
	}
	r.gauge(descOldestTx, oldest)
	return nil
}

func readPostgres(r *reading) error {
	var v [6]float64
	if err := r.each(`select xact_commit, xact_rollback, blks_hit, blks_read, deadlocks, temp_bytes from pg_stat_database where datname = current_database()`,
		[]any{&v[0], &v[1], &v[2], &v[3], &v[4], &v[5]}, func() {
			r.counter(descDatabaseTx, v[0], "commit")
			r.counter(descDatabaseTx, v[1], "rollback")
			r.counter(descDatabaseReads, v[2], "cache")
			r.counter(descDatabaseReads, v[3], "disk")
			r.counter(descDeadlocks, v[4])
			r.counter(descTempBytes, v[5])
		}); err != nil {
		return err
	}
	if err := r.each(`select (select age(datfrozenxid)::float8 from pg_database where datname = current_database()),
			(select coalesce(sum(pg_total_relation_size(oid)), 0)::float8 from pg_class where relkind in ('r', 'm') and relpersistence <> 't')`,
		[]any{&v[0], &v[1]}, func() {
			r.gauge(descDatabaseAge, v[0])
			r.gauge(descDatabaseBytes, v[1])
		}); err != nil {
		return err
	}

	type table struct {
		name                                                    string
		rows, long, indexes, live, dead, byIndex, all, vacuumed float64
	}
	var t table
	rest, i := table{name: other}, 0
	emit := func(t table) {
		r.gauge(descTableBytes, t.rows, t.name, "rows")
		r.gauge(descTableBytes, t.long, t.name, "long_values")
		r.gauge(descTableBytes, t.indexes, t.name, "indexes")
		r.gauge(descTableRows, t.live, t.name, "live")
		r.gauge(descTableRows, t.dead, t.name, "dead")
		r.counter(descTableScans, t.byIndex, t.name, "index")
		r.counter(descTableScans, t.all, t.name, "all")
		if t.vacuumed > 0 {
			r.gauge(descTableVacuum, t.vacuumed, t.name)
		}
	}
	if err := r.each(`select s.relname::text, (pg_table_size(s.relid) - x.long)::float8, x.long::float8, pg_indexes_size(s.relid)::float8, n_live_tup, n_dead_tup, coalesce(idx_scan, 0), seq_scan,
				coalesce(extract(epoch from greatest(last_vacuum, last_autovacuum)), 0)::float8
			from pg_stat_user_tables s join pg_class c on c.oid = s.relid
				cross join lateral (select case when c.reltoastrelid = 0 then 0 else pg_total_relation_size(c.reltoastrelid) end as long) x
			where s.schemaname = 'public' order by pg_total_relation_size(s.relid) desc, 1`,
		[]any{&t.name, &t.rows, &t.long, &t.indexes, &t.live, &t.dead, &t.byIndex, &t.all, &t.vacuumed}, func() {
			if i++; i <= topTables {
				emit(t)
				return
			}
			rest.rows += t.rows
			rest.long += t.long
			rest.indexes += t.indexes
			rest.live += t.live
			rest.dead += t.dead
			rest.byIndex += t.byIndex
			rest.all += t.all
		}); err != nil {
		return err
	}
	if i > topTables {
		emit(rest)
	}
	var bytes, scans float64
	return r.each(`select indexrelname::text, pg_relation_size(indexrelid)::float8 as bytes, idx_scan from pg_stat_user_indexes
			where schemaname = 'public' order by bytes desc, 1 limit `+strconv.Itoa(topIndexes),
		[]any{&t.name, &bytes, &scans}, func() {
			r.gauge(descIndexBytes, bytes, t.name)
			r.counter(descIndexScans, scans, t.name)
		})
}

// pool tells about the connections of this process.
type pool struct{ db *db.DB }

func (p pool) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{descPool, descPoolWaits, descPoolCanceled} {
		ch <- d
	}
}

func (p pool) Collect(ch chan<- prometheus.Metric) {
	s := p.db.Stat()
	for state, n := range map[string]int32{"used": s.AcquiredConns(), "idle": s.IdleConns(), "opening": s.ConstructingConns(), "max": s.MaxConns()} {
		ch <- prometheus.MustNewConstMetric(descPool, prometheus.GaugeValue, float64(n), state)
	}
	ch <- prometheus.MustNewConstMetric(descPoolWaits, prometheus.CounterValue, float64(s.EmptyAcquireCount()))
	ch <- prometheus.MustNewConstMetric(descPoolCanceled, prometheus.CounterValue, float64(s.CanceledAcquireCount()))
}
