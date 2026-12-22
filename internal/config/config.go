// Package config reads and validates configuration from environment variables only.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Seeds           []string // never logged
	Namespace       string
	UsersSet        string
	ItemsSet        string
	AuthUser        string // never logged
	AuthPassword    string // never logged
	DurableDelete   bool
	ReadTimeoutMS   int
	WriteTimeoutMS  int
	ConnQueueSize   int
	MinConnsPerNode int
	CommitLevel     string // "all" or "master"
}

// FromEnv builds a Config from AS_* variables and validates it.
func FromEnv() (*Config, error) {
	c := &Config{
		Namespace:    envStr("AS_NAMESPACE", "ecom03"),
		UsersSet:     envStr("AS_USERS_SET", "users"),
		ItemsSet:     envStr("AS_ITEMS_SET", "items"),
		AuthUser:     os.Getenv("AS_AUTH_USER"),
		AuthPassword: os.Getenv("AS_AUTH_PASSWORD"),
		CommitLevel:  strings.ToLower(envStr("AS_COMMIT_LEVEL", "all")),
	}
	for _, s := range strings.Split(os.Getenv("AS_SEEDS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			c.Seeds = append(c.Seeds, s)
		}
	}
	var err error
	if c.DurableDelete, err = envBool("AS_DURABLE_DELETE", true); err != nil {
		return nil, err
	}
	if c.ReadTimeoutMS, err = envInt("AS_READ_TOTAL_TIMEOUT_MS", 100); err != nil {
		return nil, err
	}
	if c.WriteTimeoutMS, err = envInt("AS_WRITE_TOTAL_TIMEOUT_MS", 200); err != nil {
		return nil, err
	}
	if c.ConnQueueSize, err = envInt("AS_CONN_QUEUE_SIZE", 256); err != nil {
		return nil, err
	}
	if c.MinConnsPerNode, err = envInt("AS_MIN_CONNS_PER_NODE", 64); err != nil {
		return nil, err
	}
	return c, c.Validate()
}

// Validate checks required fields and ranges. Errors never include seed or credential values.
func (c *Config) Validate() error {
	switch {
	case len(c.Seeds) == 0:
		return fmt.Errorf("AS_SEEDS is required (comma-separated host:port)")
	case c.Namespace == "" || c.UsersSet == "" || c.ItemsSet == "":
		return fmt.Errorf("namespace and set names must not be empty")
	case c.ReadTimeoutMS <= 0 || c.WriteTimeoutMS <= 0:
		return fmt.Errorf("timeouts must be positive")
	case c.ConnQueueSize <= 0 || c.MinConnsPerNode < 0:
		return fmt.Errorf("invalid connection pool sizes")
	case c.MinConnsPerNode > c.ConnQueueSize:
		return fmt.Errorf("AS_MIN_CONNS_PER_NODE must not exceed AS_CONN_QUEUE_SIZE")
	case c.CommitLevel != "all" && c.CommitLevel != "master":
		return fmt.Errorf("AS_COMMIT_LEVEL must be all or master")
	case (c.AuthUser == "") != (c.AuthPassword == ""):
		return fmt.Errorf("AS_AUTH_USER and AS_AUTH_PASSWORD must be set together")
	}
	return nil
}

// Redacted is safe to log and to write into result files: no seeds, no credentials.
func (c *Config) Redacted() string {
	return fmt.Sprintf("seeds=%d-hosts-configured namespace=%s users_set=%s items_set=%s auth=%t durable_delete=%t read_timeout_ms=%d write_timeout_ms=%d conn_queue=%d min_conns=%d commit_level=%s",
		len(c.Seeds), c.Namespace, c.UsersSet, c.ItemsSet, c.AuthUser != "",
		c.DurableDelete, c.ReadTimeoutMS, c.WriteTimeoutMS, c.ConnQueueSize, c.MinConnsPerNode, c.CommitLevel)
}

func envStr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) (int, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", k)
	}
	return n, nil
}

func envBool(k string, def bool) (bool, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", k)
	}
	return b, nil
}
