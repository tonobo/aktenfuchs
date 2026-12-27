package main

func overview() dashboard {
	return dashboard{
		file: "overview", uid: "aktenfuchs", title: "aktenfuchs / Overview", from: "now-24h", refresh: "1m", postgres: true,
		about: "Is everything fine? The few numbers that matter; click one to see what is behind it.",
		rows: []row{
			{title: "Is it fine?", panels: []*panel{
				stat("aktenfuchs", "none", "Whether all processes run and can read the database. If not, nobody can open documents: check the pods, Postgres and the migration.",
					q(`min(aktenfuchs_database_up{@app})`, "")).yesNo("Fine", good, "No database", critical).whenEmpty("Not running").opens("aktenfuchs-performance"),
				stat("Failed requests", "percentunit", "Answers with status 5xx in the time range. Should be 0 %.",
					q(`(sum(rate(aktenfuchs_http_requests_total{@app,status=~"5.."}[$__range])) or vector(0)) / sum(rate(aktenfuchs_http_requests_total{@app}[$__range]))`, "")).
					marks(neutral, step{0.01, warning}, step{0.05, critical}).whenEmpty("No requests").opens("aktenfuchs-performance"),
				stat("Longest wait", "s", "How long the oldest job that is due has been waiting. Above half an hour the worker stands still or the AI provider does not answer.",
					q(orZero("queue", `max(aktenfuchs_job_oldest_queued_seconds{@app})`), "")).
					marks(neutral, step{10 * minute, warning}, step{30 * minute, critical}).whenEmpty("No metrics").opens("aktenfuchs-performance"),
				stat("Jobs given up", "none", "They are not tried again by themselves. The settings of the app show the reason and a button to repeat them.",
					q(orZero("queue", `sum(max by (kind) (aktenfuchs_jobs{@app,state="dead"}))`), "")).
					marks(neutral, step{1, warning}).whenEmpty("No metrics").opens("aktenfuchs-performance"),
				stat("Failing channels", "none", "Mailboxes, folders and scanners whose last fetch failed. Test them in the settings: passwords expire, servers change.",
					q(`sum(max by (channel) (aktenfuchs_channel_failing{@app}))`, "")).
					marks(neutral, step{1, warning}).whenEmpty("No channel").opens("aktenfuchs-import"),
				stat("Newest backup", "s", "Age of the newest backup of aktenfuchs at the target that is furthest behind. There is one every day.",
					q(`time() - min(aktenfuchs_backup_last_success_timestamp_seconds{@app})`, "")).
					marks(neutral, step{36 * hour, critical}).whenEmpty("Not set up").opens("aktenfuchs-backups"),
				table("Alerts that fire", "From the rules that come with aktenfuchs. docs/operations.md says what to do for each. Stays empty, too, if the rules are not loaded into this Prometheus.",
					[][2]string{{"alertname", "Alert"}, {"severity", "Severity"}},
					column{"Number", count, `count by (alertname, severity) (ALERTS{alertname=~"Aktenfuchs.*",alertstate="firing"})`, []step{{0, neutral}, {1, critical}}},
				).size(24, 5).whenEmpty("No alert fires"),
			}},
			{title: "What happens", panels: []*panel{
				stat("Documents", count, "All documents, without those in the trash.",
					q(orZero("documents", `sum(max by (status) (aktenfuchs_documents{@app,status!="trashed"}))`), "")).whenEmpty("No metrics").opens("aktenfuchs-use"),
				stat("In the inbox", count, "Documents that wait for a person. If it only grows, nobody files them.",
					q(orZero("documents", `max(aktenfuchs_documents{@app,status="inbox"})`), "")).whenEmpty("No metrics").opens("aktenfuchs-use"),
				stat("New documents", count, "In the time range, from everywhere.",
					q(countOrZero(grown("", "aktenfuchs_ingested_documents_total", "@app", "$__range")), "")).whenEmpty("No metrics").decimals(0).opens("aktenfuchs-import"),
				stat("Files not taken in", count, "In the time range. The log names the reason; often it is a broken or protected file.",
					q(countOrZero(grown("", "aktenfuchs_ingest_failures_total", "@app", "$__range")), "")).whenEmpty("No metrics").decimals(0).marks(neutral, step{1, warning}).opens("aktenfuchs-import"),
				money("AI this month", "Since the first of the month, estimated by aktenfuchs, in the currency of the provider. Compare it with the limit of your key.", spent("", "month")).opens("aktenfuchs-fips"),
				stat("Active, 7 days", count, "Different people who did something in the last 7 days.",
					q(orZero("use", known("activity", "aktenfuchs_active_users", `@app,activity="any",window="7d"`)), "")).whenEmpty("No metrics").opens("aktenfuchs-use"),
				bars("New documents by way in", count, "1h", "The way a document came. A way that is missing for days although you use it: look at the dashboard about import.",
					q(grown("source", "aktenfuchs_ingested_documents_total", "@app", "$__interval"), "{{source}}")).whenEmpty("No new document in this time"),
				lines("Requests per second by result", "reqps", "4xx are wrong requests, for example an ended login. 5xx are faults of aktenfuchs or its database.",
					q(`sum by (class) (label_replace(rate(aktenfuchs_http_requests_total{@app}[$__rate_interval]), "class", "${1}xx", "status", "(.).."))`, "{{class}}")).whenEmpty("No requests"),
			}},
		},
	}
}
