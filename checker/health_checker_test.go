package checker

import (
	"context"
	"path/filepath"
	"testing"

	"proxygate/config"
	"proxygate/pool"
	"proxygate/storage"
)

func TestHealthCheckerEvictsStaleDeadSGradeProxy(t *testing.T) {
	store, err := storage.New(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.PoolMaxSize = 2
	cfg.PoolHTTPRatio = 0.5
	cfg.PoolMinPerProtocol = 1
	cfg.ValidateTimeout = 1
	cfg.HealthCheckBatchSize = 10
	cfg.HealthCheckConcurrency = 2
	cfg.MaxFailCount = 1

	// Use an immediately refused local port as a dead S-grade proxy with an old last_check.
	deadHTTP := "127.0.0.1:1"
	deadSOCKS5 := "127.0.0.1:2"
	for _, item := range []struct {
		addr  string
		proto string
	}{
		{deadHTTP, "http"},
		{deadSOCKS5, "socks5"},
	} {
		if err := store.AddProxyWithSource(item.addr, item.proto, "free"); err != nil {
			t.Fatalf("AddProxyWithSource(%s) error = %v", item.addr, err)
		}
		if err := store.UpdateExitInfo(item.addr, "203.0.113.1", "US Seattle", 100); err != nil {
			t.Fatalf("UpdateExitInfo(%s) error = %v", item.addr, err)
		}
	}

	// Simulate an 8-month-stale pool where 100% of proxies are grade S.
	proxies, err := store.GetStaleSGradeForHealthCheck(10, 0, "free")
	if err != nil || len(proxies) != 2 {
		t.Fatalf("GetStaleSGradeForHealthCheck() = (%d, %v), want 2", len(proxies), err)
	}

	// Manually backdate via a second query using storage's underlying DB.
	if _, err := store.GetDB().Exec(`UPDATE proxies SET last_check = datetime('now', '-2 hours')`); err != nil {
		t.Fatalf("backdate last_check error = %v", err)
	}

	hc := NewHealthChecker(store, nil, cfg, pool.NewManager(store, cfg))
	hc.RunOnceContext(context.Background())

	count, err := store.Count()
	if err != nil {
		t.Fatalf("Count() error = %v", err)
	}
	if count != 0 {
		t.Fatalf("Count() after stale S-grade health check = %d, want 0 (dead zombies must be evicted)", count)
	}
}

func TestHealthCheckerDoesNotStarveStaleSGradeWhenNonSFillsBatch(t *testing.T) {
	store, err := storage.New(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.PoolMaxSize = 4
	cfg.PoolHTTPRatio = 0.5
	cfg.PoolMinPerProtocol = 1
	cfg.ValidateTimeout = 1
	cfg.HealthCheckBatchSize = 2
	cfg.HealthCheckConcurrency = 2
	cfg.MaxFailCount = 1

	// 2 non-S (B-grade) proxies already fill batchSize=2, plus 2 stale dead S-grade proxies.
	for _, item := range []struct {
		addr    string
		proto   string
		latency int
	}{
		{"127.0.0.1:11", "http", 1500},
		{"127.0.0.1:12", "socks5", 1500},
		{"127.0.0.1:13", "http", 100},
		{"127.0.0.1:14", "socks5", 100},
	} {
		_ = store.AddProxyWithSource(item.addr, item.proto, "free")
		_ = store.UpdateExitInfo(item.addr, "203.0.113.1", "US Seattle", item.latency)
	}
	if _, err := store.GetDB().Exec(`UPDATE proxies SET last_check = datetime('now', '-2 hours') WHERE address IN ('127.0.0.1:13', '127.0.0.1:14')`); err != nil {
		t.Fatalf("backdate stale S-grade error = %v", err)
	}

	hc := NewHealthChecker(store, nil, cfg, pool.NewManager(store, cfg))
	hc.RunOnceContext(context.Background())

	// Exactly 1 stale S-grade proxy (half of batchSize=2) should have been checked and evicted.
	_, err13 := store.GetByAddress("127.0.0.1:13")
	_, err14 := store.GetByAddress("127.0.0.1:14")
	if err13 == nil && err14 == nil {
		t.Fatal("stale S-grade proxies were starved by non-S proxies")
	}
}

func TestHealthCheckerDoesNotPenalizeOnCancelledContext(t *testing.T) {
	store, err := storage.New(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.PoolMaxSize = 2
	cfg.PoolHTTPRatio = 0.5
	cfg.PoolMinPerProtocol = 1
	cfg.ValidateTimeout = 1
	cfg.HealthCheckBatchSize = 10
	cfg.HealthCheckConcurrency = 2
	cfg.MaxFailCount = 1

	_ = store.AddProxyWithSource("127.0.0.1:15", "http", "free")
	_ = store.UpdateExitInfo("127.0.0.1:15", "203.0.113.15", "US Seattle", 1500)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	hc := NewHealthChecker(store, nil, cfg, pool.NewManager(store, cfg))
	hc.RunOnceContext(ctx)

	p, err := store.GetByAddress("127.0.0.1:15")
	if err != nil {
		t.Fatalf("proxy should not be evicted on cancelled context: %v", err)
	}
	if p.FailCount != 0 {
		t.Fatalf("FailCount = %d, want 0 when health check cancelled", p.FailCount)
	}
}
