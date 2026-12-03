package validator

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestNewProbeTransportUsesShortLivedConnections(t *testing.T) {
	timeout := 7 * time.Second
	transport := newProbeTransport(timeout)

	if !transport.DisableKeepAlives {
		t.Fatal("DisableKeepAlives = false, want true")
	}
	if transport.ForceAttemptHTTP2 {
		t.Fatal("ForceAttemptHTTP2 = true, want false")
	}
	if transport.MaxConnsPerHost != 1 {
		t.Fatalf("MaxConnsPerHost = %d, want 1", transport.MaxConnsPerHost)
	}
	if transport.TLSHandshakeTimeout != timeout {
		t.Fatalf("TLSHandshakeTimeout = %v, want %v", transport.TLSHandshakeTimeout, timeout)
	}
	if transport.ResponseHeaderTimeout != timeout {
		t.Fatalf("ResponseHeaderTimeout = %v, want %v", transport.ResponseHeaderTimeout, timeout)
	}
}

func TestNewHTTPClientReturnsTransportCleanup(t *testing.T) {
	client, cleanup, err := newHTTPClient("127.0.0.1:8080", 5*time.Second)
	if err != nil {
		t.Fatalf("newHTTPClient() error = %v", err)
	}
	if cleanup == nil {
		t.Fatal("cleanup = nil")
	}

	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client.Transport type = %T, want *http.Transport", client.Transport)
	}
	if transport.Proxy == nil {
		t.Fatal("transport.Proxy = nil")
	}
	if transport.DialContext == nil {
		t.Fatal("transport.DialContext = nil, want bounded dialer")
	}
}

func TestNewSOCKS5ClientHonorsCancelledContext(t *testing.T) {
	client, cleanup, err := newSOCKS5Client("127.0.0.1:1", 5*time.Second)
	if err != nil {
		t.Fatalf("newSOCKS5Client() error = %v", err)
	}
	defer cleanup()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext() error = %v", err)
	}

	start := time.Now()
	if _, err := client.Do(req); err == nil {
		t.Fatal("client.Do() with cancelled context succeeded, want error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancelled SOCKS5 probe took %v, want immediate return", elapsed)
	}
}
