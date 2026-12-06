package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"
)

// columns of the --human table of each area's list.
var columns = map[string][]string{
	"sessions": {"id", "kind", "created_at", "job_count", "picked_count"},
	"jobs":     {"id", "verdict", "triage", "score", "company", "title"},
	"watch":    {"id", "status", "company", "role", "deadline", "snooze_until"},
	"app":      {"id", "phase", "company", "role", "archived_at"},
	"action":   {"id", "status", "kind", "ref", "created_at"},
}

// cell is a value on one line. Control and format characters are blanked: job text
// is scraped and must not drive the terminal.
func cell(v any) string {
	var s string
	switch v := v.(type) {
	case nil:
		s = "-"
	case string:
		s = v
	default:
		b, _ := json.Marshal(v) // decoded JSON always marshals
		s = string(b)
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}

// printHuman prints a list as a table and anything else as one field per line.
func printHuman(out io.Writer, area string, b []byte) error {
	var v map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if items, ok := v["items"].([]any); ok && columns[area] != nil {
		fmt.Fprintln(w, strings.ToUpper(strings.Join(columns[area], "\t")))
		for _, item := range items {
			row, _ := item.(map[string]any)
			for _, c := range columns[area] {
				fmt.Fprint(w, cell(row[c]), "\t")
			}
			fmt.Fprintln(w)
		}
	} else {
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if k != "$schema" {
				fmt.Fprintf(w, "%s\t%s\n", cell(k), cell(v[k]))
			}
		}
	}
	return w.Flush()
}
