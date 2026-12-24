package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/metrics"
	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/service"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

// Reserved ID ranges (see model.ReservedIDBase): check uses +1, the smoke test +2,
// the spike +100..209, the integration tests +10000.. (users) and +20000.. (items).
const (
	demoUserBase = model.ReservedIDBase + 30_000
	demoItemBase = model.ReservedIDBase + 40_000
)

func demoUser(n int64) int64 { return demoUserBase + n }
func demoItem(n int64) int64 { return demoItemBase + n }

// demoUsers and demoItems are every reserved ID the scenario touches (for cleanup).
var (
	demoUsers = []int64{1, 2, 3, 4, 5, 6, 7}
	demoItems = func() []int64 {
		ids := []int64{500} // 500 is deliberately NOT in the catalog but a view may refer to it
		for i := int64(0); i < 30; i++ {
			ids = append(ids, i)
		}
		return ids
	}()
)

// demoDeps is everything the scenario needs, as interfaces, so the same scenario
// runs against the real cluster (recsvc demo) and against the in-memory fake (unit test).
type demoDeps struct {
	users   store.ProfileStore
	tags    store.TagStore
	svc     service.ProfileReader
	exists  func(userID int64) (bool, error)
	durable bool
	out     io.Writer
}

// runDemo is the end-to-end functional scenario of the plan, with PASS/FAIL per
// step. It uses a reserved ID range far above any loaded data and cleans up.
func runDemo(args []string) error {
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()
	fmt.Println("demo: config:", a.cfg.Redacted())

	cleanup := func(label string) {
		n := 0
		for _, id := range demoUsers {
			if ok, _ := a.st.Exists(demoUser(id)); ok {
				a.st.DeleteUser(demoUser(id))
				n++
			}
		}
		for _, id := range demoItems {
			k, aerr := as.NewKey(a.cfg.Namespace, a.cfg.ItemsSet, demoItem(id))
			if aerr != nil {
				continue
			}
			if ok, _ := a.client.Exists(a.pol.Read, k); ok {
				a.client.Delete(a.pol.Delete, k)
				n++
			}
		}
		fmt.Printf("demo: %s: %d reserved records deleted\n", label, n)
	}
	cleanup("pre-clean")
	defer cleanup("final clean")

	rec := metrics.NewRecorder()
	ms := metrics.WrapStore(a.st, a.st, rec)
	svc := metrics.WrapService(service.New(ms, ms), rec)
	pass, fail := runScenario(demoDeps{
		users: ms, tags: ms, svc: svc, exists: a.st.Exists, durable: a.pol.Delete.DurableDelete, out: os.Stdout,
	})

	fmt.Println("\nlatency of the demo's own calls (functional run, not a benchmark):")
	fmt.Print(metrics.FormatTable(rec.Snapshot(false)))
	fmt.Printf("\ndemo: %d PASS, %d FAIL\n", pass, fail)
	if fail > 0 {
		return fmt.Errorf("%d demo step(s) failed", fail)
	}
	return nil
}

