package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"syscall"
	"time"
)

// A start waits this long for a port the adapter it replaces still holds.
var (
	portRetryPause = time.Second
	portWait       = time.Minute
)

// startListeners serves both listeners once their ports are free. gc's private
// socket is new for each process and is served first, so that health answers
// during the wait. The channel reports an error that ends a listener later.
func startListeners(cfg config, publicSrv, internalSrv *http.Server) (<-chan error, error) {
	errCh := make(chan error, 2)
	serve := func(srv *http.Server, lis net.Listener) { errCh <- srv.Serve(lis) }
	if cfg.serviceSocket != "" {
		lis, err := listenUDS(cfg.serviceSocket)
		if err != nil {
			return nil, err
		}
		log.Printf("internal listener serving on UDS %s (gc proxy_process)", cfg.serviceSocket)
		go serve(internalSrv, lis)
	}
	lis, err := listenWhenFree(cfg.publicListen, portRetryPause, portWait)
	if err != nil {
		return nil, err
	}
	log.Printf("public listener serving on %s (Slack events)", cfg.publicListen)
	go serve(publicSrv, lis)
	if cfg.serviceSocket == "" {
		lis, err := listenWhenFree(cfg.internalListen, portRetryPause, portWait)
		if err != nil {
			return nil, err
		}
		log.Printf("internal listener serving on %s (gc publish only)", cfg.internalListen)
		go serve(internalSrv, lis)
	}
	return errCh, nil
}

// listenWhenFree listens on a TCP address. While another process holds the
// port it tries again, for at most wait: a new adapter that quit on the port of
// the old one stayed down until a person started it (gp-57rt3).
func listenWhenFree(addr string, pause, wait time.Duration) (net.Listener, error) {
	if addr == "" {
		addr = ":http" // as http.Server.ListenAndServe
	}
	for begun, waited := time.Now(), false; ; waited = true {
		lis, err := net.Listen("tcp", addr)
		switch {
		case err == nil:
			if waited {
				log.Printf("listener: %s came free after %s", addr, time.Since(begun).Round(time.Millisecond))
			}
			return lis, nil
		case !errors.Is(err, syscall.EADDRINUSE):
			return nil, err
		case time.Since(begun)+pause > wait:
			return nil, fmt.Errorf("still taken after %s: %w", wait, err)
		case !waited:
			log.Printf("listener: %s is taken, most likely by the adapter this one replaces; trying again every %s for up to %s", addr, pause, wait)
		}
		time.Sleep(pause)
	}
}
