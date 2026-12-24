package main

import (
	"fmt"
	"strconv"
)

// bytesPerRecord is data_used_bytes divided by objects, from one node's set
// statistics. data_used_bytes also counts tombstones (48 bytes each, observed), so
// with tombstones present the figure is slightly high.
func bytesPerRecord(m map[string]string) (float64, bool) {
	o, err1 := strconv.ParseInt(m["objects"], 10, 64)
	d, err2 := strconv.ParseInt(m["data_used_bytes"], 10, 64)
	if err1 != nil || err2 != nil || o <= 0 {
		return 0, false
	}
	return float64(d) / float64(o), true
}

// nodeStatLine renders one node's set statistics on one line.
func nodeStatLine(m map[string]string) string {
	line := fmt.Sprintf("objects=%s tombstones=%s data_used_bytes=%s", m["objects"], orNA(m["tombstones"]), orNA(m["data_used_bytes"]))
	if b, ok := bytesPerRecord(m); ok {
		line += fmt.Sprintf(" bytes/record=%.1f", b)
	}
	return line
}

// runStats prints the server's statistics of the users and items sets per node,
// including bytes per record. It only reads. Use it to see the record size after
// a load or after a write benchmark.
func runStats(args []string) error {
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()
	for _, set := range []string{a.st.UsersSet(), a.st.ItemsSet()} {
		perNode, err := a.st.SetInfo(set)
		if err != nil {
			return err
		}
		fmt.Printf("stats: set %q (namespace %q):\n", set, a.st.Namespace())
		for i, m := range perNode {
			if m["objects"] == "" {
				fmt.Printf("  node %d/%d: objects not found in the info output\n", i+1, len(perNode))
				continue
			}
			fmt.Printf("  node %d/%d: %s\n", i+1, len(perNode), nodeStatLine(m))
		}
	}
	return nil
}
