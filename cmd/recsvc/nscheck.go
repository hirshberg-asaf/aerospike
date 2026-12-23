package main

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/store"
)

// The setting names below are the standard Aerospike namespace configuration
// names. They were NOT verified against the official docs (the docs host was not
// reachable from the development environment); `check` therefore reports which
// keys it found and lists related key names if one is missing, so a wrong name
// shows up on the first run on the cluster. See docs/ai-use-log.md.
const (
	keyReplicationFactor = "replication-factor"
	keyStrongConsistency = "strong-consistency"
	keyStorageEngine     = "storage-engine"
)

// nsInfoCommands are tried in order; the first one whose answer contains at
// least one of the three keys is used.
var nsInfoCommands = []string{
	"get-config:context=namespace;id=%s",
	"namespace/%s",
}

type nsSettings struct {
	ReplicationFactor string
	StrongConsistency string
	StorageEngine     string
}

func (s nsSettings) String() string {
	return fmt.Sprintf("replication-factor=%s strong-consistency=%s storage-engine=%s",
		orMissing(s.ReplicationFactor), orMissing(s.StrongConsistency), orMissing(s.StorageEngine))
}

func orMissing(v string) string {
	if v == "" {
		return "(not found)"
	}
	return v
}

// parseInfoKV parses "k1=v1;k2=v2;..." (an info response) into a map.
func parseInfoKV(s string) map[string]string {
	kv := map[string]string{}
	for _, part := range strings.Split(strings.TrimSpace(s), ";") {
		if i := strings.Index(part, "="); i > 0 {
			kv[part[:i]] = part[i+1:]
		}
	}
	return kv
}

// safeToken limits what is ever printed from a server value: short plain words
// only, so nothing address-like or path-like can reach the output.
var safeToken = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func settingsFrom(kv map[string]string) nsSettings {
	pick := func(k string) string {
		v, ok := kv[k]
		if !ok {
			return ""
		}
		if !safeToken.MatchString(v) {
			return "(unexpected format)"
		}
		return v
	}
	return nsSettings{
		ReplicationFactor: pick(keyReplicationFactor),
		StrongConsistency: pick(keyStrongConsistency),
		StorageEngine:     pick(keyStorageEngine),
	}
}

// problems applies the task's rules: AP mode (strong consistency off) with
// replication factor 2. A missing value counts as a problem: it cannot be verified.
func (s nsSettings) problems() []string {
	var p []string
	switch s.ReplicationFactor {
	case "2":
	case "":
		p = append(p, keyReplicationFactor+" not found in the info output; cannot verify RF 2")
	default:
		p = append(p, fmt.Sprintf("%s is %s, the task requires 2", keyReplicationFactor, s.ReplicationFactor))
	}
	switch s.StrongConsistency {
	case "false":
	case "":
		p = append(p, keyStrongConsistency+" not found in the info output; cannot verify AP mode")
	case "true":
		p = append(p, keyStrongConsistency+" is true, the task requires AP mode")
	default:
		p = append(p, fmt.Sprintf("%s has an unexpected value %q", keyStrongConsistency, s.StrongConsistency))
	}
	return p
}

// relatedKeys lists key names (never values) that look like the settings we
// want, to help correct a wrong name.
func relatedKeys(kv map[string]string) []string {
	var out []string
	for k := range kv {
		l := strings.ToLower(k)
		if (strings.Contains(l, "replic") || strings.Contains(l, "consisten") || strings.Contains(l, "storage")) && safeToken.MatchString(strings.NewReplacer(".", "-", "[", "-", "]", "").Replace(k)) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

// readNamespaceConfig asks one node for the namespace configuration.
func readNamespaceConfig(node *as.Node, pol *store.Policies, ns string) (kv map[string]string, source string, err error) {
	for _, tpl := range nsInfoCommands {
		cmd := fmt.Sprintf(tpl, ns)
		resp, aerr := node.RequestInfo(pol.Info, cmd)
		if aerr != nil {
			err = fmt.Errorf("info request failed: %s", store.SafeError(aerr))
			continue
		}
		parsed := parseInfoKV(resp[cmd])
		_, a := parsed[keyReplicationFactor]
		_, b := parsed[keyStrongConsistency]
		_, c := parsed[keyStorageEngine]
		if a || b || c {
			return parsed, strings.SplitN(cmd, ":", 2)[0], nil
		}
	}
	if err == nil {
		err = errors.New("no namespace configuration returned by any info command tried")
	}
	return nil, "", err
}

// checkNamespaceMode prints the three settings per node (collapsed when all
// nodes agree) and fails unless the namespace is AP mode with replication factor 2.
func checkNamespaceMode(client *as.Client, pol *store.Policies, ns string) error {
	nodes := client.GetNodes()
	lines := map[string]int{}
	var order []string
	var failures []string
	for i, n := range nodes {
		kv, source, err := readNamespaceConfig(n, pol, ns)
		if err != nil {
			failures = append(failures, fmt.Sprintf("node %d/%d: %v", i+1, len(nodes), err))
			continue
		}
		s := settingsFrom(kv)
		line := fmt.Sprintf("%s (source: %s)", s, source)
		if lines[line] == 0 {
			order = append(order, line)
		}
		lines[line]++
		for _, p := range s.problems() {
			failures = append(failures, fmt.Sprintf("node %d/%d: %s", i+1, len(nodes), p))
		}
		if s.ReplicationFactor == "" || s.StrongConsistency == "" || s.StorageEngine == "" {
			fmt.Printf("node %d/%d: related setting names seen in the info output: %v\n", i+1, len(nodes), relatedKeys(kv))
		}
	}
	for _, line := range order {
		fmt.Printf("namespace %q config on %d of %d nodes: %s\n", ns, lines[line], len(nodes), line)
	}
	if len(failures) > 0 {
		return fmt.Errorf("namespace mode check failed: %s", strings.Join(failures, "; "))
	}
	fmt.Println("namespace mode: AP (strong-consistency off) with replication factor 2: OK")
	return nil
}
