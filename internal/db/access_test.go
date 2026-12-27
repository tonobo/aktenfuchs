package db_test

import (
	"strings"
	"testing"

	"aktenfuchs/internal/dbtest"
)

// Who has two logins of one issuer since before keeps both, and nobody gets a
// second one from now on.
func TestOneLoginOfAnIssuer(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	c, migrate := before(t, e, "0029")
	add := func(issuer, subject, name string) error {
		_, err := c.Exec(t.Context(), `insert into user_identities (issuer, subject, user_id) select $1, $2, id from users where name = $3`, issuer, subject, name)
		return err
	}
	if _, err := c.Exec(t.Context(), `insert into users (name, email, ai_allowed) values ('Anna', 'anna@example.org', true), ('Ben', 'ben@example.org', true)`); err != nil {
		t.Fatal(err)
	}
	for _, x := range [][3]string{{"a", "1", "Anna"}, {"a", "2", "Anna"}, {"a", "3", "Anna"}, {"b", "1", "Anna"}, {"a", "4", "Ben"}} {
		if err := add(x[0], x[1], x[2]); err != nil {
			t.Fatal(err)
		}
	}
	migrate()
	if got := strings.Join(column(t, c, `select issuer || subject || case when further then ' further' else '' end from user_identities order by issuer, subject`), ", "); got != "a1, a2 further, a3 further, a4, b1" {
		t.Errorf("logins: %s", got)
	}
	if err := add("a", "9", "Ben"); err == nil {
		t.Error("a second login")
	}
	if err := add("c", "9", "Ben"); err != nil {
		t.Errorf("another issuer: %v", err)
	}
}
