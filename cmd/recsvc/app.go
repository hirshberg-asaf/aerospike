package main

import (
	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/config"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

// app is a connected store, shared by demo, verify and inspect.
type app struct {
	cfg    *config.Config
	pol    *store.Policies
	client *as.Client
	st     *store.Aerospike
}

func openApp() (*app, error) {
	cfg, err := config.FromEnv()
	if err != nil {
		return nil, err
	}
	pol := store.NewPolicies(cfg)
	client, err := store.Connect(cfg, pol)
	if err != nil {
		return nil, err
	}
	return &app{cfg: cfg, pol: pol, client: client, st: store.NewAerospike(client, pol, cfg, store.SystemClock{})}, nil
}

func (a *app) close() { a.client.Close() }
