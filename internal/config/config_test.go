package config

import (
	"strings"
	"testing"
)

func valid() *Config {
	return &Config{
		Seeds: []string{"seed-a:3000", "seed-b:3000"}, Namespace: "ns", UsersSet: "u", ItemsSet: "i",
		DurableDelete: true, ReadTimeoutMS: 100, WriteTimeoutMS: 200,
		ConnQueueSize: 256, MinConnsPerNode: 64, CommitLevel: "all",
	}
}

func TestValidateOK(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"no seeds", func(c *Config) { c.Seeds = nil }, "AS_SEEDS is required"},
		{"empty namespace", func(c *Config) { c.Namespace = "" }, "must not be empty"},
		{"empty users set", func(c *Config) { c.UsersSet = "" }, "must not be empty"},
		{"empty items set", func(c *Config) { c.ItemsSet = "" }, "must not be empty"},
		{"zero read timeout", func(c *Config) { c.ReadTimeoutMS = 0 }, "timeouts must be positive"},
		{"negative write timeout", func(c *Config) { c.WriteTimeoutMS = -1 }, "timeouts must be positive"},
		{"zero queue", func(c *Config) { c.ConnQueueSize = 0 }, "invalid connection pool sizes"},
		{"negative min conns", func(c *Config) { c.MinConnsPerNode = -1 }, "invalid connection pool sizes"},
		{"min conns above queue", func(c *Config) { c.MinConnsPerNode = 300 }, "must not exceed"},
		{"bad commit level", func(c *Config) { c.CommitLevel = "some" }, "AS_COMMIT_LEVEL"},
		{"user without password", func(c *Config) { c.AuthUser = "u" }, "must be set together"},
		{"password without user", func(c *Config) { c.AuthPassword = "p" }, "must be set together"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := valid()
			tc.mutate(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestRedactedHasNoSeedsOrCredentials(t *testing.T) {
	c := valid()
	c.AuthUser, c.AuthPassword = "someuser", "s3cret-pw"
	out := c.Redacted()
	for _, leak := range []string{"seed-a", "seed-b", "3000", "someuser", "s3cret-pw"} {
		if strings.Contains(out, leak) {
			t.Errorf("Redacted() leaks %q: %s", leak, out)
		}
	}
	if !strings.Contains(out, "seeds=2-hosts-configured") || !strings.Contains(out, "auth=true") {
		t.Errorf("Redacted() missing expected fields: %s", out)
	}
}

func TestFromEnvDefaultsAndParseErrors(t *testing.T) {
	t.Setenv("AS_SEEDS", "secret-host:3000")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.Namespace != "ecom03" || !c.DurableDelete || c.ReadTimeoutMS != 100 || c.WriteTimeoutMS != 200 ||
		c.ConnQueueSize != 256 || c.MinConnsPerNode != 64 || c.CommitLevel != "all" {
		t.Errorf("unexpected defaults: %+v", c)
	}
	for _, env := range []struct{ k, v string }{
		{"AS_READ_TOTAL_TIMEOUT_MS", "abc"}, {"AS_WRITE_TOTAL_TIMEOUT_MS", "1.5"},
		{"AS_CONN_QUEUE_SIZE", "x"}, {"AS_MIN_CONNS_PER_NODE", "y"}, {"AS_DURABLE_DELETE", "maybe"},
	} {
		t.Run(env.k, func(t *testing.T) {
			t.Setenv(env.k, env.v)
			_, err := FromEnv()
			if err == nil || !strings.Contains(err.Error(), env.k) {
				t.Fatalf("got %v, want error naming %s", err, env.k)
			}
			if strings.Contains(err.Error(), "secret-host") {
				t.Errorf("error leaks the seed: %v", err)
			}
		})
	}
}
