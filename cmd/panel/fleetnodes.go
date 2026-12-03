package main

import (
	"errors"
	"net/http"
	"os"
	"time"
)

// nodeAuth picks the transport and bearer token for an agent node: Fleet nodes travel over their
// VM agent's connection (the agent authenticates to its in-process API itself); others use the
// environment-configured mTLS client and token.
func (s *server) nodeAuth(n nodeConfig) (*http.Client, string, error) {
	if !n.Fleet {
		return s.client, os.Getenv(n.TokenEnv), nil
	}
	if s.fleet == nil {
		return nil, "", errors.New("Fleet is not configured")
	}
	return &http.Client{Transport: s.fleet.NodeTransport(), Timeout: 10 * time.Minute}, "fleet-agent", nil
}

// registerFleetNode adds (or keeps) a Fleet agent node in panel.json after the Fleet service
// installed it. It follows the admin API's copy, validate, persist, publish sequence.
func (s *server) registerFleetNode(id, url string) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	want := nodeConfig{ID: id, URL: url, Fleet: true}
	for _, n := range s.cfg.Nodes {
		if n.ID == id {
			if n == want {
				return nil
			}
			return errors.New("node ID " + id + " is already registered differently")
		}
	}
	next := s.cfg
	next.Nodes = append(append([]nodeConfig{}, s.cfg.Nodes...), want)
	if e := validate(next); e != nil {
		return e
	}
	if e := persist(s.configPath, next); e != nil {
		return e
	}
	s.cfg = next
	_ = s.record(auditEvent{RequestID: requestID(), Phase: "result", KeyID: "fleet", NodeID: id, Action: "POST /v1/nodes (Fleet agent)", Status: 201})
	return nil
}
