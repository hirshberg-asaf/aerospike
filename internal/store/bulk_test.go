package store

import "testing"

func TestParseSetInfo(t *testing.T) {
	list := "ns=ecom03:set=users:objects=1000:tombstones=3:data_used_bytes=2048:stop-writes-count=0:disable-eviction=false;" +
		"ns=ecom03:set=items:objects=200:tombstones=0:data_used_bytes=512:disable-eviction=false;"
	u := ParseSetInfo(list, "users")
	if u["objects"] != "1000" || u["tombstones"] != "3" || u["data_used_bytes"] != "2048" || len(u) != 3 {
		t.Fatalf("users: %v", u)
	}
	if i := ParseSetInfo(list, "items"); i["objects"] != "200" {
		t.Fatalf("items: %v", i)
	}
	if m := ParseSetInfo(list, "nope"); len(m) != 0 {
		t.Fatalf("unknown set: %v", m)
	}
	// a per-set response without set= / ns= fields
	if one := ParseSetInfo("objects=7:tombstones=0:memory_data_bytes=99:other=x;", "users"); one["objects"] != "7" || one["memory_data_bytes"] != "99" {
		t.Fatalf("single entry: %v", one)
	}
}

func TestParseSetInfoOnlyKeepsNumericAllowlistedValues(t *testing.T) {
	got := ParseSetInfo("set=users:objects=12:tombstones=/dev/sda1:data_used_bytes=10.0.0.1:node=abc;", "users")
	if len(got) != 1 || got["objects"] != "12" {
		t.Fatalf("non-numeric and non-allowlisted fields must be dropped: %v", got)
	}
	if len(ParseSetInfo("", "users")) != 0 || len(ParseSetInfo("garbage", "users")) != 0 {
		t.Error("empty or garbage input must give an empty map")
	}
}
