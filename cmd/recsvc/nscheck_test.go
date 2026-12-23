package main

import (
	"strings"
	"testing"
)

func TestParseInfoKV(t *testing.T) {
	kv := parseInfoKV("replication-factor=2;strong-consistency=false;storage-engine=memory;weird;=x;a=b=c\n")
	if kv["replication-factor"] != "2" || kv["strong-consistency"] != "false" || kv["storage-engine"] != "memory" {
		t.Fatalf("parsed %v", kv)
	}
	if kv["a"] != "b=c" {
		t.Errorf("only the first '=' splits: %q", kv["a"])
	}
	if _, bad := kv["weird"]; bad || len(parseInfoKV("")) != 0 {
		t.Errorf("malformed parts must be ignored: %v", kv)
	}
}

func TestProblems(t *testing.T) {
	ok := nsSettings{"2", "false", "memory"}
	if p := ok.problems(); len(p) != 0 {
		t.Fatalf("valid settings reported problems: %v", p)
	}
	cases := []struct {
		name string
		s    nsSettings
		want string
	}{
		{"rf 3", nsSettings{"3", "false", "device"}, "requires 2"},
		{"rf 1", nsSettings{"1", "false", "device"}, "requires 2"},
		{"rf missing", nsSettings{"", "false", "device"}, "cannot verify RF 2"},
		{"strong consistency on", nsSettings{"2", "true", "device"}, "requires AP mode"},
		{"strong consistency missing", nsSettings{"2", "", "device"}, "cannot verify AP mode"},
		{"strong consistency odd", nsSettings{"2", "maybe", "device"}, "unexpected value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := strings.Join(tc.s.problems(), "|")
			if !strings.Contains(p, tc.want) {
				t.Fatalf("problems = %q, want it to contain %q", p, tc.want)
			}
		})
	}
	if p := (nsSettings{"2", "false", ""}).problems(); len(p) != 0 {
		t.Errorf("a missing storage engine is reported but must not fail the check: %v", p)
	}
}

func TestSettingsFromNeverPrintsUnsafeValues(t *testing.T) {
	kv := map[string]string{"replication-factor": "2", "strong-consistency": "false", "storage-engine": "/dev/disk/by-id/abc:10.0.0.1:3000"}
	s := settingsFrom(kv)
	if s.StorageEngine != "(unexpected format)" {
		t.Errorf("unsafe value passed through: %q", s.StorageEngine)
	}
	if !strings.Contains(s.String(), "storage-engine=(unexpected format)") || strings.Contains(s.String(), "10.0.0.1") {
		t.Errorf("String() = %s", s)
	}
}

func TestRelatedKeysListsNamesOnly(t *testing.T) {
	kv := map[string]string{"replication-factor": "10.0.0.1:3000", "storage-engine.file[0]": "x", "memory-size": "1", "strong-consistency-allow-expunge": "false"}
	got := strings.Join(relatedKeys(kv), ",")
	if strings.Contains(got, "10.0.0.1") || strings.Contains(got, "memory-size") || !strings.Contains(got, "replication-factor") {
		t.Errorf("relatedKeys = %q", got)
	}
}
