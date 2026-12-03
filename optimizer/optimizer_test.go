package optimizer

import (
	"context"
	"path/filepath"
	"testing"

	"proxygate/config"
	"proxygate/pool"
	"proxygate/storage"
)

func TestSelectOptimizeCandidatesFiltersAndCaps(t *testing.T) {
	candidates := make([]storage.Proxy, 0, 400)
	for i := 0; i < 200; i++ {
		candidates = append(candidates, storage.Proxy{Address: "198.51.100.1:80", Protocol: "http"})
		candidates = append(candidates, storage.Proxy{Address: "198.51.100.2:1080", Protocol: "socks5"})
	}

	onlyHTTP := selectOptimizeCandidates(candidates, true, false, 50)
	if len(onlyHTTP) != 50 {
		t.Fatalf("len(onlyHTTP) = %d, want 50", len(onlyHTTP))
	}
	for _, p := range onlyHTTP {
		if p.Protocol != "http" {
			t.Fatalf("unexpected protocol %q in http-only sample", p.Protocol)
		}
	}

	if got := selectOptimizeCandidates(candidates, false, false, 50); got != nil {
		t.Fatalf("expected nil when no protocol needed, got %d items", len(got))
	}
}

func TestRunOnceSkipsWithoutFetcherWhenCustomOnlyOrNoReplaceableProxies(t *testing.T) {
	store, err := storage.New(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	defer store.Close()

	// Seed a healthy all-S-grade pool (no replaceable candidates)
	cfg := config.DefaultConfig()
	cfg.PoolMaxSize = 2
	cfg.PoolHTTPRatio = 0.5
	cfg.PoolMinPerProtocol = 1

	_ = store.AddProxyWithSource("198.51.100.1:80", "http", "free")
	_ = store.UpdateExitInfo("198.51.100.1:80", "198.51.100.1", "US Seattle", 100)
	_ = store.AddProxyWithSource("198.51.100.2:1080", "socks5", "free")
	_ = store.UpdateExitInfo("198.51.100.2:1080", "198.51.100.2", "JP Tokyo", 100)

	// fetcher is nil; if RunOnceContext tried to fetch it would panic.
	opt := NewOptimizer(store, nil, nil, pool.NewManager(store, cfg), cfg)
	opt.RunOnceContext(context.Background())

	cfg.CustomProxyMode = "custom_only"
	opt.RunOnceContext(context.Background())
}
