package ingest_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
)

// Documents that wait at the same time share a request. One that may not go out
// any more keeps back only itself.
func TestVectorsOfManyInOneRequest(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	ids := []model.ID{}
	for i := range 6 {
		ids = append(ids, e.add(anna, fmt.Sprintf("Rechnung %d.pdf", i), textPDF(fmt.Sprintf("Rechnung Nummer %d ueber 12 EUR", i))).ID)
	}
	other := e.add(ben, "Brief.pdf", textPDF("Brief an Ben")).ID
	again := func(first func()) []fakeai.Request {
		t.Helper()
		e.fake.Reset()
		var once sync.Once
		e.fake.OnRequest(func(r fakeai.Request) {
			if strings.Contains(r.Path, "embeddings") {
				once.Do(first)
			}
		})
		e.Exec(`update chunks set embedding = null`)
		e.Exec(`insert into jobs (kind, tenant_id, document_id, payload) select 'embed', tenant_id, id, '{}' from documents where id = any ($1::uuid[])`, append(ids, other))
		e.WaitForJobs()
		if n := e.count(`select count(*) from jobs where kind = 'embed' and (state <> 'done' or last_error is not null)`); n != 0 {
			t.Errorf("%d jobs failed", n)
		}
		return e.fake.Requests("embeddings")
	}
	if n := len(again(func() {})); n != 2 { // one for each archive
		t.Errorf("%d requests", n)
	}
	if n := e.count(`select count(*) from chunks where embedding is null`); n != 0 {
		t.Errorf("%d passages without a vector", n)
	}
	// Closed while it is on its way.
	again(func() { e.policy(ids[3], model.AINone) })
	if n := e.count(`select count(*) from chunks where (embedding is null) <> (document_id = $1)`, ids[3]); n != 0 {
		t.Errorf("%d passages are wrong", n)
	}
}
