package main

import (
	"net/http"
	"testing"
	"time"
)

// A client that opens a connection and never finishes its request, or
// leaves it idle, must not hold it for ever; answers are not cut off, as
// an export can take long.
func TestTheServerDropsSlowAndIdleConnections(t *testing.T) {
	srv := httpServer(":0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadHeaderTimeout > 30*time.Second {
		t.Errorf("header timeout %v", srv.ReadHeaderTimeout)
	}
	// A statement upload is a few megabytes.
	if srv.ReadTimeout < time.Minute || srv.ReadTimeout > 10*time.Minute {
		t.Errorf("read timeout %v", srv.ReadTimeout)
	}
	if srv.IdleTimeout <= 0 || srv.IdleTimeout > 5*time.Minute {
		t.Errorf("idle timeout %v", srv.IdleTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("write timeout %v: it would cut off long answers", srv.WriteTimeout)
	}
}
