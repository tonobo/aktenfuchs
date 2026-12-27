package ingest

import "testing"

func TestStranger(t *testing.T) {
	t.Parallel()
	home := []string{"Maxi", "Max Beispiel", "Papa", "Steffi", "Jörg Muster", "Beispiel Anna", "René"}
	for name, want := range map[string]bool{
		"Karl Fremd": true, "Herrn Karl Fremd": true, "KARL FREMD": true, "Otto Beispiel": true, "Fremd, Karl": true, "Frau Dr. Erna Fremd": true,
		"Max Beispiel": false, "Max Anders": false, "Stefanie Beispiel": false, "Joerg Muster": false, "JÖRG MUSTER": false, "Rene Muster": false, "Anna Beispiel": false,
		"Anma Beispiel": false, "Beispiel, Anna": false, "Hans Max Beispiel": false,
		"Fam. Beispiel": false, "Frau Prof. Dr. med. Beispiel": false, "Herr Dipl.-Kfm. Beispiel": false, "Herrn Rechtsanwalt Beispiel": false, "Frau Fremd": false,
		"Versicherung Muster AG": false, "Finanzamt Musterstadt": false, "Muster Handels UG": false, "alle Mieterinnen und Mieter": false,
		"An die Bewohner Musterweg 1": false, "Eigentümergemeinschaft Musterweg 1": false, "": false,
	} {
		got := stranger(&answer{Addressee: &name}, home, "Brief an "+name+"\nGuten Tag")
		if (got != "") != want || want && got != name {
			t.Errorf("%q: %q", name, got)
		}
	}
	name := "Karl Fremd"
	if got := stranger(&answer{Addressee: &name}, home, "Brief"); got != "" {
		t.Error("not in the text:", got)
	}
	if got := stranger(&answer{Addressee: &name, Persons: []string{"Max Beispiel"}}, home, name); got != "" {
		t.Error("about somebody who is here:", got)
	}
	if got := stranger(&answer{Addressee: &name}, nil, name); got != "" {
		t.Error("a business:", got)
	}
}
