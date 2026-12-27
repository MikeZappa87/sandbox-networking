// SPDX-License-Identifier: Apache-2.0
// Package standalone monitors the namespace pins in one dedicated directory.
package standalone

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	sn "github.com/MikeZappa87/sandbox-networking"
)

type Manager struct{ root string }

func New(path, _ string) (sn.SandboxManager, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("absolute namespace directory required")
	}
	return &Manager{path}, nil
}

func (m *Manager) Close() error { return nil }

func (m *Manager) List(ctx context.Context) ([]string, error) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			ids = append(ids, e.Name())
		}
	}
	return ids, ctx.Err()
}

func (m *Manager) Get(ctx context.Context, b sn.Sandbox) (sn.Sandbox, error) {
	if err := ctx.Err(); err != nil {
		return sn.Sandbox{}, err
	}
	if b.ID == "" || filepath.Base(b.ID) != b.ID || b.ID == "." || b.ID == ".." {
		return sn.Sandbox{}, errors.New("invalid pin name")
	}
	f, err := os.Lstat(filepath.Join(m.root, b.ID))
	if os.IsNotExist(err) {
		if _, err = os.ReadDir(m.root); err != nil {
			return sn.Sandbox{}, err
		}
		return sn.Sandbox{ID: b.ID, Absent: true}, nil
	}
	if err != nil {
		return sn.Sandbox{}, err
	}
	if !f.Mode().IsRegular() {
		return sn.Sandbox{}, errors.New("invalid namespace pin")
	}
	st := f.Sys().(*syscall.Stat_t)
	return sn.Sandbox{ID: b.ID, Owner: fmt.Sprintf("%d-%d", st.Dev, st.Ino), Controller: "standalone", Ready: true}, nil
}

func (m *Manager) Watch(ctx context.Context, wake chan<- struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if st, err := os.Stat(m.root); err == nil && !st.ModTime().Equal(last) {
				last = st.ModTime()
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
	}
}
