package backup

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/s3/s3test"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/export"
)

func TestAPI(t *testing.T) {
	t.Parallel()
	w := newWorldWith(t, true).small()
	w.Exec(`update users set is_admin = true where id = $1`, w.ben.ID)
	admin := w.As(w.ben)

	// Nobody else gets in anywhere.
	for _, r := range [][2]string{{"GET", "/admin/backup"}, {"GET", "/admin/backup/restored"}, {"POST", "/admin/backup/keys"}, {"POST", "/admin/backup/resume"}, {"POST", "/admin/backup/targets"}} {
		if status, _ := w.As(w.anna).JSON(r[0], r[1], map[string]any{}, nil); status != http.StatusForbidden {
			t.Errorf("%v as a normal user: %d", r, status)
		}
	}
	var st status
	if code, _ := admin.JSON("GET", "/admin/backup", nil, &st); code != 200 || st.Ready || st.Targets == nil || st.Keys == nil {
		t.Fatalf("%d %+v", code, st)
	}
	if code, _ := admin.JSON("POST", "/admin/backup/keys", map[string]any{"names": []string{"Nur einer"}}, nil); code != 422 {
		t.Errorf("one key: %d", code)
	}
	res := admin.Request("POST", "/admin/backup/keys", strings.NewReader(`{"names": ["Tresor", "Mama"]}`), http.Header{"Content-Type": {"application/json"}})
	var made struct{ Keys []NewKey }
	w.must(json.NewDecoder(res.Body).Decode(&made))
	_ = res.Body.Close()
	if res.StatusCode != 201 || res.Header.Get("Cache-Control") != "no-store" || len(made.Keys) != 2 {
		t.Fatalf("%d, %q, %d keys", res.StatusCode, res.Header.Get("Cache-Control"), len(made.Keys))
	}
	for i, k := range made.Keys {
		if code, _ := admin.JSON("POST", "/admin/backup/keys/"+k.ID+"/confirm", map[string]string{"key": made.Keys[1-i].Text}, nil); code != 422 {
			t.Errorf("confirmed with another key: %d", code)
		}
		if code, _ := admin.JSON("POST", "/admin/backup/keys/"+k.ID+"/confirm", map[string]string{"key": k.Text}, nil); code != 204 {
			t.Errorf("confirm: %d", code)
		}
	}
	// Whoever takes over an admin cannot replace the keys without knowing one.
	mine := make([]string, 2)
	for i := range mine {
		p, err := keys.NewRecovery().Public()
		w.must(err)
		mine[i] = p.Text()
	}
	for _, body := range []map[string]any{{}, {"fromNowOn": true}, {"existingKey": keys.NewRecovery().Text()}} {
		body["names"], body["publicKeys"] = []string{"a", "b"}, mine
		if code, _ := admin.JSON("POST", "/admin/backup/keys", body, nil); code < 400 || code >= 500 || dbtest.Get[int](w.Env, `select count(*) from backup_recovery_keys`) != 2 {
			t.Errorf("keys were added without an existing one: %d", code)
		}
	}
	place := map[string]any{"endpoint": w.store.URL, "region": s3test.Region, "bucket": s3test.Bucket}
	target := map[string]any{"name": "S3", "place": place, "accessKeyId": s3test.AccessKey, "secretAccessKey": s3test.Secret, "cleanupDays": 40}
	place["private"] = true
	if code, _ := admin.JSON("POST", "/admin/backup/targets", target, nil); code != 422 {
		t.Errorf("private: %d", code)
	}
	delete(place, "private")
	target["lockDays"] = 7
	if code, _ := admin.JSON("POST", "/admin/backup/targets", target, nil); code != 422 {
		t.Errorf("a short lock: %d", code)
	}
	delete(target, "lockDays")
	var v targetView
	if code, e := admin.JSON("POST", "/admin/backup/targets", target, &v); code != 201 || !v.Protected || v.LockDays != 90 || v.KeepMonthly != 12 {
		t.Fatalf("%d %s %+v", code, e, v)
	}
	if !strings.Contains(w.store.Configured("lifecycle"), "<NoncurrentDays>40</NoncurrentDays>") {
		t.Errorf("the bucket was not set up: %s", w.store.Configured("lifecycle"))
	}
	base := "/admin/backup/targets/" + string(v.ID)
	if code, _ := admin.JSON("POST", base+"/run", nil, nil); code != 202 {
		t.Errorf("run: %d", code)
	}
	w.later(1e9)
	w.must(w.s.tick(t.Context()))
	w.Exec(`update backup_targets set last_error = null`)
	var list struct{ Items []snapshotView }
	if code, _ := admin.JSON("GET", base+"/snapshots", nil, &list); code != 200 || len(list.Items) != 1 || list.Items[0].Documents != 6 || list.Items[0].LockedTo == nil {
		t.Fatalf("%d %+v", code, list)
	}
	w.target = Target{ID: v.ID, Place: v.Place}
	proof := contents(t, w.newest(made.Keys[0].Text)).Proof
	for code, want := range map[string]int{proof: 204, "AAAA-BBBB": 422} {
		if got, _ := admin.JSON("POST", "/admin/backup/proof", map[string]string{"code": code}, nil); got != want {
			t.Errorf("proof: %d instead of %d", got, want)
		}
	}
	for _, c := range []struct {
		change map[string]any
		want   int
	}{{map[string]any{"lockDays": 100, "yearLockDays": 3650}, 204}, {map[string]any{"yearLockDays": nil}, 204}, {map[string]any{"lockDays": 1}, 422},
		{map[string]any{"accessKeyId": "x", "secretAccessKey": "y"}, 422}, {map[string]any{"accessKeyId": "x"}, 422}, {map[string]any{"place": place}, 400}} {
		if code, _ := admin.JSON("PATCH", base, c.change, nil); code != c.want {
			t.Errorf("%v: %d instead of %d", c.change, code, c.want)
		}
	}
	if code, _ := admin.JSON("POST", base+"/test", nil, nil); code != 200 {
		t.Errorf("test: %d", code)
	}

	// The sheet takes only an access key that cannot write.
	if code, _ := admin.JSON("POST", base+"/sheet", map[string]string{"accessKeyId": s3test.AccessKey, "secretAccessKey": s3test.Secret}, nil); code != 422 {
		t.Errorf("a sheet with the key of the server: %d", code)
	}
	var sheet struct{ Place string }
	if code, e := admin.JSON("POST", base+"/sheet", map[string]string{"accessKeyId": s3test.ReadKey, "secretAccessKey": s3test.ReadSecret}, &sheet); code != 200 {
		t.Errorf("sheet: %d %s", code, e)
	}
	res = admin.Request("POST", base+"/sheet", strings.NewReader(`{"accessKeyId": "`+s3test.ReadKey+`", "secretAccessKey": "`+s3test.ReadSecret+`"}`), http.Header{"Content-Type": {"application/json"}})
	_ = res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("a sheet that may be cached: %d %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
	if p, err := keys.ParsePlace(sheet.Place); err != nil || p.Prefix != v.Place.Prefix || p.SecretAccessKey != s3test.ReadSecret {
		t.Errorf("%v %+v", err, p)
	}

	// What an admin sees has no secrets and nothing of others.
	res = admin.Request("GET", "/admin/backup", nil, nil)
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	w.must(err)
	for _, hidden := range []string{s3test.Secret, made.Keys[0].Text, "Stromrechnung", "Beleg", "Anna", "Söhne", "scan.pdf"} {
		if strings.Contains(string(body), hidden) {
			t.Errorf("the status shows %q", hidden)
		}
	}
	w.must(json.Unmarshal(body, &st))
	if got := st.Targets[0]; got.Snapshots != 1 || got.Bytes == 0 || got.ProvedAt == nil || got.LockDays != 100 || got.YearLockDays != nil || !st.Ready {
		t.Errorf("%+v", got)
	}
	if code, _ := admin.JSON("DELETE", "/admin/backup/keys/"+made.Keys[0].ID, nil, nil); code != 409 {
		t.Errorf("the last but one key: %d", code)
	}
	stored := len(w.store.All())
	if code, _ := admin.JSON("DELETE", base, nil, nil); code != 204 || dbtest.Get[int](w.Env, `select count(*) from backup_objects`) != 0 || len(w.store.All()) != stored {
		t.Errorf("delete a target: %d", code)
	}
}

// The module is part of the application, and nothing happens without a setup.
func TestWithoutSetup(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{export.Register, Register}})
	if _, ok := s.App.Commands()["backup"]; !ok {
		t.Error("no command")
	}
	service := newService(s.App)
	if err := service.tick(t.Context()); err != nil {
		t.Error(err)
	}
}

