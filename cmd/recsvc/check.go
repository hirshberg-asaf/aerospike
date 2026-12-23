package main

import (
	"errors"
	"fmt"
	"strings"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/config"
	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

// runCheck connects and prints redacted facts: node count, namespace presence,
// server build, whether the cluster accepts a durable delete, and the namespace
// mode (replication factor, strong consistency, storage engine; it fails unless
// AP mode with RF 2). It never prints addresses or node names.
func runCheck(args []string) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	fmt.Println("config:", cfg.Redacted())
	pol := store.NewPolicies(cfg)
	client, err := store.Connect(cfg, pol)
	if err != nil {
		return err
	}
	defer client.Close()

	nodes := client.GetNodes()
	fmt.Printf("nodes: %d\n", len(nodes))
	if len(nodes) == 0 {
		return fmt.Errorf("no nodes reachable")
	}

	builds := map[string]int{}
	nsFound := 0
	for _, n := range nodes {
		info, aerr := n.RequestInfo(pol.Info, "build", "namespaces")
		if aerr != nil {
			return fmt.Errorf("info request failed: %s", store.SafeError(aerr))
		}
		builds[info["build"]]++
		for _, ns := range strings.Split(info["namespaces"], ";") {
			if ns == cfg.Namespace {
				nsFound++
			}
		}
	}
	for b, c := range builds {
		fmt.Printf("server build: %s (%d nodes)\n", b, c)
	}
	fmt.Printf("namespace %q present on %d of %d nodes\n", cfg.Namespace, nsFound, len(nodes))
	if nsFound != len(nodes) {
		return fmt.Errorf("namespace %q missing on some nodes", cfg.Namespace)
	}

	// Both checks always run, so one failure does not hide the other.
	return errors.Join(checkDurableDelete(client, pol, cfg), checkNamespaceMode(client, pol, cfg.Namespace))
}

// checkDurableDelete writes one record in the reserved ID range, then deletes it
// with the configured delete policy, and reports whether the cluster accepted it.
func checkDurableDelete(client *as.Client, pol *store.Policies, cfg *config.Config) error {
	key, aerr := as.NewKey(cfg.Namespace, cfg.UsersSet, model.ReservedIDBase+1)
	if aerr != nil {
		return fmt.Errorf("key: %s", store.SafeError(aerr))
	}
	if aerr := client.Put(pol.Write, key, as.BinMap{model.BinPrefs: map[string]any{"check": 1}}); aerr != nil {
		return fmt.Errorf("check write failed: %s", store.SafeError(aerr))
	}
	if _, aerr := client.Delete(pol.Delete, key); aerr != nil {
		fmt.Printf("durable delete (configured=%t): REJECTED (%s)\n", pol.Delete.DurableDelete, store.SafeError(aerr))
		return fmt.Errorf("delete rejected")
	}
	fmt.Printf("durable delete (configured=%t): accepted\n", pol.Delete.DurableDelete)
	return nil
}
