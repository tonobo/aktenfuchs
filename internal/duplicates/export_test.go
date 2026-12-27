package duplicates

// For the tests outside of the package, which run the whole application.

func Bill(sender uint64, month int) []string {
	return newSender(random(sender), int(sender)).bill(month, 0)
}

func Contract(seed uint64, pages int) []string { return contract(random(seed), int(seed), pages) }

func Scanned(texts []string) []string {
	return swap(texts, "Rechnung ", "Rechnnng ", "Kundennummer", "Kundennurnmer")
}

func Swap(texts []string, pairs ...string) []string { return swap(texts, pairs...) }

var Look = look

const PrintVersion = printVersion
