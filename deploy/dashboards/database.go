package main

const (
	noPostgres = "No metrics of CloudNativePG"
	noNumbers  = "No metrics of aktenfuchs"
	noKubelet  = "No container metrics"
)

func database() dashboard {
	// Counters of Postgres, read by aktenfuchs.
	postgres := func(by, metric, selector string) string {
		return `max by (` + by + `) (rate(` + metric + `{@app` + selector + `}[$__rate_interval]))`
	}
	return dashboard{
		file: "database", uid: "aktenfuchs-database", title: "aktenfuchs / Database", from: "now-24h", refresh: "1m", postgres: true,
		about: "Postgres holds all documents, so its disk, its replicas and its backups count more than anything else. The upper rows come from aktenfuchs, the lower ones need CloudNativePG.",
		rows: []row{
			{title: "State", panels: []*panel{
				stat("Database", "none", "Whether every process of aktenfuchs can read the database. If not, nobody can open documents: check Postgres and the migration.",
					q(`min(aktenfuchs_database_up{@app})`, "")).yesNo("Reachable", good, "Not reachable", critical).whenEmpty(noNumbers),
				stat("Connections", "percentunit", "Share of what Postgres allows that aktenfuchs has open. At 100 % new requests fail: lower DATABASE_MAX_CONNS or raise max_connections.",
					q(total("", "state", "aktenfuchs_database_connections", "@app")+` / max(aktenfuchs_database_connections_max{@app})`, "")).
					marks(neutral, step{0.7, warning}, step{0.9, critical}).whenEmpty(noNumbers),
				stat("Oldest transaction", "s", "The longest one that is open now. Usually seconds, longer during an export or a backup. For hours it keeps Postgres from cleaning up.",
					q(`max(aktenfuchs_database_oldest_transaction_seconds{@app})`, "")).marks(neutral, step{hour, warning}).whenEmpty("None is open"),
				stat("Size", "bytes", "All tables and indexes. Compare it with the size of the volume.",
					q(`max(aktenfuchs_database_bytes{@app})`, "")).whenEmpty(noNumbers),
				stat("Replication lag", "s", "How far the slowest replica is behind. Under a second is normal. After a failover the missing part would be lost. Needs CloudNativePG.",
					q(`max(cnpg_pg_stat_replication_replay_lag_seconds{@db})`, "")).marks(neutral, step{10, warning}, step{60, critical}).whenEmpty("No replica"),
				stat("Last base backup", "s", "Age of the last one CloudNativePG made, not of the backups of aktenfuchs. It should be younger than the time between two of them.",
					q(baseBackupAge, "")).marks(neutral, step{2 * day, warning}, step{7 * day, critical}).whenEmpty("Not reported"),
			}},
			{title: "Load", panels: []*panel{
				lines("Connections of aktenfuchs by state", "none", "Idle ones are the pool and cost little. waiting: for a lock of somebody else. idle_in_transaction holds locks and does nothing: look for a request that hangs.",
					q(known("state", "aktenfuchs_database_connections", "@app"), "{{state}}")).whenEmpty(noNumbers),
				lines("Locks that somebody waits for", "none", "0 nearly always. If it stays above, one transaction blocks the others: compare with the oldest transaction.",
					q(`max(aktenfuchs_database_locks_waiting{@app})`, "waiting")).whenEmpty(noNumbers),
				lines("Transactions per second", "ops", "A steady number of undone ones is normal: every process asks for new jobs each second and ends without one. If they rise far above that, requests or jobs fail: see the log.",
					q(postgres("result", "aktenfuchs_database_transactions_total", `,result="commit"`), "finished"),
					q(postgres("result", "aktenfuchs_database_transactions_total", `,result="rollback"`), "undone")).whenEmpty(noNumbers),
				bars("Failed statements by reason", count, "1h", "conflict and permission can be normal. deadlock and serialization are tried again. timeout and lock_timeout: something is slow or blocked. connection: Postgres was away.",
					q(grown("reason", "aktenfuchs_db_errors_total", "@app", "$__interval"), "{{reason}}")).whenEmpty("No statement has failed"),
			}},
			{title: "What is slow", panels: []*panel{
				table("Statements by module in the time range", "module is a directory in internal. Work on the one with the most time in all.",
					[][2]string{{"module", "Module"}},
					column{"Time in all", "s", `sum by (module) (increase(aktenfuchs_db_query_duration_seconds_sum{@app}[$__range])) > 0`, nil},
					column{"Statements", count, `sum by (module) (increase(aktenfuchs_db_query_duration_seconds_count{@app}[$__range])) > 0`, nil},
					column{"95 of 100", "s", quantile("0.95", "aktenfuchs_db_query_duration_seconds", "@app", "module, le", "$__range"), []step{{0, neutral}, {0.5, warning}, {2, critical}}},
					column{"Transactions, 95 of 100", "s", quantile("0.95", "aktenfuchs_db_transaction_duration_seconds", "@app", "module, le", "$__range"), nil},
				).size(24, 8).whenEmpty("No statement in this time"),
				lines("Time of the statements", "s", "Of all modules. Milliseconds are normal. If both rise, Postgres is short of memory, CPU or disk.",
					quantiles("aktenfuchs_db_query_duration_seconds", "@app", "$__rate_interval")...).whenEmpty("No statement in this time"),
				lines("Blocks read from memory", "percentunit", "Share of the blocks that were in shared_buffers. Above 95 % is good. Lower for a longer time: raise shared_buffers and the memory. Reading many files, as a backup does, lowers it too.",
					q(postgres("from", "aktenfuchs_database_blocks_total", `,from="cache"`)+` / ignoring (from) (sum(`+postgres("from", "aktenfuchs_database_blocks_total", "")+`) > 0)`, "from memory")).max(1).whenEmpty(noNumbers),
				lines("Connections of the fullest pool", "none", "At max every new request waits: raise DATABASE_MAX_CONNS, or find what keeps the connections in the table above.",
					q(`max by (state) (aktenfuchs_db_pool_connections{@app,state=~"used|max"})`, "{{state}}")).size(8, 8).whenEmpty(noNumbers),
				lines("Wait for a connection", "s", "Time until the pool gives one. Longer than some milliseconds: the pool is too small.",
					quantiles("aktenfuchs_db_pool_wait_seconds", "@app", "$__rate_interval")...).size(8, 8).whenEmpty("Nobody had to wait"),
				lines("Sorted on disk instead of in memory", "Bps", "Temporary files of large sorts. Short peaks are fine. If it goes on while people search, raise work_mem.",
					q(`max(rate(aktenfuchs_database_temp_bytes_total{@app}[$__rate_interval]))`, "written")).size(8, 8).whenEmpty(noNumbers),
			}},
			{title: "Tables and indexes", panels: []*panel{
				table("Tables", "Dead rows wait for vacuum: above 20 % for a longer time it does not keep up. Read whole: how often the table was read from beginning to end in the time range; with many rows an index is missing.",
					[][2]string{{"table", "Table"}},
					column{"Size", "bytes", total("table", "part", "aktenfuchs_table_bytes", "@app"), nil},
					column{"Indexes", "bytes", known("table", "aktenfuchs_table_bytes", `@app,part="indexes"`), nil},
					column{"Rows", "short", known("table", "aktenfuchs_table_rows", `@app,state="live"`), nil},
					column{"Dead rows", "percentunit", known("table", "aktenfuchs_table_rows", `@app,state="dead"`) + ` / (` + total("table", "state", "aktenfuchs_table_rows", "@app") + ` > 1000)`, []step{{0, neutral}, {0.2, warning}}},
					column{"Read whole", "short", `max by (table) (increase(aktenfuchs_table_scans_total{@app,by="all"}[$__range]))`, nil},
					column{"Vacuum", "s", `time() - ` + known("table", "aktenfuchs_table_vacuumed_timestamp_seconds", "@app"), nil},
				).size(24, 9).whenEmpty(noNumbers),
				table("Largest indexes", "One that is large and was not used since the statistics began is useless, unless it keeps values unique.",
					[][2]string{{"index", "Index"}},
					column{"Size", "bytes", known("index", "aktenfuchs_index_bytes", "@app"), nil},
					column{"Uses", "short", known("index", "aktenfuchs_index_scans_total", "@app"), nil},
				).size(8, 8).whenEmpty(noNumbers),
				lines("Size of the database", "bytes", "Follows the documents. If it grows without new ones, look in the table above for what does.",
					q(`max(aktenfuchs_database_bytes{@app})`, "size")).size(8, 8).whenEmpty(noNumbers),
				lines("Oldest transaction number", "short", "Postgres cleans up from 200 million on by itself. Above 1000 million it does not manage to: look for old transactions and replication slots. At 2000 million it stops.",
					q(`max(aktenfuchs_database_transaction_id_age{@app})`, "age")).size(8, 8).whenEmpty(noNumbers),
			}},
			{title: "Instances (needs CloudNativePG)", panels: []*panel{
				states("Which instance is the primary", "A change is a failover or an update. Two primaries at once would be a fault.",
					noPostgres, known("pod", "cnpg_pg_replication_in_recovery", "@db"), "{{pod}}").yesNo("Replica", grey, "Primary", blue),
				lines("Replicas behind the primary", "bytes", "What each replica has not yet replayed. Peaks during an import are normal, a line that rises is not.",
					q(known("application_name", "cnpg_pg_stat_replication_replay_diff_bytes", "@db"), "{{application_name}}")).whenEmpty("No replica"),
				lines("Memory of the instances", "bytes", "Working set of the Postgres containers. At the dashed line the system ends the process. Needs the metrics of the kubelet.",
					q(known("pod", "container_memory_working_set_bytes", `@db,container="postgres"`), "{{pod}}"),
					q(`max(container_spec_memory_limit_bytes{@db,container="postgres"} > 0)`, "limit")).size(8, 8).whenEmpty(noKubelet),
				lines("CPU of the instances", "none", "Cores in use. Needs the metrics of the kubelet.",
					q(`sum by (pod) (rate(container_cpu_usage_seconds_total{@db,container="postgres"}[$__rate_interval]))`, "{{pod}}")).size(8, 8).whenEmpty(noKubelet),
				lines("Volumes in use", "percentunit", "Postgres stops when its volume is full. Enlarge it above 80 %. Needs the volume metrics of the kubelet, which not every storage driver delivers.",
					q(`max by (persistentvolumeclaim) (kubelet_volume_stats_used_bytes{namespace=~"$namespace",persistentvolumeclaim=~"$cluster-[0-9]+.*"} / kubelet_volume_stats_capacity_bytes)`, "{{persistentvolumeclaim}}")).
					max(1).marks(neutral, step{0.8, critical}).line().size(8, 8).whenEmpty("Not reported by the storage driver"),
			}},
			{title: "Write-ahead log and its archive (needs CloudNativePG)", panels: []*panel{
				lines("Write-ahead log written", "Bps", "Follows the import of documents. The archive and the replicas have to keep up with it.",
					q(`sum(`+speed("cnpg_collector_wal_bytes", "@db")+` and on (pod) cnpg_pg_replication_in_recovery{@db} == 0)`, "written")).whenEmpty(noPostgres),
				lines("Write-ahead log on disk", "bytes", "Stays level in normal use. If it only grows, the archive or a replica does not follow and the volume fills up.",
					q(known("pod", "cnpg_collector_pg_wal", `@db,value="size"`), "{{pod}}")).whenEmpty(noPostgres),
				bars("Archived and failed WAL files", "none", "1h", "Without new documents Postgres still archives one file every few minutes. Failed ones are tried again; many in a row mean the archive cannot be reached, and a restore would lose the newest changes.",
					q(`sum(`+rise("cnpg_pg_stat_archiver_archived_count", "@db")+`)`, "archived"),
					q(`sum(`+rise("cnpg_pg_stat_archiver_failed_count", "@db")+`)`, "failed")).whenEmpty(noPostgres),
				bars("Checkpoints", "none", "1h", "Those by time are normal. Many on request mean that more is written than fits into max_wal_size: raise it.",
					q(`sum(`+rise("cnpg_pg_stat_checkpointer_checkpoints_timed", "@db")+`)`, "by time"),
					q(`sum(`+rise("cnpg_pg_stat_checkpointer_checkpoints_req", "@db")+`)`, "on request")).whenEmpty(noPostgres),
			}},
		},
	}
}
