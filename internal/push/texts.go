package push

import "aktenfuchs/internal/model"

// textIntegration is queued by app_check_hooks in the database.
const textIntegration = "integration_off"

// textAccount is queued by app_user_access in the database, for the admins.
const textAccount = "account_waiting"

type text struct{ title, body string }

// texts say what happened, but not to which document: they show on locked
// screens. Deadlines have one text per kind.
var texts = map[string]map[string]text{
	"de": {
		model.NotifyInbox:                            {"Neue Post im Eingang", "Schau kurz drüber und leg sie ab."},
		model.NotifyShared:                           {"Mit dir geteilt", "Jemand hat etwas mit dir geteilt."},
		model.NotifyInvitation:                       {"Einladung", "Du wurdest eingeladen, Dokumente gemeinsam zu nutzen."},
		model.NotifyHandover:                         {"Übergabe", "Jemand möchte dir ein Dokument übergeben."},
		model.NotifyRemoved:                          {"Kein Zugang mehr", "Jemand hat dich aus einem Archiv oder einer Gruppe entfernt."},
		textAccount:                                  {"Jemand möchte mitmachen", "Ein neues Konto wartet darauf, dass du es freischaltest."},
		textIntegration:                              {"Verknüpfung ausgeschaltet", "Wer sie eingerichtet hat, verwaltet hier nicht mehr."},
		model.NotifyFailed:                           {"Das hat nicht geklappt", "Ein Dokument konnte nicht gelesen werden."},
		model.NotifySignIn:                           {"Melde dich bald neu an", "Sonst pausiert ein Teil von aktenfuchs, bis du es tust."},
		"deadline." + string(model.DeadlineDue):      {"Rechnung bald fällig", "Denk an eine Rechnung, die bezahlt werden will."},
		"deadline." + string(model.DeadlineCancelBy): {"Kündigungsfrist", "Bei einem Vertrag endet bald die Kündigungsfrist."},
		"deadline." + string(model.DeadlineWarranty): {"Garantie endet", "Eine Garantie läuft bald ab."},
		"deadline." + string(model.DeadlineReminder): {"Erinnerung", "Du wolltest an ein Dokument erinnert werden."},
	},
	"en": {
		model.NotifyInbox:                            {"New in your inbox", "Take a quick look and file it."},
		model.NotifyShared:                           {"Shared with you", "Somebody has shared something with you."},
		model.NotifyInvitation:                       {"Invitation", "You are invited to use documents together."},
		model.NotifyHandover:                         {"Handover", "Somebody wants to hand a document over to you."},
		model.NotifyRemoved:                          {"No access any more", "Somebody has removed you from an archive or a group."},
		textAccount:                                  {"Somebody wants to join", "A new account waits for you to let it in."},
		textIntegration:                              {"Connection switched off", "The person who set it up no longer manages this."},
		model.NotifyFailed:                           {"That did not work", "A document could not be read."},
		model.NotifySignIn:                           {"Please sign in again soon", "Otherwise a part of aktenfuchs pauses until you do."},
		"deadline." + string(model.DeadlineDue):      {"Bill due soon", "Remember a bill that wants to be paid."},
		"deadline." + string(model.DeadlineCancelBy): {"Notice period", "The notice period of a contract ends soon."},
		"deadline." + string(model.DeadlineWarranty): {"Warranty ends", "A warranty runs out soon."},
		"deadline." + string(model.DeadlineReminder): {"Reminder", "You wanted to be reminded of a document."},
	},
}

// pages are where a notification leads if it does not say so itself.
var pages = map[string]string{
	model.NotifyInbox:      "/inbox",
	model.NotifyFailed:     "/inbox",
	model.NotifySignIn:     "/inbox",
	model.NotifyShared:     "/archive?shared=with_me",
	model.NotifyInvitation: "/settings/people",
	model.NotifyHandover:   "/settings/people",
	model.NotifyRemoved:    "/settings/people",
	model.NotifyDeadline:   "/deadlines",
}

func textFor(locale, key string) (text, bool) {
	l, ok := texts[locale]
	if !ok {
		l = texts["en"]
	}
	t, ok := l[key]
	return t, ok
}
