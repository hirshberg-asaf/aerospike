package service

import (
	"errors"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

var t0 = time.UnixMilli(1_800_000_000_000)

func fixture(t *testing.T) (*store.Memory, *ProfileService) {
	t.Helper()
	m := store.NewMemory(store.NewFakeClock(t0))
	if err := m.CreateUser(1, model.Prefs{"lang": "en"}); err != nil {
		t.Fatal(err)
	}
	// views: item 10 oldest, 30 newest; item 20 has no catalog record
	m.AddView(1, 10, t0.Add(-3*time.Hour))
	m.AddView(1, 20, t0.Add(-2*time.Hour))
	m.AddView(1, 30, t0.Add(-1*time.Hour))
	m.PutItemTags(10, []string{"cat:a"})
	m.PutItemTags(30, []string{"cat:c", "brand:x"})
	return m, New(m, m)
}

func TestGetProfileNewestFirstWithTagsAndMissingItem(t *testing.T) {
	m, svc := fixture(t)
	p, err := svc.GetProfile(1, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.UserID != 1 || p.Prefs["lang"] != "en" || len(p.Views) != 3 {
		t.Fatalf("profile: %+v", p)
	}
	order := []int64{p.Views[0].ItemID, p.Views[1].ItemID, p.Views[2].ItemID}
	if order[0] != 30 || order[1] != 20 || order[2] != 10 {
		t.Fatalf("view order = %v, want newest first [30 20 10]", order)
	}
	if len(p.Views[0].Tags) != 2 || len(p.Views[2].Tags) != 1 {
		t.Errorf("tags not merged: %+v", p.Views)
	}
	if p.Views[1].Tags == nil || len(p.Views[1].Tags) != 0 {
		t.Errorf("missing item record must give empty tags, got %#v", p.Views[1].Tags)
	}
	if c := m.GetTagsCalls(); c != 1 {
		t.Errorf("GetTags called %d times, want exactly 1", c)
	}
}

func TestGetProfileWithoutTagsSkipsTheBatch(t *testing.T) {
	m, svc := fixture(t)
	p, err := svc.GetProfile(1, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Views) != 3 || p.Views[0].Tags != nil {
		t.Errorf("profile: %+v", p.Views)
	}
	if c := m.GetTagsCalls(); c != 0 {
		t.Errorf("withTags=false called GetTags %d times", c)
	}
}

func TestGetProfileNoViewsSkipsTheBatch(t *testing.T) {
	m := store.NewMemory(store.NewFakeClock(t0))
	m.CreateUser(5, model.Prefs{})
	p, err := New(m, m).GetProfile(5, true)
	if err != nil || len(p.Views) != 0 || m.GetTagsCalls() != 0 {
		t.Fatalf("err=%v views=%d calls=%d", err, len(p.Views), m.GetTagsCalls())
	}
}

func TestGetProfileMissingUser(t *testing.T) {
	m, svc := fixture(t)
	if _, err := svc.GetProfile(404, true); !errors.Is(err, model.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
	if m.GetTagsCalls() != 0 {
		t.Error("tag batch must not run for a missing user")
	}
}

type failingTags struct{}

func (failingTags) PutItemTags(int64, []string) error { return nil }
func (failingTags) GetTags([]int64) (map[int64][]string, error) {
	return nil, errors.New("batch failed")
}

func TestGetProfileTagErrorIsReturned(t *testing.T) {
	m, _ := fixture(t)
	_, err := New(m, failingTags{}).GetProfile(1, true)
	if err == nil {
		t.Fatal("expected the tag error")
	}
}
