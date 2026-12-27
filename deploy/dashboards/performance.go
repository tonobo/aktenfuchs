package main

// byRole makes one line of the pods of a role, because every update brings new
// pods. It takes the role from the name of the pod.
func byRole(expr string) string {
	return "max by (role) (label_replace(" + expr + `, "role", "$1", "pod", "aktenfuchs-([a-z]+)-.*"))`
}

func performance() dashboard {
	return dashboard{
		file: "performance", uid: "aktenfuchs-performance", title: "aktenfuchs / Performance", from: "now-6h", refresh: "1m",
		about: "How fast aktenfuchs answers and works, and what it needs for that.",
		rows: []row{
			{title: "Requests", panels: []*panel{
				stat("Requests / minute", "none", "Of the whole time range. Without event streams it says how much the app is used.",
					q(`sum(rate(aktenfuchs_http_requests_total{@app}[$__range])) * 60`, "")).decimals(1).whenEmpty("No requests"),
				stat("Failed requests", "percentunit", "Answers with status 5xx in the time range. Should be 0. Search the log for \"level\":\"ERROR\".",
					q(`(sum(rate(aktenfuchs_http_requests_total{@app,status=~"5.."}[$__range])) or vector(0)) / sum(rate(aktenfuchs_http_requests_total{@app}[$__range]))`, "")).
					marks(neutral, step{0.01, warning}, step{0.05, critical}).whenEmpty("No requests"),
				stat("Slow requests", "s", "95 of 100 requests take less than this, over the whole time range. Above a second people notice it. The table below shows which route it is.",
					q(quantile("0.95", "aktenfuchs_http_request_duration_seconds", "@app", "le", "$__range"), "")).
					marks(neutral, step{1, warning}, step{3, critical}).whenEmpty("No requests"),
				stat("Slow searches", "s", "95 of 100 searches take less than this, over the whole time range. Above a second look at the database: memory first, then slow queries.",
					q(quantile("0.95", "aktenfuchs_search_duration_seconds", "@app", "le", "$__range"), "")).
					marks(neutral, step{1, warning}, step{3, critical}).whenEmpty("No searches"),
				stat("Longest wait", "s", "How long the oldest due job has been waiting. Above half an hour the worker stands still or the AI provider does not answer.",
					q(orZero("queue", `max(aktenfuchs_job_oldest_queued_seconds{@app})`), "")).
					marks(neutral, step{10 * minute, warning}, step{30 * minute, critical}).whenEmpty("No metrics"),
				stat("Restarts", "none", "Of the containers, in the time range. A restart without an update has a reason: look at the log before it and at the memory. Needs kube-state-metrics.",
					q(`sum(increase(kube_pod_container_status_restarts_total{@pod}[$__range]))`, "")).
					decimals(0).marks(neutral, step{1, warning}).whenEmpty("No kube-state-metrics"),
				lines("Requests per second by result", "reqps", "4xx are wrong requests, for example an ended login. 5xx are faults of aktenfuchs or its database.",
					q(`sum by (class) (label_replace(rate(aktenfuchs_http_requests_total{@app}[$__rate_interval]), "class", "${1}xx", "status", "(.).."))`, "{{class}}")).whenEmpty("No requests"),
				lines("Time to answer", "s", "Without event streams. If only the slowest rise, one route is slow; if all rise, the database or the CPU is short.",
					quantiles("aktenfuchs_http_request_duration_seconds", "@app", "$__rate_interval")...).whenEmpty("No requests"),
				table("Slowest routes in the time range", "Sorted by the time that 95 of 100 requests stay below. Work on a route that is slow and used often. The largest value it can show is the largest limit of the histogram.",
					[][2]string{{"method", "Method"}, {"route", "Route"}},
					column{"95 of 100", "s", `topk(15, histogram_quantile(0.95, sum by (method, route, le) (rate(aktenfuchs_http_request_duration_seconds_bucket{@app}[$__range]))) > 0)`, []step{{0, neutral}, {1, warning}, {3, critical}}},
					column{"Average", "s", `sum by (method, route) (rate(aktenfuchs_http_request_duration_seconds_sum{@app}[$__range])) / (sum by (method, route) (rate(aktenfuchs_http_request_duration_seconds_count{@app}[$__range])) > 0)`, nil},
					column{"Requests", count, `sum by (method, route) (increase(aktenfuchs_http_request_duration_seconds_count{@app}[$__range])) > 0`, nil},
				).size(14, 10).whenEmpty("No requests in this time"),
				table("Routes with errors in the time range", "Answers with status 5xx. Every line is a fault. The log names the reason.",
					[][2]string{{"method", "Method"}, {"route", "Route"}, {"status", "Status"}},
					column{"Errors", count, `sum by (method, route, status) (increase(aktenfuchs_http_requests_total{@app,status=~"5.."}[$__range])) > 0`, []step{{0, neutral}, {1, critical}}},
				).size(10, 10).whenEmpty("No errors in this time"),
			}},
			{title: "Work on new documents", panels: []*panel{
				lines("From arrival until a document is ready", "s", "All processing with all waiting, in the 6 hours before each point. A minute or two is normal, longer after a large import.",
					quantiles("aktenfuchs_document_ready_seconds", "@app", "6h")...).whenEmpty("No new document in this time"),
				lines("Steps of the processing, 95 of 100", "s", "read contains ocr. ocr, classify and embed wait for the AI provider, the others need CPU and disk of the worker.",
					part95("aktenfuchs_processing_step_duration_seconds", "@app", "step", "2h")).whenEmpty("No new document in this time"),
				lines("Programs that aktenfuchs starts, 95 of 100", "s", "tesseract is slow by nature and only needed without a provider for text recognition. gotenberg converts Office files.",
					part95("aktenfuchs_tool_duration_seconds", "@app", "tool", "2h")).whenEmpty("No program has run in this time"),
				bars("Runs of programs that failed", count, "1h", "failed is often the fault of the file. The same program in every run: it is missing or broken. timeout: the file is too large or damaged.",
					q(grown("tool, result", "aktenfuchs_tool_runs_total", `@app,result=~"failed|timeout"`, "$__interval"), "{{tool}} {{result}}")).whenEmpty("No program has failed"),
			}},
			{title: "Jobs", panels: []*panel{
				lines("Jobs that wait", "none", "Reading, sorting, mail and other work in the background. A peak after an import is normal if it gets smaller again.",
					q(`max by (kind) (aktenfuchs_jobs{@app,state="queued"})`, "{{kind}}")).whenEmpty("No job is waiting"),
				lines("Oldest job that waits", "s", "Better than the number, because one large document may take long. If it rises evenly, nothing works on this kind.",
					q(`max by (kind) (aktenfuchs_job_oldest_queued_seconds{@app}) > 0`, "{{kind}}")).
					marks(neutral, step{30 * minute, warning}).line().whenEmpty("No job is waiting"),
				lines("Places for jobs", "none", "Jobs that run and those that may run at once, of all workers. If all are busy for hours and the CPU is not, allow more.",
					q(`sum by (state) (aktenfuchs_job_slots{@app})`, "{{state}}")).whenEmpty(noNumbers),
				bars("Finished job runs", count, "1h", "Repeated ones failed and are tried again later, often because a provider was busy. Dead ones are given up: the settings of the app show the reason and a button to repeat them.",
					q(grown("result", "aktenfuchs_job_results_total", "@app", "$__interval"), "{{result}}")).whenEmpty("No job has run since the start"),
				table("Jobs by kind in the time range", "Which work takes the time. A kind with many repeats has a reason in the log.",
					[][2]string{{"kind", "Kind"}},
					column{"Runs", count, grown("kind", "aktenfuchs_job_duration_seconds_count", "@app", "$__range") + ` > 0`, nil},
					column{"Average", "s", `sum by (kind) (rate(aktenfuchs_job_duration_seconds_sum{@app}[$__range])) / (sum by (kind) (rate(aktenfuchs_job_duration_seconds_count{@app}[$__range])) > 0)`, nil},
					column{"95 of 100", "s", `histogram_quantile(0.95, sum by (kind, le) (rate(aktenfuchs_job_duration_seconds_bucket{@app}[$__range]))) > 0`, nil},
					column{"Not successful", "percentunit", grown("kind", "aktenfuchs_job_results_total", `@app,result!="ok"`, "$__range") + ` / (` + grown("kind", "aktenfuchs_job_results_total", "@app", "$__range") + ` > 0) > 0`, []step{{0, neutral}, {0.1, warning}, {0.5, critical}}},
				).size(12, 8).whenEmpty("No job has run in this time"),
				table("Regular tasks", "Housekeeping. A task that fails has its reason in the log.",
					[][2]string{{"task", "Task"}},
					column{"Last run", "s", `time() - ` + known("task", "aktenfuchs_periodic_last_run_timestamp_seconds", "@app"), nil},
					column{"Fails", "bool_yes_no", known("task", "aktenfuchs_periodic_failing", "@app"), []step{{0, neutral}, {1, critical}}},
				).size(12, 8).whenEmpty("No task has run yet"),
			}},
			{title: "Search", panels: []*panel{
				lines("Time of searches", "s", "Under half a second feels immediate.",
					quantiles("aktenfuchs_search_duration_seconds", "@app", "2h")...).whenEmpty("No searches in this time"),
				lines("Parts of a search, 95 of 100", "s", "text and near are the database: memory first. embed is the wait for the AI provider, load reads the documents of the page.",
					part95("aktenfuchs_search_phase_duration_seconds", "@app", "phase", "2h")).whenEmpty("No searches in this time"),
				bars("Searches", count, "1h", "All kinds, also those at every key in the palette. To compare with their time: one slow search in a quiet hour says little.",
					q(grown("result", "aktenfuchs_searches_total", "@app", "$__interval"), "{{result}}")).whenEmpty("No searches in this time"),
				bars("Searches by words only", count, "1h", "Why the meaning was left out. timeout and provider: the provider was slow or away. limit: our own limit. not_configured: there is no provider, which is fine if you want none.",
					q(grown("reason", "aktenfuchs_search_degraded_total", "@app", "$__interval"), "{{reason}}")).whenEmpty("Every search had its meaning"),
			}},
			{title: "Processes", panels: []*panel{
				lines("Memory", "bytes", "Of the largest process of each role, without the PDF tools it starts. A line that only rises over days is a leak.",
					q(`max by (role) (process_resident_memory_bytes{@app})`, "{{role}}")).whenEmpty(noNumbers),
				lines("Memory of the containers in use", "percentunit", "Share of the limit, with the PDF tools, for the fullest container of each role. At 100 % the system ends the container. Raise the limit when it stays above 80 %. Needs the metrics of the kubelet.",
					q(byRole(`container_memory_working_set_bytes{@pod} / (container_spec_memory_limit_bytes{@pod} > 0)`), "{{role}}")).
					max(1).marks(neutral, step{0.9, critical}).line().whenEmpty(noKubelet),
				lines("CPU of the containers", "none", "Cores in use by the busiest container of each role, with the PDF tools. The worker needs much while it reads documents. Needs the metrics of the kubelet.",
					q(byRole(`rate(container_cpu_usage_seconds_total{@pod}[$__rate_interval])`), "{{role}}")).whenEmpty(noKubelet),
				lines("Goroutines", "none", "Tasks inside the largest process of each role. Level or up and down is normal, a line that only rises is a leak.",
					q(`max by (role) (go_goroutines{@app})`, "{{role}}")).whenEmpty(noNumbers),
				lines("Free space for temporary files", "percentunit", "Of the fullest process. Uploads and the PDF tools need it: at 0 no document is taken in.",
					q(`min(aktenfuchs_temp_bytes{@app,state="free"} / ignoring (state) aktenfuchs_temp_bytes{@app,state="total"})`, "free")).max(1).whenEmpty(noNumbers),
				bars("Crashes and refusals", count, "1h", "Handlers that crashed and background work that had to be started again are faults: see the log. Turned down by a limit: if it hits real people, the limit is too low.",
					q(`sum(increase(aktenfuchs_http_panics_total{@app}[$__interval]))`, "crashed requests"),
					q(grown("", "aktenfuchs_background_restarts_total", "@app", "$__interval"), "background work restarted"),
					q(grown("", "aktenfuchs_rate_limited_total", "@app", "$__interval"), "turned down by a limit")).whenEmpty("Nothing of this in this time"),
				table("Processes now", "What runs and since when. A young process without an update has been restarted.",
					[][2]string{{"role", "Role"}, {"pod", "Pod"}, {"instance", "Address"}},
					column{"Running for", "s", `time() - max by (role, pod, instance) (process_start_time_seconds{@app})`, nil},
					column{"Memory", "bytes", `max by (role, pod, instance) (process_resident_memory_bytes{@app})`, nil},
					column{"Open files", "percentunit", `max by (role, pod, instance) (process_open_fds{@app} / process_max_fds{@app})`, []step{{0, neutral}, {0.8, critical}}},
				).size(24, 7).whenEmpty(noNumbers),
				table("Versions now", "More than one for longer than a rollout takes: an old process was forgotten.",
					[][2]string{{"version", "Version"}, {"goversion", "Go"}},
					column{"Processes", count, `count by (version, goversion) (aktenfuchs_build_info{@app})`, nil},
				).size(12, 7).whenEmpty(noNumbers),
				table("Numbers read from the database", "Groups of metrics. If one does not work, its panels show old numbers for 15 minutes and then nothing. See the log of any process.",
					[][2]string{{"group", "Group"}},
					column{"Age", "s", `max by (group) (aktenfuchs_metrics_group_age_seconds{@app})`, nil},
					column{"Works", "bool_yes_no", `min by (group) (aktenfuchs_metrics_group_up{@app})`, []step{{0, critical}, {1, neutral}}},
					column{"Takes", "s", `max by (group) (aktenfuchs_metrics_group_duration_seconds{@app})`, []step{{0, neutral}, {2, warning}}},
				).size(12, 7).whenEmpty(noNumbers),
			}},
		},
	}
}
