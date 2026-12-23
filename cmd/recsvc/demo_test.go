package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/hirshberg-asaf/aerospike/internal/service"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

// The demo scenario is written against interfaces, so it runs here on the
// in-memory fake. This proves the scenario itself is consistent; the run on the
// cluster (recsvc demo) proves the Aerospike store behaves the same way.
func TestDemoScenarioPassesOnTheInMemoryFake(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	var out bytes.Buffer
	pass, fail := runScenario(demoDeps{
		users: m, tags: m, svc: service.New(m, m), exists: func(id int64) (bool, error) { return m.HasUser(id), nil },
		durable: true, out: &out,
	})
	if fail != 0 || pass < 12 {
		t.Fatalf("pass=%d fail=%d\n%s", pass, fail, out.String())
	}
	if strings.Contains(out.String(), "FAIL") {
		t.Fatalf("output has a FAIL line:\n%s", out.String())
	}
}
