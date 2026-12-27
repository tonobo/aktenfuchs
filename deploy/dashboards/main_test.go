package main

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"
)

const committed = "../kubernetes/components/monitoring/dashboards/"

func TestFilesAreCurrent(t *testing.T) {
	entries, err := os.ReadDir(committed)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(all()) {
		t.Errorf("%d files for %d dashboards", len(entries), len(all()))
	}
	for _, d := range all() {
		want, err := d.render()
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(committed + d.file + ".json")
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s.json is old, run make dashboards (%v)", d.file, err)
		}
	}
}

func TestLinks(t *testing.T) {
	uids := map[string]bool{}
	for i, d := range all() {
		if i >= len(pages) || pages[i].uid != d.uid {
			t.Errorf("%s is not in pages, or in another order", d.uid)
		}
		if uids[d.uid] {
			t.Errorf("two dashboards with the uid %s", d.uid)
		}
		uids[d.uid] = true
	}
	for _, d := range all() {
		for _, r := range d.rows {
			for _, p := range r.panels {
				if p.link != "" && !uids[p.link] {
					t.Errorf("%s: %q links to the unknown dashboard %s", d.uid, p.title, p.link)
				}
			}
		}
	}
}

// Everybody who opens a panel should see what it is, in what unit, what to do
// about it, and why there is nothing in it.
func TestPanels(t *testing.T) {
	word := regexp.MustCompile(`\$\{?\w+`)
	known := func(d dashboard, name string) bool {
		switch strings.Trim(name, "${") {
		case "namespace", "job", "__interval", "__rate_interval", "__range", "1":
			return true
		case "cluster":
			return d.postgres
		case "window":
			return d.window
		}
		return false
	}
	for _, d := range all() {
		if d.about == "" || len(d.rows) == 0 {
			t.Errorf("%s has no description or no rows", d.uid)
		}
		for _, r := range d.rows {
			for _, p := range r.panels {
				fault := func(what string) { t.Errorf("%s: %q %s", d.uid, p.title, what) }
				if p.title == "" || p.unit == "" || len(p.about) < 20 || len(p.queries) == 0 {
					fault("needs a title, a unit, a description and a query")
				}
				if strings.ContainsAny(p.about, "\n") {
					fault("has a description with line breaks")
				}
				if p.w <= 5 && len(p.title) > 4*p.w+2 {
					fault("has a title that does not fit above it")
				}
				if p.empty == "" && p.kind != "state-timeline" {
					fault("does not say why it can be empty")
				}
				for _, q := range p.queries {
					for _, name := range word.FindAllString(selectors.Replace(q.expr), -1) {
						if !known(d, name) {
							fault("uses the unknown variable " + name)
						}
					}
					if strings.Contains(q.expr, "aktenfuchs_") && !strings.Contains(q.expr, "@app") {
						fault("does not select the job")
					}
				}
			}
		}
	}
}
