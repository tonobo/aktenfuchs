// Package docs holds the guides that the pages link to.
package docs

import _ "embed"

// Mailboxes says how to register this instance at Google and Microsoft.
//
//go:embed mailboxes.md
var Mailboxes string

// ScanToMail says how to switch on receiving mail, and how to set up a printer.
//
//go:embed scan-to-mail.md
var ScanToMail string

// ExampleURL stands for the address of the instance in the guides.
const ExampleURL = "https://akten.example.org"
