package main

func use() dashboard {
	const (
		window = `@app,window="$window"`
		nobody = "Nobody in this time"
	)
	active := func(window string) string {
		return orZero("use", known("activity", "aktenfuchs_active_users", `@app,activity="any",window="`+window+`"`))
	}
	did := func(action string) string {
		return known("user", "aktenfuchs_user_actions", window+`,action="`+action+`"`)
	}
	spent := func(currency string) string {
		return total("user", "feature", "aktenfuchs_user_ai_cost", window+`,currency="`+currency+`"`)
	}
	return dashboard{
		file: "use", uid: "aktenfuchs-use", title: "aktenfuchs / Use", from: "now-30d", refresh: "5m", window: true,
		about: "Who uses aktenfuchs, how much, and how the archive grows. People appear with their id only.",
		rows: []row{
			{title: "People", panels: []*panel{
				stat("Active, a day", count, "Different people who did something in the last 24 hours. A session, an API token or an action counts.",
					q(active("1d"), "")).whenEmpty("No metrics"),
				stat("Active, 7 days", count, "Different people who did something in the last 7 days.",
					q(active("7d"), "")).whenEmpty("No metrics"),
				stat("Active, 30 days", count, "Different people who did something in the last 30 days. Compare it with the people who have a login.",
					q(active("30d"), "")).whenEmpty("No metrics"),
				stat("With a login", count, "People who can sign in, without those that are switched off.",
					q(known("state", "aktenfuchs_users", `@app,state="active"`), "")).whenEmpty("No metrics"),
				stat("Signed in", count, "Sign-ins that are still valid. One person can have several, one for each device.",
					q(`max(aktenfuchs_sessions{@app})`, "")).whenEmpty("No metrics"),
				stat("App open now", count, "Browsers that listen for changes at this moment.",
					q(`sum(aktenfuchs_event_streams{@app})`, "")).whenEmpty("No metrics"),
				lines("Active people", count, "If the line of 7 days falls while the number of logins stays, people stop using it: ask them why.",
					q(known("activity", "aktenfuchs_active_users", `@app,activity="any",window="1d"`), "in a day"),
					q(known("activity", "aktenfuchs_active_users", `@app,activity="any",window="7d"`), "in 7 days"),
					q(known("activity", "aktenfuchs_active_users", `@app,activity="any",window="30d"`), "in 30 days")).whenEmpty("No metrics"),
				ranking("What people use it for", count, "Different people who did this in the chosen time. Something nobody uses is hard to find or not needed.",
					q(`sort_desc(`+known("activity", "aktenfuchs_active_users", window+`,activity!="any"`)+` > 0)`, "{{activity}}")).whenEmpty(nobody),
				table("Top users by id", "The people with the highest values in the chosen time (at the top); documents and files are those of now. other: everybody else. none: groups, businesses and deleted people. EUR and USD are the estimated cost of the AI. An admin finds the name for an id in the settings.",
					[][2]string{{"user", "User"}},
					column{"Actions", count, total("user", "action", "aktenfuchs_user_actions", window), nil},
					column{"Uploads", count, did("upload"), nil},
					column{"Filed", count, did("file"), nil},
					column{"Edits", count, did("edit"), nil},
					column{"Questions", count, did("question"), nil},
					column{"Shares", count, did("share"), nil},
					column{"Documents", count, known("user", "aktenfuchs_user_documents", "@app"), nil},
					column{"Files", "bytes", known("user", "aktenfuchs_user_storage_bytes", "@app"), nil},
					column{"EUR", "currencyEUR", spent("EUR"), nil},
					column{"USD", "currencyUSD", spent("USD"), nil},
				).size(24, 10).whenEmpty("No users, or METRICS_USERS is 0"),
			}},
			{title: "Documents", panels: []*panel{
				stat("Documents", count, "All documents, without those in the trash.",
					q(orZero("documents", total("", "status", "aktenfuchs_documents", `@app,status!="trashed"`)), "")).whenEmpty("No metrics"),
				stat("In the inbox", count, "Documents that wait for a person. If it only grows, nobody files them.",
					q(orZero("documents", `aktenfuchs_documents{@app,status="inbox"}`), "")).whenEmpty("No metrics"),
				stat("Oldest in inbox", "s", "How long the oldest document has waited in the inbox. After a month it may be forgotten.",
					q(`max(aktenfuchs_inbox_oldest_seconds{@app}) > 0`, "")).marks(neutral, step{30 * day, warning}).whenEmpty("Inbox is empty"),
				stat("Time to file", "s", "Half of the documents filed in the last 30 days were filed within this time after they arrived. Imports do not count.",
					q(known("quantile", "aktenfuchs_time_to_file_seconds", `@app,quantile="0.5"`), "")).whenEmpty("Nothing filed"),
				stat("Files itself", "percentunit", "Share of the documents in the time range that were filed by a rule instead of a person.",
					q(grown("", "aktenfuchs_documents_filed_total", `@app,by="machine"`, "$__range")+` / (`+grown("", "aktenfuchs_documents_filed_total", "@app", "$__range")+` > 0)`, "")).whenEmpty("No automatic one"),
				stat("Stored files", "bytes", "Size of all files in the database.",
					q(`max(aktenfuchs_blob_bytes{@app})`, "")).whenEmpty("No metrics"),
				bars("New documents by way in", count, "1d", "How documents come: uploads and photos, mail, scanners, folders and imports.",
					q(grown("source", "aktenfuchs_ingested_documents_total", "@app", "$__interval"), "{{source}}")).whenEmpty("No new document in this time"),
				lines("Documents that are not filed", count, "Processing should always go back to 0. The inbox should not only grow. The trash is emptied by itself.",
					q(known("status", "aktenfuchs_documents", `@app,status!="filed"`), "{{status}}")).whenEmpty("No document yet"),
				areas("Inbox by age", count, "Time since the documents arrived. Much that is older than a month: people do not clean up, or something should file itself.",
					q(`max(aktenfuchs_inbox_documents{@app,age="1d"})`, "up to a day"),
					q(`max(aktenfuchs_inbox_documents{@app,age="7d"})`, "up to a week"),
					q(`max(aktenfuchs_inbox_documents{@app,age="30d"})`, "up to a month"),
					q(`max(aktenfuchs_inbox_documents{@app,age="older"})`, "older")).whenEmpty("Inbox is empty"),
				lines("Size of the stored files", "bytes", "How fast the archive grows. The database, its backups and its replicas grow with it.",
					q(`max(aktenfuchs_blob_bytes{@app})`, "size")).whenEmpty("No metrics"),
			}},
			{title: "Recognition", panels: []*panel{
				stat("Right without help", "percentunit", "Share of the documents filed in the last 30 days whose title, date, sender and category nobody had to correct.",
					q(`max(aktenfuchs_recognized_documents{@app,result="kept"}) / (`+total("", "result", "aktenfuchs_recognized_documents", "@app")+` > 0)`, "")).size(6, 8).whenEmpty("Nothing filed yet"),
				table("What was corrected, by field", "Of the documents filed in the last 30 days. Changed: it was wrong. Added: nothing was found and a person entered it. Missing: empty to this day.",
					[][2]string{{"field", "Field"}},
					column{"Right", "percentunit", share("aktenfuchs_recognized_fields", "field", "kept"), nil},
					column{"Changed", "percentunit", share("aktenfuchs_recognized_fields", "field", "changed"), nil},
					column{"Added", "percentunit", share("aktenfuchs_recognized_fields", "field", "added"), nil},
					column{"Missing", "percentunit", share("aktenfuchs_recognized_fields", "field", "missing"), nil},
				).size(9, 8).whenEmpty("Nothing filed yet"),
				ranking("Documents with a problem", count, "What the app says about them. A password can be added in the settings, a bad scan has to be made again.",
					q(`sort_desc(`+known("problem", "aktenfuchs_documents_with_problem", "@app")+` > 0)`, "{{problem}}")).size(9, 8).whenEmpty("No document has a problem"),
			}},
			{title: "Search and chat", panels: []*panel{
				bars("Searches by result", count, "1d", "By people, without the palette that searches at every key. empty: nothing was found. Many of them: people look for something that is not there or not recognized. degraded: by words only, see the dashboard about performance.",
					q(grown("result", "aktenfuchs_searches_total", `@app,kind="page"`, "$__interval"), "{{result}}")).whenEmpty("No searches"),
				bars("Questions to Fips", count, "1d", "Messages in the chat. Each one costs a little: see the dashboard about Fips.",
					q(`sum(increase(aktenfuchs_chat_messages_total{@app}[$__interval]))`, "questions")).whenEmpty("No questions"),
			}},
			{title: "Sharing, deadlines, exports", panels: []*panel{
				stat("Shares in force", count, "By what is shared. None at all: everybody works alone, or sharing is hard to find.",
					q(known("subject", "aktenfuchs_shares", "@app"), "{{subject}}")).size(8, 4).whenEmpty("Nothing is shared"),
				stat("Deadlines", count, "Overdue ones are not marked as done. If their number only grows, people do not look at them.",
					q(total("state", "kind", "aktenfuchs_deadlines", "@app"), "{{state}}")).size(8, 4).whenEmpty("No deadline"),
				stat("Handovers", count, "Documents that were offered to somebody else. Open ones wait for an answer.",
					q(known("state", "aktenfuchs_handovers", "@app"), "{{state}}")).size(8, 4).whenEmpty("No handover"),
			}},
		},
	}
}

// share is what part of all values a result has, by a label.
func share(metric, by, result string) string {
	return known(by, metric, `@app,result="`+result+`"`) + ` / (` + total(by, "result", metric, "@app") + ` > 0)`
}
