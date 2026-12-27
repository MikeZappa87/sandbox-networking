// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	open := func() *bolt.DB {
		db, err := bolt.Open(path, 0600, nil)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	b := binding{ID: "sandbox", Owner: "first", Namespace: "test", Socket: "provider", Address: "containerd", Desired: []string{"data"}}
	obs := observation{owner: "first", controller: "shim", ready: true}
	if err := enroll(db, b, obs, []string{"data"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open()
	defer db.Close()
	saved, err := load(db)
	if err != nil || saved.Controller != "shim" || !slices.Equal(saved.Desired, b.Desired) {
		t.Fatalf("restore %+v %v", saved, err)
	}
	var fault, errorApply error
	var calls [][]string
	m := monitor{db: db, b: saved, grace: time.Second,
		observe: func(context.Context) (observation, error) { return obs, fault },
		apply:   func(_ context.Context, n ...string) error { calls = append(calls, n); return errorApply }}
	start := time.Now()
	step := func(ms int, fail, retired bool, count int) {
		t.Helper()
		done, err := m.step(t.Context(), start.Add(time.Duration(ms)*time.Millisecond))
		if (err != nil) != fail || done != retired || len(calls) != count {
			t.Fatalf("step %d: done=%v err=%v calls=%v", ms, done, err, calls)
		}
	}
	step(0, false, false, 1)
	obs.owner = "replacement"
	step(50, true, false, 1)
	obs = observation{absent: true}
	step(100, false, false, 1)
	fault = errors.New("daemon unavailable")
	step(1200, true, false, 1)
	fault = nil
	step(1300, false, false, 1)
	step(2000, false, false, 1)
	errorApply = errors.New("provider offline")
	step(2400, true, false, 2)
	errorApply = nil
	step(2600, false, true, 3)
	step(3000, false, true, 3)
	if !slices.Equal(calls[0], b.Desired) || len(calls[1])+len(calls[2]) != 0 {
		t.Fatalf("mutations %v", calls)
	}
	retired, err := load(db)
	if err != nil || !retired.Retired {
		t.Fatal("missing durable retirement", err)
	}
	if err := enroll(db, b, observation{owner: "first", controller: "shim", ready: true}, b.Desired); err == nil {
		t.Fatal("retired binding reused")
	}
}
