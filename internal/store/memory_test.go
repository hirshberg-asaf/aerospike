package store

import (
	"errors"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

func newMem() (*Memory, *FakeClock) {
	c := NewFakeClock(now)
	return NewMemory(c), c
}

func TestMemoryCreateAndUpdateSemantics(t *testing.T) {
	m, _ := newMem()
	if err := m.CreateUser(1, model.Prefs{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateUser(1, model.Prefs{"a": 2}); !errors.Is(err, model.ErrUserExists) {
		t.Fatalf("second create: %v, want ErrUserExists", err)
	}
	if err := m.SetPreferences(2, model.Prefs{}); !errors.Is(err, model.ErrUserNotFound) {
		t.Fatalf("set prefs on missing user: %v", err)
	}
	if err := m.AddView(2, 1, now); !errors.Is(err, model.ErrUserNotFound) || m.HasUser(2) {
		t.Fatalf("AddView on missing user: err=%v, record created=%t", err, m.HasUser(2))
	}
}

func TestMemoryAddViewTrimsDedupsAndAges(t *testing.T) {
	m, _ := newMem()
	m.CreateUser(1, model.Prefs{"k": "v"})
	for i := 0; i < 25; i++ {
		m.AddView(1, int64(i), now.Add(-time.Duration(25-i)*time.Minute))
	}
	rec, _ := m.GetUser(1)
	if len(rec.Views) != 20 || rec.Views[0].ItemID != 24 || rec.Views[19].ItemID != 5 {
		t.Fatalf("after 25 views: %d entries, first %d, last %d", len(rec.Views), rec.Views[0].ItemID, rec.Views[len(rec.Views)-1].ItemID)
	}
	m.AddView(1, 10, now) // same item again: latest timestamp wins, still 20 entries
	rec, _ = m.GetUser(1)
	if len(rec.Views) != 20 || rec.Views[0].ItemID != 10 || !rec.Views[0].TS.Equal(now) {
		t.Fatalf("dedup: %+v", rec.Views[0])
	}
	m.AddView(1, 99, now.Add(-model.MaxViewAge-time.Hour)) // older than 7 days: never stored
	rec, _ = m.GetUser(1)
	for _, v := range rec.Views {
		if v.ItemID == 99 {
			t.Fatal("a view older than 7 days was returned")
		}
	}
	if rec.Prefs["k"] != "v" {
		t.Error("AddView touched prefs")
	}
}

func TestMemorySetPreferencesKeepsViews(t *testing.T) {
	m, _ := newMem()
	m.CreateUser(1, model.Prefs{"a": 1, "b": 2})
	m.AddView(1, 5, now)
	m.SetPreferences(1, model.Prefs{"c": 3})
	rec, _ := m.GetUser(1)
	if len(rec.Prefs) != 1 || rec.Prefs["c"] != 3 || len(rec.Views) != 1 {
		t.Fatalf("prefs=%v views=%d", rec.Prefs, len(rec.Views))
	}
}

func TestMemoryDeleteIsIdempotentAndFinal(t *testing.T) {
	m, _ := newMem()
	m.CreateUser(1, model.Prefs{})
	if err := m.DeleteUser(1); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteUser(1); err != nil {
		t.Fatalf("deleting a missing user must not fail: %v", err)
	}
	if err := m.AddView(1, 1, now); !errors.Is(err, model.ErrUserNotFound) || m.HasUser(1) {
		t.Fatalf("AddView after delete: err=%v, record=%t", err, m.HasUser(1))
	}
	if _, err := m.GetUser(1); !errors.Is(err, model.ErrUserNotFound) {
		t.Fatalf("GetUser after delete: %v", err)
	}
}

func TestMemoryReadSideFiltersAsTimePasses(t *testing.T) {
	m, c := newMem()
	m.CreateUser(1, model.Prefs{})
	m.AddView(1, 1, now)
	c.Advance(model.MaxViewAge + time.Second)
	rec, _ := m.GetUser(1)
	if len(rec.Views) != 0 {
		t.Fatalf("view older than 7 days still returned: %+v", rec.Views)
	}
}

func TestMemoryGetTagsMissingItemIsEmpty(t *testing.T) {
	m, _ := newMem()
	m.PutItemTags(1, []string{"a", "b"})
	got, err := m.GetTags([]int64{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(got[1]) != 2 || got[2] == nil || len(got[2]) != 0 {
		t.Fatalf("got %#v", got)
	}
}
