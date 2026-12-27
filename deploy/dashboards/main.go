// Command dashboards writes the Grafana dashboards of the Kubernetes component
// monitoring. The files it writes are committed, so nobody needs this program
// to use them: change the panels here, then run "make dashboards".
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	out := flag.String("out", "deploy/kubernetes/components/monitoring/dashboards", "directory for the JSON files")
	flag.Parse()
	for _, d := range all() {
		data, err := d.render()
		if err == nil {
			err = os.WriteFile(filepath.Join(*out, d.file+".json"), data, 0o644)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "dashboards:", err)
			os.Exit(1)
		}
	}
}

// all lists the dashboards in the order of their links.
func all() []dashboard {
	return []dashboard{overview(), use(), assistant(), performance(), database(), imports(), backups()}
}

func (d dashboard) render() ([]byte, error) {
	data, err := json.MarshalIndent(d.model(), "", " ")
	return append(data, '\n'), err
}
