package metrics

import (
	"errors"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/service"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

var t0 = time.UnixMilli(1_800_000_000_000)

func newWrapped() (*store.Memory, *Store, *Recorder) {
	m := store.NewMemory(store.NewFakeClock(t0))
	rec := NewRecorder()
	return m, WrapStore(m, m, rec), rec
}

func count(rec *Recorder, name string) OpSnapshot {
	op, _ := rec.Snapshot(false).Op(name)
	return op
}

func TestStoreDecoratorRecordsEveryOperationUnderItsName(t *testing.T) {
	_, s, rec := newWrapped()
	s.CreateUser(1, model.Prefs{"a": 1})
	s.AddView(1, 10, t0)
	s.SetPreferences(1, model.Prefs{"b": 2})
	s.GetUser(1)
	s.PutItemTags(10, []string{"x"})
	s.GetTags([]int64{10})
	s.DeleteUser(1)
	for _, name := range []string{OpCreateUser, OpAddView, OpSetPref, OpUserGet, OpPutItemTags, OpTagsBatch, OpDeleteUser} {
		if op := count(rec, name); op.Count != 1 || op.OK != 1 {
			t.Errorf("%s: %+v, want one ok call", name, op)
		}
	}
}

func TestStoreDecoratorBehavesLikeTheWrappedStore(t *testing.T) {
	_, s, rec := newWrapped()
	if err := s.AddView(404, 1, t0); !errors.Is(err, model.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound passed through", err)
	}
	if op := count(rec, OpAddView); op.NotFound != 1 || op.OK != 0 {
		t.Errorf("the missing user must be counted as not_found: %+v", op)
	}
	s.CreateUser(1, model.Prefs{"k": "v"})
	if err := s.CreateUser(1, model.Prefs{}); !errors.Is(err, model.ErrUserExists) {
		t.Fatalf("err = %v, want ErrUserExists", err)
	}
	if op := count(rec, OpCreateUser); op.Count != 2 || op.Other != 1 {
		t.Errorf("create_user: %+v", op)
	}
	s.AddView(1, 5, t0)
	rcd, err := s.GetUser(1)
	if err != nil || rcd.Prefs["k"] != "v" || len(rcd.Views) != 1 {
		t.Fatalf("GetUser through the decorator: %+v, %v", rcd, err)
	}
	got, err := s.GetTags([]int64{99})
	if err != nil || got[99] == nil || len(got[99]) != 0 {
		t.Fatalf("GetTags through the decorator: %#v, %v", got, err)
	}
}

func TestServiceDecoratorTimesTheProfileAndItsTwoSteps(t *testing.T) {
	m, s, rec := newWrapped()
	m.CreateUser(1, model.Prefs{})
	m.AddView(1, 10, t0)
	m.PutItemTags(10, []string{"cat:a"})
	svc := WrapService(service.New(s, s), rec)

	p, err := svc.GetProfile(1, true)
	if err != nil || len(p.Views) != 1 || len(p.Views[0].Tags) != 1 {
		t.Fatalf("profile: %+v, %v", p, err)
	}
	for _, name := range []string{OpProfileTotal, OpUserGet, OpTagsBatch} {
		if op := count(rec, name); op.Count != 1 || op.OK != 1 {
			t.Errorf("%s: %+v", name, op)
		}
	}
	if _, err := svc.GetProfile(1, false); err != nil {
		t.Fatal(err)
	}
	if op := count(rec, OpTagsBatch); op.Count != 1 {
		t.Errorf("withTags=false must not record a tag batch: %+v", op)
	}
	if op := count(rec, OpProfileTotal); op.Count != 2 {
		t.Errorf("profile_total: %+v", op)
	}
	if _, err := svc.GetProfile(404, true); !errors.Is(err, model.ErrUserNotFound) {
		t.Fatalf("err = %v", err)
	}
	if op := count(rec, OpProfileTotal); op.NotFound != 1 {
		t.Errorf("profile_total for a missing user: %+v", op)
	}
}
