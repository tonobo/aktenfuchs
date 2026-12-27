package ingest

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"aktenfuchs/internal/model"
)

var (
	// nameForms are words around a name that say nothing about whose it is, as
	// nameWords returns them.
	nameForms = strings.Fields(`herr herrn frau fam familie eheleute ehepaar und an die den der das eltern von vom van zu zur zum
		dr prof dipl ing med dent jur rer nat phil kfm kffr mag ba ma msc bsc rechtsanwalt rechtsanwaeltin steuerberater steuerberaterin architekt architektin
		mr mrs ms miss sir family and the to of parents co att attn zh zhd haenden persoenlich vertraulich`)
	// noPerson are words of a name that is not one of a person.
	noPerson = strings.Fields(`gmbh ag ug kg ohg gbr mbh ev eg se ltd inc llc plc corp company verein stiftung verband gesellschaft handels handel shop laden
		versicherung versicherungen krankenkasse bank sparkasse finanzamt amt gericht amtsgericht landratsamt stadt gemeinde kreis behoerde rathaus
		praxis klinik krankenhaus schule kita kindergarten universitaet hochschule apotheke salon studio buchhaltung verwaltung hausverwaltung
		kanzlei service kundenservice abteilung team redaktion eigentuemergemeinschaft weg hausgemeinschaft erbengemeinschaft
		alle allen mieter mieterin mieterinnen mietern bewohner bewohnerinnen anwohner eigentuemer kunde kunden kundin kundinnen mitglied mitglieder
		haushalt haushalte nachbarn interessenten empfaenger inhaber inhaberin geschaeftsfuehrung sehr geehrte damen herren`)
)

// household returns everybody who has to do with the archive, or nothing for a
// business: whom it gets letters for is not known.
func household(ctx context.Context, tx pgx.Tx, tenant model.ID) (names []string, err error) {
	err = tx.QueryRow(ctx, `select case when kind = 'business' then '{}'::text[] else app_household_names(id) end from tenants where id = $1`, tenant).Scan(&names)
	return names, err
}

// stranger returns to which person a document is addressed if that is none of
// the household. In doubt it is empty: a false alarm is worse than none.
func stranger(a *answer, household []string, text string) string {
	if a == nil || a.Addressee == nil || len(a.Persons) > 0 || len(household) == 0 {
		return ""
	}
	name := oneLine(*a.Addressee, 100)
	words := nameWords(name)
	if len(words) < 2 || len(words) > 4 || strings.ContainsFunc(name, unicode.IsDigit) {
		return ""
	}
	there := nameWords(text)
	var known []string
	for _, n := range household {
		known = append(known, nameWords(n)...)
	}
	surname := words[len(words)-1]
	if i := strings.Index(name, ","); i > 0 { // Fremd, Karl
		surname = nameWords(name[:i] + " x")[0]
	}
	for _, w := range words {
		if slices.Contains(noPerson, w) || !slices.Contains(there, w) {
			return ""
		}
		if w != surname && slices.ContainsFunc(known, func(k string) bool { return alike(w, k) }) {
			return "" // the first name decides; relatives share the other one
		}
	}
	return name
}

// alike reports whether two names can be the same: Max and Maxi, Steffi and
// Stefanie, or with a letter that was read wrong.
func alike(a, b string) bool {
	if a == b {
		return true
	}
	same := 0
	for same < min(len(a), len(b)) && a[same] == b[same] {
		same++
	}
	if same >= 3 {
		return true
	}
	return min(len(a), len(b)) >= 4 && oneOff(a[same:], b[same:])
}

// oneOff reports whether one letter more, less or different makes a and b, whose
// first letters differ, the same.
func oneOff(a, b string) bool {
	switch {
	case len(a) == 0 || len(b) == 0:
		return len(a)+len(b) <= 1
	case len(a) == len(b):
		return a[1:] == b[1:]
	}
	return a[1:] == b || a == b[1:]
}

var umlauts = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss", "æ", "ae", "ø", "o", "ł", "l")

// nameWords returns the words of a name in lower case, without accents.
func nameWords(s string) []string {
	s = umlauts.Replace(strings.ToLower(norm.NFC.String(s)))
	s = strings.Map(func(r rune) rune {
		if unicode.IsMark(r) {
			return -1
		}
		return r
	}, norm.NFD.String(s))
	return slices.DeleteFunc(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }), func(w string) bool {
		return len(w) < 2 || slices.Contains(nameForms, w)
	})
}
