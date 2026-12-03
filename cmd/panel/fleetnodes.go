package main

import (
	"errors"
	"net/http"
	"os"
)

// nodeAuth picks the transport and bearer token for an agent node: Fleet nodes go through the
// Fleet SSH tunnel with the vault CA and token; others use the environment-configured mTLS client.
func (s *server) nodeAuth(n nodeConfig) (*http.Client, string, error) {
	if !n.Fleet {
		return s.client, os.Getenv(n.TokenEnv), nil
	}
	if s.fleet == nil {
		return nil, "", errors.New("Fleet is not configured")
	}
	token := s.fleet.AgentToken(n.ID)
	if token == "" {
		return nil, "", errors.New("Fleet agent node is no longer in the vault")
	}
	c, e := s.fleet.AgentClient()
	return c, token, e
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