// The setup of the web app: the target first, then the keys. Whoever leaves the
// page before the keys are kept starts over with new ones, but nobody can do that
// once the keys are in use.
func TestSetupInTheWebApp(t *testing.T) {
	t.Parallel()
	w := newWorldWith(t, true).small()
	w.Exec(`update users set is_admin = true where id = $1`, w.ben.ID)
	admin := w.As(w.ben)
	call := func(method, path string, in, out any, want int) {
		t.Helper()
		if code, e := admin.JSON(method, "/admin/backup"+path, in, out); code != want {
			t.Fatalf("%s %s: %d %s instead of %d", method, path, code, e, want)
		}
	}
	names := map[string]any{"names": []string{"Tresor", "Mama"}}
	type made struct{ Keys []NewKey }

	place := map[string]any{"endpoint": w.store.URL, "region": s3test.Region, "bucket": s3test.Bucket}
	target := map[string]any{"name": "S3", "place": place, "accessKeyId": s3test.AccessKey, "secretAccessKey": s3test.Secret}
	var v targetView
	call("POST", "/targets", target, &v, 201)
	if v.Settings == nil || v.Settings.CleanupDays == nil || *v.Settings.CleanupDays != 0 || !*v.Settings.ObjectLock || v.Requested {
		t.Fatalf("%+v", v.Settings)
	}
	base := "/targets/" + string(v.ID)
	call("PATCH", base, map[string]any{"cleanupDays": 7}, nil, 422)
	call("PATCH", base, map[string]any{"cleanupDays": 30}, nil, 204)
	if !strings.Contains(w.store.Configured("lifecycle"), "<NoncurrentDays>30</NoncurrentDays>") {
		t.Error("the rule was not set")
	}

	var lost, kept made
	call("POST", "/keys", names, &lost, 201)
	call("POST", "/keys/"+lost.Keys[0].ID+"/confirm", map[string]string{"key": lost.Keys[0].Text}, nil, 204)
	// The page was left: the second key is nowhere.
	call("POST", "/keys", names, nil, 422)
	call("DELETE", "/keys/"+lost.Keys[1].ID, nil, nil, 409)
	w.later(1e9)
	if err := w.s.tick(t.Context()); err == nil {
		t.Error("a backup without two confirmed keys")
	}
	if status, _ := w.As(w.anna).JSON("DELETE", "/admin/backup/keys", nil, nil); status != http.StatusForbidden {
		t.Errorf("a normal user: %d", status)
	}
	call("DELETE", "/keys", nil, nil, 204)
	if n := dbtest.Get[int](w.Env, `select (select count(*) from backup_recovery_keys) + (select count(*) from backup_pairs) + (select count(*) from backup_slots)`); n != 0 {
		t.Errorf("%d rows are left", n)
	}
	call("POST", "/keys", names, &kept, 201)
	call("POST", "/keys/"+lost.Keys[0].ID+"/confirm", map[string]string{"key": lost.Keys[0].Text}, nil, 404)
	for _, k := range kept.Keys {
		call("POST", "/keys/"+k.ID+"/confirm", map[string]string{"key": k.Text}, nil, 204)
	}
	call("DELETE", "/keys", nil, nil, 409)

	// A store that is away changes nothing.
	w.store.Fail(func(*http.Request) int { return http.StatusServiceUnavailable })
	call("POST", base+"/test", nil, nil, 422)
	w.store.Fail(nil)
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_targets where (test ->> 'holds')::boolean`); n != 1 {
		t.Error("the last result is gone")
	}

	// The attempt without keys must not hold up the first snapshot.
	w.later(1e9)
	call("POST", base+"/run", nil, nil, 202)
	var st status
	call("GET", "", nil, &st, 200)
	if !st.Ready || !st.Targets[0].Requested || *st.Targets[0].Settings.CleanupDays != 30 {
		t.Errorf("%+v", st)
	}
	w.later(1e9)
	w.must(w.s.tick(t.Context()))
	st = status{} // null leaves what was there
	call("GET", "", nil, &st, 200)
	if got := st.Targets[0]; got.Snapshots != 1 || got.LastError != nil || got.Requested || st.Notice != "" {
		t.Errorf("%+v", st)
	}
	call("DELETE", "/keys", nil, nil, 409)
}

// The web app has a text of its own for each reason.
func TestReasonsOfATarget(t *testing.T) {
	t.Parallel()
	w := newWorldWith(t, true).small()
	w.Exec(`update users set is_admin = true where id = $1`, w.ben.ID)
	const foreign = `<LifecycleConfiguration><Rule><ID>x</ID><Status>Enabled</Status></Rule></LifecycleConfiguration>`
	for name, c := range map[string]struct {
		change        func(in map[string]any, place map[string]any)
		field, reason string
	}{
		"secret": {func(in, _ map[string]any) { in["secretAccessKey"] = "wrong" }, "accessKeyId", "wrong_access"},
		"reads": {func(in, _ map[string]any) {
			in["accessKeyId"], in["secretAccessKey"] = s3test.ReadKey, s3test.ReadSecret
		}, "accessKeyId", "denied"},
		"bucket":  {func(_, place map[string]any) { place["bucket"] = "another" }, "place", "no_bucket"},
		"rules":   {func(in, _ map[string]any) { in["cleanupDays"] = 30 }, "cleanupDays", "foreign_rules"},
		"nowhere": {func(_, place map[string]any) { place["endpoint"] = "http://127.0.0.1:1" }, "place", "unreachable"},
	} {
		if name == "rules" {
			w.store.Configure("lifecycle", []byte(foreign))
		}
		place := map[string]any{"endpoint": w.store.URL, "region": s3test.Region, "bucket": s3test.Bucket}
		in := map[string]any{"name": "S3", "place": place, "accessKeyId": s3test.AccessKey, "secretAccessKey": s3test.Secret}
		c.change(in, place)
		b, err := json.Marshal(in)
		w.must(err)
		res := w.As(w.ben).Request("POST", "/admin/backup/targets", strings.NewReader(string(b)), http.Header{"Content-Type": {"application/json"}})
		raw, err := io.ReadAll(res.Body)
		w.must(err)
		_ = res.Body.Close()
		var e struct {
			Error struct{ Fields map[string]string }
		}
		w.must(json.Unmarshal(raw, &e))
		if res.StatusCode != 422 || e.Error.Fields[c.field] != c.reason {
			t.Errorf("%s: %d %s", name, res.StatusCode, raw)
		}
		if strings.Contains(string(raw), s3test.Secret) || strings.Contains(string(raw), s3test.ReadSecret) {
			t.Errorf("%s: the answer has the access key", name)
		}
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_targets`); n != 0 {
		t.Errorf("%d targets were stored", n)
	}
}
