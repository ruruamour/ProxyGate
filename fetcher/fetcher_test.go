package fetcher

import (
	"strings"
	"testing"
)

func TestSourcesDoNotMislabelSOCKS4AsSOCKS5(t *testing.T) {
	for _, src := range allSources {
		if strings.Contains(strings.ToLower(src.URL), "socks4") {
			t.Fatalf("source %q appears to be socks4 but is registered in allSources as %q", src.URL, src.Protocol)
		}
		if src.Protocol != "http" && src.Protocol != "socks5" {
			t.Fatalf("source %q has unsupported protocol %q", src.URL, src.Protocol)
		}
	}
}

func TestParseProxyListIgnoresSOCKS4(t *testing.T) {
	input := strings.Join([]string{
		"# comment",
		"198.51.100.1:8080",
		"socks4://198.51.100.2:1080",
		"socks5://198.51.100.3:1080",
		"http://198.51.100.4:80",
	}, "\n")

	proxies, err := parseProxyList(strings.NewReader(input), "http")
	if err != nil {
		t.Fatalf("parseProxyList() error = %v", err)
	}
	if len(proxies) != 3 {
		t.Fatalf("len(proxies) = %d, want 3 (%+v)", len(proxies), proxies)
	}
	for _, p := range proxies {
		if p.Address == "198.51.100.2:1080" {
			t.Fatalf("socks4 proxy should have been skipped: %+v", p)
		}
	}
}