func runScenario(d demoDeps) (pass, fail int) {
	now := time.Now()
	step := func(name string, f func() error) {
		if err := f(); err != nil {
			fail++
			fmt.Fprintf(d.out, "FAIL  %s: %v\n", name, err)
			return
		}
		pass++
		fmt.Fprintf(d.out, "PASS  %s\n", name)
	}
	check := func(ok bool, format string, args ...any) error {
		if ok {
			return nil
		}
		return fmt.Errorf(format, args...)
	}
	ids := func(vs []model.View) []int64 {
		out := make([]int64, len(vs))
		for i, v := range vs {
			out[i] = v.ItemID
		}
		return out
	}

	u := demoUser(1)
	step("create a user with synthetic preferences; they read back with the same structure", func() error {
		if err := d.users.CreateUser(u, synth.Prefs(u)); err != nil {
			return err
		}
		rec, err := d.users.GetUser(u)
		if err != nil {
			return err
		}
		return synth.ValidatePrefsStructure(rec.Prefs)
	})
	step("creating the same user again fails with ErrUserExists", func() error {
		err := d.users.CreateUser(u, synth.Prefs(u))
		return check(errors.Is(err, model.ErrUserExists), "err = %v", err)
	})
	step("put tags for 30 catalog items", func() error {
		for i := int64(0); i < 30; i++ {
			if err := d.tags.PutItemTags(demoItem(i), synth.ItemTags(demoItem(i))); err != nil {
				return err
			}
		}
		return nil
	})
	step("add 5 views; GetProfile returns them newest first with the catalog tags merged", func() error {
		for i := int64(0); i < 5; i++ {
			if err := d.users.AddView(u, demoItem(i), now.Add(-time.Duration(5-i)*time.Hour)); err != nil {
				return err
			}
		}
		p, err := d.svc.GetProfile(u, true)
		if err != nil {
			return err
		}
		if len(p.Views) != 5 || p.Views[0].ItemID != demoItem(4) || p.Views[4].ItemID != demoItem(0) {
			return fmt.Errorf("views %v, want 5 items newest first (4..0)", ids(p.Views))
		}
		for _, v := range p.Views {
			want := synth.ItemTags(v.ItemID)
			if len(v.Tags) != len(want) || v.Tags[0] != want[0] || v.Tags[9] != want[9] {
				return fmt.Errorf("item %d tags %v, want %v", v.ItemID, v.Tags, want)
			}
		}
		return nil
	})
	step("GetProfile with withTags=false returns the views without tags", func() error {
		p, err := d.svc.GetProfile(u, false)
		if err != nil {
			return err
		}
		if len(p.Views) != 5 || p.Views[0].Tags != nil {
			return fmt.Errorf("views %d, tags %v", len(p.Views), p.Views[0].Tags)
		}
		return nil
	})
	step("a viewed item with no catalog record has empty tags and is not an error", func() error {
		if err := d.users.AddView(u, demoItem(500), now); err != nil {
			return err
		}
		p, err := d.svc.GetProfile(u, true)
		if err != nil {
			return err
		}
		v := p.Views[0]
		return check(v.ItemID == demoItem(500) && v.Tags != nil && len(v.Tags) == 0, "newest view %d, tags %#v", v.ItemID, v.Tags)
	})

	step("add 25 distinct views: exactly 20 remain, the newest", func() error {
		u2 := demoUser(2)
		if err := d.users.CreateUser(u2, synth.Prefs(u2)); err != nil {
			return err
		}
		for i := int64(0); i < 25; i++ {
			if err := d.users.AddView(u2, demoItem(i), now.Add(-time.Duration(25-i)*time.Minute)); err != nil {
				return err
			}
		}
		rec, err := d.users.GetUser(u2)
		if err != nil {
			return err
		}
		return check(len(rec.Views) == 20 && rec.Views[0].ItemID == demoItem(24) && rec.Views[19].ItemID == demoItem(5),
			"got %d views %v", len(rec.Views), ids(rec.Views))
	})
	step("the same item viewed twice: one entry with the latest timestamp", func() error {
		u3 := demoUser(3)
		if err := d.users.CreateUser(u3, synth.Prefs(u3)); err != nil {
			return err
		}
		older, newer := now.Add(-2*time.Hour), now.Add(-time.Hour)
		d.users.AddView(u3, demoItem(7), older)
		d.users.AddView(u3, demoItem(7), newer)
		rec, err := d.users.GetUser(u3)
		if err != nil {
			return err
		}
		return check(len(rec.Views) == 1 && rec.Views[0].TS.UnixMilli() == newer.UnixMilli(), "views %+v", rec.Views)
	})
	step("a view older than 7 days is not returned", func() error {
		u4 := demoUser(4)
		if err := d.users.CreateUser(u4, synth.Prefs(u4)); err != nil {
			return err
		}
		d.users.AddView(u4, demoItem(1), now.Add(-model.MaxViewAge-time.Hour))
		d.users.AddView(u4, demoItem(2), now)
		rec, err := d.users.GetUser(u4)
		if err != nil {
			return err
		}
		return check(len(rec.Views) == 1 && rec.Views[0].ItemID == demoItem(2), "views %v, want only item 2", ids(rec.Views))
	})
	step("SetPreferences replaces the preferences and leaves the views alone", func() error {
		u5 := demoUser(5)
		if err := d.users.CreateUser(u5, synth.Prefs(u5)); err != nil {
			return err
		}
		d.users.AddView(u5, demoItem(1), now.Add(-time.Hour))
		d.users.AddView(u5, demoItem(2), now)
		newPrefs := synth.Prefs(999)
		if err := d.users.SetPreferences(u5, newPrefs); err != nil {
			return err
		}
		rec, err := d.users.GetUser(u5)
		if err != nil {
			return err
		}
		if err := synth.ValidatePrefsStructure(rec.Prefs); err != nil {
			return err
		}
		got, _ := rec.Prefs["brand_affinity"].([]any)
		want, _ := newPrefs["brand_affinity"].([]any)
		return check(len(rec.Views) == 2 && len(want) > 0 && reflect.DeepEqual(got, want),
			"views %d, brand list equals the new one: %t", len(rec.Views), reflect.DeepEqual(got, want))
	})

	step("AddView for a user that does not exist returns ErrUserNotFound and creates no record", func() error {
		u6 := demoUser(6)
		err := d.users.AddView(u6, demoItem(1), now)
		ok, eerr := d.exists(u6)
		if eerr != nil {
			return eerr
		}
		return check(errors.Is(err, model.ErrUserNotFound) && !ok, "err = %v, record exists = %t", err, ok)
	})
	step(fmt.Sprintf("delete a user (durable delete configured=%t); a later AddView creates no record", d.durable), func() error {
		u7 := demoUser(7)
		if err := d.users.CreateUser(u7, synth.Prefs(u7)); err != nil {
			return err
		}
		d.users.AddView(u7, demoItem(1), now)
		if err := d.users.DeleteUser(u7); err != nil {
			return fmt.Errorf("delete: %w", err)
		}
		err := d.users.AddView(u7, demoItem(2), now)
		ok, eerr := d.exists(u7)
		if eerr != nil {
			return eerr
		}
		if !errors.Is(err, model.ErrUserNotFound) || ok {
			return fmt.Errorf("late AddView: err = %v, record exists = %t", err, ok)
		}
		if _, err := d.svc.GetProfile(u7, true); !errors.Is(err, model.ErrUserNotFound) {
			return fmt.Errorf("GetProfile of the deleted user: err = %v", err)
		}
		return nil
	})
	step("deleting a user that does not exist is not an error", func() error {
		return d.users.DeleteUser(demoUser(6))
	})
	return pass, fail
}
