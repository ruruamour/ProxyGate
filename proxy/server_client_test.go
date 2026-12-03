package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"proxygate/config"
	"proxygate/storage"
)

func TestBuildClientCacheEviction(t *testing.T) {
	srv := &Server{
		cfg: &config.Config{ValidateTimeout: 10},
	}
	proxyAddr := &storage.Proxy{Address: "127.0.0.1:8080", Protocol: "http"}

	first, err := srv.buildClient(proxyAddr)
	if err != nil {
		t.Fatalf("buildClient() error = %v", err)
	}
	second, err := srv.buildClient(proxyAddr)
	if err != nil {
		t.Fatalf("buildClient() second call error = %v", err)
	}
	if first != second {
		t.Fatal("buildClient() did not reuse cached client")
	}

	srv.evictClient(proxyAddr)

	third, err := srv.buildClient(proxyAddr)
	if err != nil {
		t.Fatalf("buildClient() after eviction error = %v", err)
	}
	if third == first {
		t.Fatal("buildClient() reused evicted client")
	}
}

func TestBuildOutgoingRequestStripsProxyAuthorization(t *testing.T) {
	incoming := httptest.NewRequest(http.MethodGet, "http://example.com/path", nil)
	incoming.Header.Set("Proxy-Authorization", "Basic cHJveHk6c2VjcmV0")
	incoming.Header.Set("Proxy-Connection", "keep-alive")
	incoming.Header.Set("User-Agent", "ProxyGateTest/1.0")

	out, err := buildOutgoingRequest(incoming, nil, true)
	if err != nil {
		t.Fatalf("buildOutgoingRequest() error = %v", err)
	}
	if got := out.Header.Get("Proxy-Authorization"); got != "" {
		t.Fatalf("Proxy-Authorization leaked to upstream request: %q", got)
	}
	if got := out.Header.Get("Proxy-Connection"); got != "" {
		t.Fatalf("Proxy-Connection not stripped: %q", got)
	}
	if got := out.Header.Get("User-Agent"); got != "ProxyGateTest/1.0" {
		t.Fatalf("User-Agent = %q, want preserved", got)
	}
}
