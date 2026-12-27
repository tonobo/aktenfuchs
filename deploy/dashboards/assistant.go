package main

const (
	noAI     = "No AI request in this time. Is a provider configured?"
	noAIStat = "No AI request"
)

// daysLeft of this month, in UTC.
const daysLeft = `scalar(days_in_month(vector(time())) - day_of_month(vector(time())) + 1 - hour(vector(time())) / 24)`

func spent(selector, window string) string {
	return total("currency", "feature, provider, model", "aktenfuchs_ai_usage_cost", `@app,window="`+window+`"`+selector)
}

// money shows one amount for each currency, because they cannot be added.
func money(title, about, expr string) *panel {
	p := stat(title, "none", about, q(expr, "{{currency}}")).decimals(2).whenEmpty(noAIStat)
	return p.option("textMode", "value_and_name")
}

func assistant() dashboard {
	const window = `@app,window="$window"`
	daily := func(currency string) *panel {
		return bars("Cost per day in "+currency+", by purpose", "currency"+currency, "1d", "Each bar shows the 24 hours before it. chat is Fips, extract and embed are for new documents. A day far above the others is usually an import. Without one, look at the users below and at failed jobs.",
			q(total("feature", "provider, model", "aktenfuchs_ai_usage_cost", `@app,window="1d",currency="`+currency+`"`), "{{feature}}")).whenEmpty("No cost in " + currency)
	}
	cost := func(by, over, currency string) string {
		return total(by, over, "aktenfuchs_ai_usage_cost", window+`,currency="`+currency+`"`)
	}
	person := func(currency, feature string) string {
		return total("user", "feature", "aktenfuchs_user_ai_cost", window+`,currency="`+currency+`"`+feature)
	}
	tokens := func(direction string) string {
		return known("feature, provider, model", "aktenfuchs_ai_usage_tokens", window+`,direction="`+direction+`"`)
	}
	return dashboard{
		file: "fips", uid: "aktenfuchs-fips", title: "aktenfuchs / Fips and AI", from: "now-30d", refresh: "5m", window: true,
		about: "What the AI costs, for what and for whom, and whether Fips answers. aktenfuchs estimates the cost without VAT: the bill of the provider counts.",
		rows: []row{
			{title: "Cost", panels: []*panel{
				money("Fips this month", "Questions in the chat since the first of the month, estimated.", spent(`,feature="chat"`, "month")).size(5, 4),
				money("All AI this month", "Since the first of the month, estimated. Compare it with the limit of your key: at the limit the provider refuses requests.", spent("", "month")).size(5, 4),
				money("Forecast, this month", "This month so far and, for the days that are left, as much as in the last 7 days. After a large import it is too high for a week.",
					spent("", "month")+` + on (currency) `+spent("", "7d")+` / 7 * `+daysLeft).size(5, 4),
				money("Last 24 hours", "All AI, estimated. Far more than usual without an import: look at the users below.", spent("", "1d")).size(5, 4),
				stat("Without a price", count, "Answers in the time range of a model whose price aktenfuchs does not know. Their cost counts as 0, so the numbers here are too low.",
					q(countOrZero(grown("", "aktenfuchs_ai_unpriced_requests_total", "@app", "$__range")), "")).whenEmpty("No metrics").size(4, 4).decimals(0).marks(neutral, step{1, warning}),
				daily("EUR"),
				daily("USD"),
				table("Cost by purpose and model", "In the chosen time. Cached tokens are a part of those that go in, and cheaper.",
					[][2]string{{"feature", "Purpose"}, {"provider", "Provider"}, {"model", "Model"}},
					column{"EUR", "currencyEUR", cost("feature, provider, model", "", "EUR"), nil},
					column{"USD", "currencyUSD", cost("feature, provider, model", "", "USD"), nil},
					column{"Answers", count, known("feature, provider, model", "aktenfuchs_ai_usage_requests", window), nil},
					column{"Tokens in", "short", tokens("in"), nil},
					column{"Cached", "short", tokens("cached"), nil},
					column{"Tokens out", "short", tokens("out"), nil},
				).size(24, 8).whenEmpty(noAI),
				table("Top users by id", "In the chosen time: who asked and, for new documents, whose they are. other: everybody else. none: groups, businesses and deleted people. An admin finds the name for an id in the settings.",
					[][2]string{{"user", "User"}},
					column{"EUR", "currencyEUR", person("EUR", ""), nil},
					column{"of it Fips", "currencyEUR", person("EUR", `,feature="chat"`), nil},
					column{"USD", "currencyUSD", person("USD", ""), nil},
					column{"Questions", count, known("user", "aktenfuchs_user_actions", window+`,action="question"`), nil},
					column{"Tokens in", "short", known("user", "aktenfuchs_user_ai_tokens", window+`,direction="in"`), nil},
					column{"Tokens out", "short", known("user", "aktenfuchs_user_ai_tokens", window+`,direction="out"`), nil},
				).size(24, 9).whenEmpty("No use by people, or METRICS_USERS is 0"),
			}},
			{title: "Does Fips answer well?", panels: []*panel{
				lines("From the question to the first words", "s", "Each point is the day before it, with all tools Fips uses. People look at nothing for that long: above 10 seconds is too much.",
					quantiles("aktenfuchs_chat_first_text_seconds", "@app", "1d")...).whenEmpty("No questions in this time"),
				lines("From the question to the end", "s", "Each point is the day before it. Long answers take long. If it rises without the first words, the model writes slowly.",
					quantiles("aktenfuchs_chat_answer_duration_seconds", "@app", "1d")...).whenEmpty("No questions in this time"),
				bars("Answers by result", count, "1d", "stopped: by the person, or they left. Many of them: the answers are slow or useless. error: see the failures of the provider below.",
					q(grown("result", "aktenfuchs_chat_answers_total", "@app", "$__interval"), "{{result}}")).whenEmpty("No questions in this time").size(8, 8),
				stat("Asked again", "percentunit", "Share of the answers in the time range for which the person asked for a new one. A rise after a change of the model says the new one is worse.",
					q(`(`+grown("", "aktenfuchs_chat_answers_total", `@app,again="true"`, "$__range")+` or vector(0)) / (`+grown("", "aktenfuchs_chat_answers_total", "@app", "$__range")+` > 0)`, "")).size(4, 8).whenEmpty("No questions"),
				table("Tools that Fips used in the time range", "error is a fault of ours, note means it could not be done as asked and Fips was told.",
					[][2]string{{"tool", "Tool"}},
					column{"Calls", count, grown("tool", "aktenfuchs_chat_tool_calls_total", "@app", "$__range") + ` > 0`, nil},
					column{"note", count, grown("tool", "aktenfuchs_chat_tool_calls_total", `@app,result="note"`, "$__range") + ` > 0`, nil},
					column{"error", count, grown("tool", "aktenfuchs_chat_tool_calls_total", `@app,result="error"`, "$__range") + ` > 0`, []step{{0, neutral}, {1, critical}}},
					column{"95 of 100", "s", quantile("0.95", "aktenfuchs_chat_tool_duration_seconds", "@app", "tool, le", "$__range"), nil},
				).size(12, 8).whenEmpty("No tool was used in this time"),
			}},
			{title: "Other programs (MCP)", panels: []*panel{
				bars("Calls by result", count, "1d", "Tools of aktenfuchs that other programs used. error is a fault of ours, note means it could not be done as asked. Many calls that nobody expects: look for a token or an app that nobody knows, and withdraw it.",
					q(grown("result", "aktenfuchs_mcp_calls_total", "@app", "$__interval"), "{{result}}")).whenEmpty("No call in this time"),
				table("Tools that other programs used in the time range", "What they do with the documents.",
					[][2]string{{"tool", "Tool"}},
					column{"Calls", count, grown("tool", "aktenfuchs_mcp_calls_total", "@app", "$__range") + ` > 0`, nil},
					column{"note", count, grown("tool", "aktenfuchs_mcp_calls_total", `@app,result="note"`, "$__range") + ` > 0`, nil},
					column{"error", count, grown("tool", "aktenfuchs_mcp_calls_total", `@app,result="error"`, "$__range") + ` > 0`, []step{{0, neutral}, {1, critical}}},
				).size(12, 8).whenEmpty("No call in this time"),
				stat("Access in force", count, "Connected apps (oauth) and tokens made by hand (token) that can use the tools now. Withdraw what nobody needs.",
					q(known("kind", "aktenfuchs_mcp_connections", "@app"), "{{kind}}")).size(6, 8).whenEmpty("No metrics"),
				bars("Apps that want to be connected", count, "1d", "reused: a code or token came a second time. Somebody may have stolen it, so look which app it was. Many new apps in a short time: somebody floods the registration.",
					q(grown("", "aktenfuchs_oauth_registrations_total", `@app,result="ok"`, "$__interval"), "new app"),
					q(grown("", "aktenfuchs_oauth_registrations_total", `@app,result!="ok"`, "$__interval"), "new app refused"),
					q(grown("", "aktenfuchs_oauth_authorizations_total", `@app,result="allowed"`, "$__interval"), "allowed by a person"),
					q(grown("", "aktenfuchs_oauth_tokens_total", `@app,result="reused"`, "$__interval"), "reused")).size(18, 8).whenEmpty("No app has asked"),
			}},
			{title: "Do the providers answer?", panels: []*panel{
				bars("Requests by result", count, "1h", "Every try counts. rate_limited: the provider asked to wait. Both kinds of failure are tried again.",
					q(grown("result", "aktenfuchs_ai_requests_total", "@app", "$__interval"), "{{result}}")).whenEmpty(noAI),
				bars("Failed requests by reason", count, "1h", "key and budget: look at your account at the provider. outage, timeout and connection: look at its status page. refused and answer: a fault of aktenfuchs or the model. canceled: the person left.",
					q(grown("reason", "aktenfuchs_ai_request_failures_total", "@app", "$__interval"), "{{reason}}")).whenEmpty("No request has failed"),
				lines("Time of the answers by purpose, 95 of 100", "s", "Each point is the day before it. Only chat and search make people wait.",
					part95("aktenfuchs_ai_request_duration_seconds", "@app", "feature", "1d")).whenEmpty(noAI),
				lines("Time to the first token, 95 of 100", "s", "In the chat, by model. It shows how busy the provider is.",
					part95("aktenfuchs_ai_first_token_seconds", "@app", "model", "1d")).whenEmpty("No questions in this time"),
				lines("Wait for our own limit, 95 of 100", "s", "Time until a request may start under AI_REQUESTS_PER_MINUTE. If it is long and the provider allows more, raise the limit.",
					part95("aktenfuchs_ai_wait_seconds", "@app", "model", "1d")).whenEmpty(noAI),
				bars("Pages with recognized text", count, "1h", "tesseract runs here and costs nothing. Many of its pages although a provider is set up: the provider did not answer.",
					q(grown("provider", "aktenfuchs_ocr_pages_total", "@app", "$__interval"), "{{provider}}")).whenEmpty("No page in this time"),
			}},
		},
	}
}
