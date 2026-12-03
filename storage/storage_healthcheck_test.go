package storage

import (
	"path/filepath"
	"testing"
	"time"
)

func TestGetBatchForHealthCheckFiltersBySource(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer store.Close()

	if err := store.AddProxyWithSource("1.1.1.1:80", "http", "free"); err != nil {
		t.Fatalf("AddProxyWithSource(free) error = %v", err)
	}
	if err := store.AddProxyWithSource("127.0.0.1:20000", "socks5", "custom", 1); err != nil {
		t.Fatalf("AddProxyWithSource(custom) error = %v", err)
	}

	proxies, err := store.GetBatchForHealthCheck(10, false, "free")
	if err != nil {
		t.Fatalf("GetBatchForHealthCheck() error = %v", err)
	}
	if len(proxies) != 1 {
		t.Fatalf("len(GetBatchForHealthCheck()) = %d, want 1", len(proxies))
	}
	if proxies[0].Source != "free" {
		t.Fatalf("GetBatchForHealthCheck() source = %q, want %q", proxies[0].Source, "free")
	}
}

func TestMarkAsReplacementCandidateMarksRequestedAddresses(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer store.Close()

	addresses := []string{"1.1.1.1:80", "2.2.2.2:80"}
	for _, address := range addresses {
		if err := store.AddProxy(address, "http"); err != nil {
			t.Fatalf("AddProxy(%s) error = %v", address, err)
		}
	}

	if err := store.MarkAsReplacementCandidate(addresses); err != nil {
		t.Fatalf("MarkAsReplacementCandidate() error = %v", err)
	}

	for _, address := range addresses {
		var status string
		if err := store.db.QueryRow(`SELECT status FROM proxies WHERE address = ?`, address).Scan(&status); err != nil {
			t.Fatalf("QueryRow(%s) error = %v", address, err)
		}
		if status != "candidate_replace" {
			t.Fatalf("status(%s) = %q, want %q", address, status, "candidate_replace")
		}
	}
}

func TestGetStaleSGradeAndFailedSGradeForHealthCheck(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer store.Close()

	// Fresh S-grade proxy
	if err := store.AddProxyWithSource("198.51.100.1:80", "http", "free"); err != nil {
		t.Fatalf("AddProxyWithSource(fresh) error = %v", err)
	}
	if err := store.UpdateExitInfo("198.51.100.1:80", "198.51.100.1", "US Seattle", 100); err != nil {
		t.Fatalf("UpdateExitInfo(fresh) error = %v", err)
	}

	// Stale S-grade proxy (last checked 2 hours ago)
	if err := store.AddProxyWithSource("198.51.100.2:80", "http", "free"); err != nil {
		t.Fatalf("AddProxyWithSource(stale) error = %v", err)
	}
	if err := store.UpdateExitInfo("198.51.100.2:80", "198.51.100.2", "JP Tokyo", 120); err != nil {
		t.Fatalf("UpdateExitInfo(stale) error = %v", err)
	}
	if _, err := store.db.Exec(`UPDATE proxies SET last_check = datetime('now', '-2 hours') WHERE address = ?`, "198.51.100.2:80"); err != nil {
		t.Fatalf("backdate last_check error = %v", err)
	}

	// S-grade proxy with fail_count = 1 should NOT be skipped by GetBatchForHealthCheck(skipSGrade=true)
	if err := store.AddProxyWithSource("198.51.100.3:80", "http", "free"); err != nil {
		t.Fatalf("AddProxyWithSource(failing) error = %v", err)
	}
	if err := store.UpdateExitInfo("198.51.100.3:80", "198.51.100.3", "SG Singapore", 90); err != nil {
		t.Fatalf("UpdateExitInfo(failing) error = %v", err)
	}
	if err := store.IncrementFailCount("198.51.100.3:80"); err != nil {
		t.Fatalf("IncrementFailCount() error = %v", err)
	}

	regular, err := store.GetBatchForHealthCheck(10, true, "free")
	if err != nil {
		t.Fatalf("GetBatchForHealthCheck() error = %v", err)
	}
	if len(regular) != 1 || regular[0].Address != "198.51.100.3:80" {
		t.Fatalf("regular batch = %+v, want only failing S-grade 198.51.100.3:80", regular)
	}

	stale, err := store.GetStaleSGradeForHealthCheck(10, 30*time.Minute, "free")
	if err != nil {
		t.Fatalf("GetStaleSGradeForHealthCheck() error = %v", err)
	}
	if len(stale) != 1 || stale[0].Address != "198.51.100.2:80" {
		t.Fatalf("stale S-grade batch = %+v, want only 198.51.100.2:80", stale)
	}
}

func TestTrimWorstFreeProxies(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "proxy.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer store.Close()

	for _, item := range []struct {
		addr    string
		latency int
		source  string
	}{
		{"198.51.100.10:80", 100, "free"},
		{"198.51.100.11:80", 900, "free"},
		{"198.51.100.12:80", 300, "free"},
		{"127.0.0.1:20001", 2000, "custom"},
	} {
		if err := store.AddProxyWithSource(item.addr, "http", item.source); err != nil {
			t.Fatalf("AddProxyWithSource(%s) error = %v", item.addr, err)
		}
		if item.source == "custom" {
			_ = store.EnableProxy(item.addr)
		}
		if err := store.UpdateExitInfo(item.addr, item.addr, "US Seattle", item.latency); err != nil {
			t.Fatalf("UpdateExitInfo(%s) error = %v", item.addr, err)
		}
	}

	trimmed, err := store.TrimWorstFreeProxies("http", 1)
	if err != nil {
		t.Fatalf("TrimWorstFreeProxies() error = %v", err)
	}
	if trimmed != 1 {
		t.Fatalf("TrimWorstFreeProxies() = %d, want 1", trimmed)
	}

	if _, err := store.GetByAddress("198.51.100.11:80"); err == nil {
		t.Fatal("slowest free proxy 198.51.100.11:80 still present after trim")
	}
	if _, err := store.GetByAddress("127.0.0.1:20001"); err != nil {
		t.Fatalf("custom proxy should not be trimmed: %v", err)
	}
}
