// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
)

type binding struct {
	Manager, Address, Namespace, ID, Socket, Controller, Owner string
	Desired                                                    []string
	Retired                                                    bool
}

var bucket = []byte("bindings-v1")
var key = []byte("exclusive")

func load(db *bolt.DB) (b binding, err error) {
	err = db.View(func(tx *bolt.Tx) error {
		records := tx.Bucket(bucket)
		if records == nil {
			return nil
		}
		return json.Unmarshal(records.Get(key), &b)
	})
	return
}

func save(db *bolt.DB, b binding) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return db.Update(func(tx *bolt.Tx) error {
		records, err := tx.CreateBucketIfNotExists(bucket)
		if err != nil {
			return err
		}
		return records.Put(key, data)
	})
}

type observation struct {
	owner, controller string
	ready, absent     bool
}
type monitor struct {
	db           *bolt.DB
	b            binding
	observe      func(context.Context) (observation, error)
	apply        func(context.Context, ...string) error
	missingSince time.Time
	grace        time.Duration
}

// step runs serially. Never infer deletion from a failed or partial observation.
func (m *monitor) step(ctx context.Context, now time.Time) (bool, error) {
	if m.b.Retired {
		return true, nil
	}
	o, err := m.observe(ctx)
	if err != nil {
		m.missingSince = time.Time{}
		return false, err
	}
	if o.absent {
		if m.missingSince.IsZero() {
			m.missingSince = now
			return false, nil
		}
		if now.Sub(m.missingSince) < m.grace {
			return false, nil
		}
		if err = m.apply(ctx); err != nil {
			return false, err
		}
		next := m.b
		next.Retired = true
		if err = save(m.db, next); err != nil {
			return false, err
		}
		m.b = next
		return true, nil
	}
	m.missingSince = time.Time{}
	if o.owner != m.b.Owner || o.controller != m.b.Controller {
		return false, errors.New("sandbox ID reused or controller changed; refusing mutation")
	}
	if !o.ready {
		return false, errors.New("sandbox not ready")
	}
	return false, m.apply(ctx, m.b.Desired...)
}

func enroll(db *bolt.DB, requested binding, o observation, networks []string) error {
	if o.absent || !o.ready || o.owner == "" || o.controller == "" {
		return errors.New("enrollment requires a running sandbox")
	}
	if o.owner != requested.Owner {
		return errors.New("unexpected sandbox incarnation")
	}
	for _, name := range requested.Desired {
		if !slices.Contains(networks, name) {
			return fmt.Errorf("unsupported network %q", name)
		}
	}
	old, err := load(db)
	if err != nil {
		return err
	}
	requested.Controller = o.controller
	if old.Owner != "" {
		if old.Manager == "" {
			old.Manager = "containerd"
		}
		if old.Retired || old.Manager != requested.Manager || old.Address != requested.Address || old.Namespace != requested.Namespace ||
			old.ID != requested.ID || old.Socket != requested.Socket ||
			old.Owner != requested.Owner || old.Controller != requested.Controller {
			return errors.New("state belongs to another or retired sandbox")
		}
	}
	return save(db, requested)
}
