package main

const (
	noChannel = "No mailbox, folder or scanner"
	noMail    = "Mail is not received here"
)

func imports() dashboard {
	return dashboard{
		file: "import", uid: "aktenfuchs-import", title: "aktenfuchs / Import and connections", from: "now-7d", refresh: "1m",
		about: "Whether documents arrive from everywhere, and whether the other systems answer.",
		rows: []row{
			{title: "Documents that arrive", panels: []*panel{
				stat("New documents", count, "In the time range, from everywhere.",
					q(countOrZero(grown("", "aktenfuchs_ingested_documents_total", "@app", "$__range")), "")).whenEmpty("No metrics").decimals(0),
				stat("Files not taken in", count, "In the time range. The panel about reasons says why.",
					q(countOrZero(grown("", "aktenfuchs_ingest_failures_total", "@app", "$__range")), "")).whenEmpty("No metrics").decimals(0).marks(neutral, step{1, warning}),
				stat("Already there", count, "Files in the time range that were in the archive before, so nothing was stored. Normal when a mailbox or a folder is read again.",
					q(countOrZero(`sum(increase(aktenfuchs_ingest_duplicates_total{@app}[$__range]))`), "")).whenEmpty("No metrics").decimals(0),
				stat("Failing channels", "none", "Mailboxes, folders and scanners whose last fetch failed. Test them in the settings: passwords expire, servers change.",
					q(total("", "channel", "aktenfuchs_channel_failing", "@app"), "")).marks(neutral, step{1, warning}).whenEmpty("No channel"),
				stat("New sign-in needed", "none", "Mailboxes whose owner has to sign in again. Nobody else can do that.",
					q(orZero("queue", total("", "channel", "aktenfuchs_channel_problem", `@app,problem="login_expired"`)), "")).marks(neutral, step{1, warning}).whenEmpty("No metrics"),
				stat("Failing systems", "none", "Webhooks and Firefly connections whose last request failed. The settings of their owner show the reason.",
					q(orZero("documents", total("", "kind", "aktenfuchs_connections", `@app,state="failing"`)), "")).marks(neutral, step{1, warning}).whenEmpty("No metrics"),
				bars("New documents by way in", count, "1h", "A way that is missing for days although you use it does not work any more.",
					q(grown("source", "aktenfuchs_ingested_documents_total", "@app", "$__interval"), "{{source}}")).whenEmpty("No new document in this time"),
				bars("Files not taken in, by reason", count, "1h", "too_large: raise the limit or scan with fewer dots. unsupported and empty: the file itself. internal: a fault, see the log.",
					q(grown("reason", "aktenfuchs_ingest_refusals_total", "@app", "$__interval"), "{{reason}}")).whenEmpty("No failure in this time"),
			}},
			{title: "Mailboxes, folders and scanners", panels: []*panel{
				states("Which channel failed when", "By kind and id. Red for longer than an hour: test it in the settings.",
					noChannel, known("channel, kind", "aktenfuchs_channel_failing", "@app"), "{{kind}} {{channel}}").
					yesNo("Fails", critical, "Works", grey),
				table("Channels now", "A mailbox is fetched every few minutes, also when nothing is new. Sign in again: only the owner can do that, in the settings.",
					[][2]string{{"kind", "Kind"}, {"channel", "Channel"}},
					column{"Last success", "s", `time() - ` + known("kind, channel", "aktenfuchs_channel_last_success_timestamp_seconds", "@app"), []step{{0, neutral}, {6 * hour, warning}}},
					column{"Fails", "bool_yes_no", known("kind, channel", "aktenfuchs_channel_failing", "@app"), []step{{0, neutral}, {1, critical}}},
					column{"Sign in again", "bool_yes_no", known("kind, channel", "aktenfuchs_channel_problem", `@app,problem="login_expired"`), []step{{0, neutral}, {1, critical}}},
				).size(12, 8).whenEmpty(noChannel),
				bars("Mails by result", count, "1h", "known: seen before. refused: nothing in it that we take. failed: tried again, see the log if it goes on.",
					q(grown("result", "aktenfuchs_mails_total", "@app", "$__interval"), "{{result}}")).whenEmpty("No mail in this time"),
				lines("Time of a fetch by kind, 95 of 100", "s", "A server that takes longer and longer soon ends in a timeout.",
					part95("aktenfuchs_channel_poll_duration_seconds", "@app", "kind", "6h")).whenEmpty(noChannel),
			}},
			{title: "Mail from printers (SMTP)", panels: []*panel{
				stat("Certificate ends in", "s", "After that printers refuse to send. It should be renewed by itself some weeks before.",
					q(`min(aktenfuchs_smtp_certificate_expiry_timestamp_seconds{@app} > 0) - time()`, "")).
					marks(critical, step{7 * day, warning}, step{14 * day, neutral}).size(6, 8).whenEmpty("No certificate"),
				bars("Sign-ins of printers", count, "1h", "refused: a wrong password in the printer. Many from nowhere: somebody is guessing.",
					q(grown("result", "aktenfuchs_smtp_logins_total", "@app", "$__interval"), "{{result}}")).size(9, 8).whenEmpty(noMail),
				bars("Refused recipients by reason", count, "1h", "unknown: a wrong address in the printer. not_ready: the channel has neither a password nor senders. login: the printer does not sign in. sender: its address is not on the list.",
					q(grown("reason", "aktenfuchs_smtp_recipients_refused_total", "@app", "$__interval"), "{{reason}}")).size(9, 8).whenEmpty("No refused recipient"),
			}},
			{title: "Other systems", panels: []*panel{
				bars("Requests to others that failed", count, "1h", "By system and answer. blocked: the address is in a private network and not allowed. 4xx: the other side does not accept us, often an old password.",
					q(grown("target, result", "aktenfuchs_outbound_requests_total", `@app,result!~"2xx|3xx"`, "$__interval"), "{{target}} {{result}}")).whenEmpty("No failed request"),
				lines("Time of the other systems, 95 of 100", "s", "A slow one only delays its own jobs.",
					part95("aktenfuchs_outbound_request_duration_seconds", "@app", "target", "6h")).whenEmpty("No request in this time"),
				bars("Notifications by result", count, "1h", "gone: the device does not exist any more and is forgotten. refused by all: the keys for push of this server are wrong.",
					q(grown("result", "aktenfuchs_push_messages_total", "@app", "$__interval"), "{{result}}")).whenEmpty("No notification in this time"),
				stat("Firefly suggestions", count, "Transactions somebody should look at. Many open ones: the matching asks too often.",
					q(known("state", "aktenfuchs_firefly_suggestions", "@app"), "{{state}}")).size(12, 8).whenEmpty("Firefly is not connected"),
			}},
		},
	}
}
