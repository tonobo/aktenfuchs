package db_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func TestTxNeedsActor(t *testing.T) {
	t.Parallel()
	d := dbtest.New(t)
	err := d.Tx(t.Context(), func(context.Context, pgx.Tx) error { t.Error("fn ran"); return nil })
	if !errors.Is(err, db.ErrNoActor) {
		t.Fatalf("err = %v", err)
	}
}

func TestParametersRoundTrip(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	err := e.DB.Tx(e.As(anna.ID), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local timezone = 'Europe/Berlin'`); err != nil {
			return err
		}
		ids := []model.ID{model.NewID(), model.NewID()}
		var (
			one, null model.ID
			many      []model.ID
			ptr       *model.ID
			isNull    bool
		)
		if err := tx.QueryRow(ctx, `select $1::uuid, $2::uuid[], $3::uuid is null, null::uuid, null::uuid`, ids[0], ids, model.ID("")).
			Scan(&one, &many, &isNull, &null, &ptr); err != nil {
			return err
		}
		if one != ids[0] || len(many) != 2 || many[1] != ids[1] || !isNull || null != "" || ptr != nil {
			t.Errorf("ids: %v %v %v %q %v", one, many, isNull, null, ptr)
		}

		var (
			obj  map[string]any
			raw  json.RawMessage
			when time.Time
			dist float64
			kind model.TenantKind
			num  string
		)
		vec := make([]float32, 1024)
		vec[0] = 1
		now := time.Now().UTC().Truncate(time.Microsecond)
		if err := tx.QueryRow(ctx, `select $1::jsonb, $1::jsonb, $2::timestamptz, $3::vector(1024) <=> $3::vector(1024), $4::text, $5::numeric::text`,
			db.JSON(map[string]any{"a": []int{1}}), now.In(time.FixedZone("", 3600)), db.Vector(vec), model.TenantVirtual, "89.90").
			Scan(&obj, &raw, &when, &dist, &kind, &num); err != nil {
			return err
		}
		if len(obj) != 1 || string(raw) != `{"a": [1]}` || when != now || dist != 0 || kind != model.TenantVirtual || num != "89.90" {
			t.Errorf("values: %v %s %v %v %v %v", obj, raw, when, dist, kind, num)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMigrateTwiceChangesNothing(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	applied, err := db.Migrate(t.Context(), e.MigrateDSN, dbtest.Migrations())
	if err != nil || len(applied) != 0 {
		t.Fatalf("applied %v, err %v", applied, err)
	}
}

func TestActorIgnoresPendingMemberships(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	parents := e.Tenant("virtual", "Eltern")
	e.Member(parents, anna.ID, "admin", "pending")
	a, err := e.DB.Actor(t.Context(), anna.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !a.CanAdmin(anna.Tenant) || a.CanRead(parents) {
		t.Fatalf("actor = %+v", a)
	}
}

// Shortly after midnight in Berlin it is still yesterday in UTC, in summer for
// two hours and in winter for one.
func TestDaysAroundMidnight(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	for _, at := range []string{"2026-02-28T22:59:59Z", "2026-02-28T23:00:00Z", "2026-07-31T21:59:59Z", "2026-07-31T22:00:00Z"} {
		e.Exec(`insert into documents (tenant_id, title, status, added_at) values ($1, $2, 'filed', $2::text::timestamptz)`, anna.Tenant, at)
	}
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	for zone, loc := range map[string]*time.Location{"Europe/Berlin": berlin, "UTC": time.UTC} {
		d := e.DB.InZone(zone)
		got := query[string](t, d, e.As(anna.ID), `select string_agg(title || ' ' || added_at::date, ',' order by added_at) from documents`)
		var want []string
		for _, at := range []string{"2026-02-28T22:59:59Z", "2026-02-28T23:00:00Z", "2026-07-31T21:59:59Z", "2026-07-31T22:00:00Z"} {
			x, _ := time.Parse(time.RFC3339, at)
			want = append(want, at+" "+string(model.DateOf(x.In(loc))))
		}
		if got != strings.Join(want, ",") {
			t.Errorf("%s: SQL says %s, Go says %s", zone, got, strings.Join(want, ","))
		}
		var args db.Args
		where := db.DocumentWhere(model.DocumentFilter{From: "2026-03-01", To: "2026-03-31"}, &args)
		n := query[int](t, d, e.As(anna.ID), `select count(*) from documents d where `+where, args...)
		if want := map[string]int{"Europe/Berlin": 1}[zone]; n != want {
			t.Errorf("%s: %d documents of March, want %d", zone, n, want)
		}
	}
	// Nothing stays behind on the connection.
	if got := query[string](t, e.DB, e.As(anna.ID), `select current_setting('TimeZone')`); got != db.LocalZone() {
		t.Errorf("time zone %s, want %s", got, db.LocalZone())
	}
	if err := e.DB.InZone("Asia/Tokyo").System(t.Context(), db.Jobs, func(ctx context.Context, tx pgx.Tx) error {
		var zone string
		err := tx.QueryRow(ctx, `select current_setting('TimeZone')`).Scan(&zone)
		if zone != "Asia/Tokyo" {
			t.Errorf("system transactions use %s", zone)
		}
		return err
	}); err != nil {
		t.Error(err)
	}
}
