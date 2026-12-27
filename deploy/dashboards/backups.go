package main

const (
	noTarget = "No target for backups"

	// The plugin for Barman has its own metric, the built-in backup another.
	baseBackupAge = `time() - (max({__name__=~"barman_cloud_cloudnative_pg_io_last_available_backup_timestamp|cnpg_collector_last_available_backup_timestamp",@db}) > 0)`
)

func backups() dashboard {
	return dashboard{
		file: "backups", uid: "aktenfuchs-backups", title: "aktenfuchs / Backups and integrity", from: "now-30d", refresh: "5m", postgres: true,
		about: "Whether the documents could be brought back, and whether they are still the ones that were stored.",
		rows: []row{
			{title: "Backups of aktenfuchs", panels: []*panel{
				stat("Targets", "none", "Without a target aktenfuchs makes no backup of its own. Set one up in the settings, see docs/backup.md.",
					q(`max(aktenfuchs_backup_targets{@app})`, "")).marks(warning, step{1, neutral}).whenEmpty("No metrics"),
				stat("Newest backup", "s", "Of the target that is furthest behind. There is one every day, so more than 36 hours is a fault: \"aktenfuchs backup status\" shows the reason.",
					q(`time() - min(aktenfuchs_backup_last_success_timestamp_seconds{@app})`, "")).
					marks(neutral, step{36 * hour, critical}).whenEmpty(noTarget),
				stat("Last check", "s", "How long ago aktenfuchs last looked whether everything is still there. More than two days: changes would go unnoticed, see the log of the worker.",
					q(`time() - min(aktenfuchs_backup_last_check_timestamp_seconds{@app})`, "")).
					marks(neutral, step{2 * day, critical}).whenEmpty(noTarget),
				stat("Last proof", "s", "Only this shows that you can really open the backup. After 90 days run \"aktenfuchs backup verify\".",
					q(`time() - min(aktenfuchs_backup_last_proof_timestamp_seconds{@app})`, "")).
					marks(neutral, step{90 * day, warning}).whenEmpty(noTarget),
				stat("Against deletion", "none", "Whether the last test could delete something that is locked. If yes, somebody with the keys of this server can delete the backup: use a bucket with Object Lock.",
					q(`min(aktenfuchs_backup_protected{@app})`, "")).yesNo("Protected", good, "Not protected", warning).whenEmpty(noTarget),
				stat("Problems", "none", "Kinds of problems the last check found. Follow docs/backup.md before you delete anything, it can be an attack.",
					q(`sum(max by (target, check) (aktenfuchs_backup_problem{@app}))`, "")).
					marks(neutral, step{1, critical}).whenEmpty(noTarget),
				states("What the checks found", "Of all targets. Red: the check found something in that time. missing: a file is gone. hidden: a file was deleted but can be brought back. changed: not what was stored. lock: the protection is weaker than it should be. settings: the bucket was changed. unusual: far more was deleted here than usual.",
					noTarget, `max by (check) (aktenfuchs_backup_problem{@app})`, "{{check}}").
					yesNo("Problem", critical, "Fine", grey),
				lines("Size of the backup", "bytes", "Of all objects at each target. It grows with the documents. A sudden rise costs money, a sudden fall needs an explanation.",
					q(`max by (target) (aktenfuchs_backup_bytes{@app})`, "{{target}}")).whenEmpty(noTarget),
				lines("Snapshots", "none", "How many states you can go back to. It levels off when old ones are removed.",
					q(`max by (target) (aktenfuchs_backup_snapshots{@app})`, "{{target}}")).whenEmpty(noTarget),
				lines("Age of the newest backup over time", "s", "A saw with one tooth for each day. A higher tooth is a day without a backup.",
					q(`time() - max by (target) (aktenfuchs_backup_last_success_timestamp_seconds{@app})`, "{{target}}")).
					marks(neutral, step{36 * hour, critical}).line().whenEmpty(noTarget),
				states("When a run failed", "Red: the last run failed, or what comes after a snapshot. It is tried again every hour, so a short time does no harm. The log of the worker names the reason.",
					noTarget, known("target", "aktenfuchs_backup_failing", "@app"), "{{target}}").yesNo("Failed", critical, "Fine", grey),
				lines("Until the first lock ends", "s", "Time left for the shortest lock of what the snapshots need. After it somebody with the keys of this server could delete it. Every run extends it, so it must not fall towards 0.",
					q(known("target", "aktenfuchs_backup_lock_until_timestamp_seconds", "@app")+` - time()`, "{{target}}")).whenEmpty("No lock reported"),
			}},
			{title: "Integrity of the stored files", panels: []*panel{
				stat("Last check of the files", "s", "How long ago the nightly check compared the files with their fingerprints. More than two days: the worker does not run at night. After a restart aktenfuchs does not know it, so this looks back a week.",
					q(`time() - max(max_over_time(aktenfuchs_integrity_last_run_timestamp_seconds{@app}[7d]) > 0)`, "")).
					marks(neutral, step{2 * day, warning}).whenEmpty("No check in the last week").size(6, 8),
				lines("Problems found", "none", "hash: a file has changed. missing: a file is gone. orphan: a file belongs to no document. Must be 0. Otherwise keep your old backups and follow docs/backup.md.",
					q(`max by (check) (last_over_time(aktenfuchs_integrity_errors{@app}[1d]))`, "{{check}}")).size(18, 8).whenEmpty("No check has run yet"),
			}},
			{title: "Backups of the database (needs CloudNativePG)", panels: []*panel{
				stat("Age of the last base backup", "s", "Made by CloudNativePG, independent of the backups above. Should be younger than the time between two of them.",
					q(baseBackupAge, "")).
					marks(neutral, step{2 * day, warning}, step{7 * day, critical}).whenEmpty("No base backup reported").size(8, 4),
				stat("You can go back to", "dateTimeAsIso", "The oldest moment the database can be restored to.",
					q(`1000 * (min({__name__=~"barman_cloud_cloudnative_pg_io_first_recoverability_point|cnpg_collector_first_recoverability_point",@db} > 0))`, "")).
					whenEmpty("No base backup reported").size(8, 4),
				stat("Time since the last archived WAL file", "s", "What would be lost at most if all instances were gone now. Usually some minutes.",
					q(`max(cnpg_pg_stat_archiver_seconds_since_last_archival{@db} >= 0)`, "")).
					marks(neutral, step{hour, warning}, step{6 * hour, critical}).whenEmpty("Nothing archived yet").size(8, 4),
			}},
		},
	}
}
