// SPDX-License-Identifier: Apache-2.0
package node

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	sn "github.com/MikeZappa87/sandbox-networking"
	"github.com/MikeZappa87/sandbox-networking/internal/kube"
	"github.com/MikeZappa87/sandbox-networking/provider/static"
)

type config struct {
	Socket, StateDir, RollbackTimeout string
	// Router settings. Map provider names to operator-owned Unix sockets.
	RegistrationSocket       string
	PrimaryNetwork           bool
	RuntimeClasses, Profiles []string
	Providers                map[string]string
	DefaultProvider          string
	// Static backend settings.
	Pins                  map[string]string
	NetworkRefs           []string
	Networks              map[string]sn.Endpoint
	Backend, Bridge, Peer string
}

func loadConfig(path string) (*provider, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	p := new(provider)
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err = d.Decode(&p.config); err != nil {
		return nil, err
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, errors.New("trailing configuration")
	}
	if err = p.validate(); err != nil {
		return nil, err
	}
	if p.Providers != nil {
		p.lookup, err = kube.Reader()
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *provider) validate() error {
	if !filepath.IsAbs(p.Socket) || !filepath.IsAbs(p.StateDir) {
		return errors.New("absolute socket and stateDir required")
	}
	var err error
	p.rollback, err = time.ParseDuration(p.RollbackTimeout)
	if err != nil || p.rollback <= 0 {
		return errors.New("invalid rollbackTimeout")
	}
	if p.RegistrationSocket != "" && (!filepath.IsAbs(p.RegistrationSocket) || len(p.Providers) == 0 || !strings.HasSuffix(p.Socket, ".sock")) {
		return errors.New("registration requires a router, an absolute registration socket and a .sock provider endpoint")
	}
	if len(p.Providers) > 0 {
		if len(p.NetworkRefs)+len(p.Networks) > 0 || len(p.Profiles) == 0 || len(p.RuntimeClasses) == 0 {
			return errors.New("router requires profiles and runtimeClasses only")
		}
		if p.DefaultProvider != "" && p.Providers[p.DefaultProvider] == "" {
			return errors.New("unknown default provider")
		}
		seen := map[string]bool{p.Socket: true}
		for name, socket := range p.Providers {
			if !namePattern.MatchString(name) || !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || seen[socket] {
				return errors.New("invalid or duplicate provider endpoint")
			}
			seen[socket] = true
		}
		return nil
	}
	if p.Providers != nil || len(p.NetworkRefs)+len(p.Networks) == 0 || len(p.Pins) == 0 || (p.Backend != "direct" && p.Backend != "bridge") {
		return errors.New("static backend requires networks, pins and direct or bridge backend")
	}
	for src, dst := range p.Pins {
		if !filepath.IsAbs(src) || !filepath.IsAbs(dst) {
			return errors.New("absolute namespace roots required")
		}
	}
	if len(p.Networks) == 0 {
		return nil
	}
	return static.Validate(p.Networks)
}
