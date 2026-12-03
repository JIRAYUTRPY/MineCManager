package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/JIRAYUTRPY/MineCManager/internal/agentapi"
	"github.com/JIRAYUTRPY/MineCManager/internal/transport"
)

func main() {
	o := agentapi.Options{Token: os.Getenv("MCM_AGENT_TOKEN"), Root: os.Getenv("MCM_SERVER_ROOT"), Service: os.Getenv("MCM_SYSTEMD_UNIT")}
	lease, err := agentapi.Lock(o)
	if err != nil {
		log.Fatal(err)
	}
	defer lease.Close()
	mux, err := agentapi.New(o)
	if err != nil {
		log.Fatal(err)
	}
	s := &http.Server{Addr: "127.0.0.1:9081", Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 120 * time.Second, WriteTimeout: 10 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 8192}
	addr := os.Getenv("MCM_AGENT_ADDR")
	if addr != "" {
		s.Addr = addr
	}
	host, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		log.Fatal(err)
	}
	ip := net.ParseIP(host)
	if os.Getenv("MCM_SERVER_CERT") != "" {
		s.TLSConfig, err = transport.Config(os.Getenv("MCM_SERVER_CERT"), os.Getenv("MCM_SERVER_KEY"), os.Getenv("MCM_CA_CERT"), true)
		if err != nil {
			log.Fatal(err)
		}
		log.Fatal(s.ListenAndServeTLS("", ""))
	}
	if ip == nil || !ip.IsLoopback() {
		log.Fatal("non-loopback agent requires mutual TLS")
	}
	log.Fatal(s.ListenAndServe())
}
