package client

import (
	"slices"
	"testing"
)

func TestPublicAddresses(t *testing.T) {
	for address, public := range map[string]bool{
		"93.184.216.34":         true,
		"8.8.8.8":               true,
		"2606:4700::1111":       true,
		"10.1.2.3":              false,
		"172.16.0.1":            false,
		"192.168.1.1":           false,
		"127.0.0.1":             false,
		"169.254.169.254":       false,
		"100.64.0.1":            false,
		"0.0.0.0":               false,
		"224.0.0.1":             false,
		"240.0.0.1":             false,
		"198.18.0.1":            false,
		"::1":                   false,
		"fe80::1":               false,
		"fd12::1":               false,
		"ff02::1":               false,
		"2001:db8::1":           false,
		"2002:c000:204::1":      false,
		"2001:0:4136:e378::1":   false,
		"::ffff:10.0.0.1":       false,
		"::ffff:93.184.216.34":  true,
		"64:ff9b::a00:1":        false,
		"64:ff9b::5db8:d822":    true,
		"[::1]":                 false,
		"not an address":        false,
		"fe80::1%en0":           false,
		"64:ff9b:1::1":          false,
		"fec0::1":               false,
		"::a00:1":               false,
		"192.0.2.1":             false,
		"203.0.113.7":           false,
		"198.51.100.1":          false,
		"2606:4700:4700::1111":  true,
		"1.1.1.1":               true,
		"255.255.255.255":       false,
		"192.0.0.8":             false,
		"100::1":                false,
		"2001:2::1":             false,
		"2a00:1450:4001::200e":  true,
		"::":                    false,
		"0:0:0:0:0:ffff:7f00:1": false,
	} {
		if got := isPublicAddress(address); got != public {
			t.Errorf("isPublicAddress(%q) = %v, want %v", address, got, public)
		}
	}
}

func TestMetadataURLCandidates(t *testing.T) {
	root, _ := metadataURLs("https://auth.example.com")
	if !slices.Equal(root, []string{
		"https://auth.example.com/.well-known/oauth-authorization-server",
		"https://auth.example.com/.well-known/openid-configuration",
	}) {
		t.Fatalf("unexpected root candidates %v", root)
	}

	pathed, _ := metadataURLs("https://auth.example.com:8443/tenant/")
	if !slices.Equal(pathed, []string{
		"https://auth.example.com:8443/.well-known/oauth-authorization-server/tenant",
		"https://auth.example.com:8443/.well-known/openid-configuration/tenant",
		"https://auth.example.com:8443/tenant/.well-known/openid-configuration",
	}) {
		t.Fatalf("unexpected path candidates %v", pathed)
	}

	if _, err := metadataURLs("not a url"); err == nil {
		t.Fatal("expected a parse error")
	}
}

func TestWellKnownInsertsTheLocationBeforeThePath(t *testing.T) {
	for target, want := range map[string]string{
		"https://mcp.example.com/mcp":   "https://mcp.example.com/.well-known/oauth-protected-resource/mcp",
		"https://mcp.example.com":       "https://mcp.example.com/.well-known/oauth-protected-resource",
		"http://localhost:8000/a/b":     "http://localhost:8000/.well-known/oauth-protected-resource/a/b",
		"https://[::1]:9000/mcp?x=1#y":  "https://[::1]:9000/.well-known/oauth-protected-resource/mcp",
		"https://mcp.example.com/mcp/":  "https://mcp.example.com/.well-known/oauth-protected-resource/mcp/",
		"https://mcp.example.com/a%20b": "https://mcp.example.com/.well-known/oauth-protected-resource/a%20b",
	} {
		if got, _ := wellKnown(target, "oauth-protected-resource"); got != want {
			t.Errorf("wellKnown(%q) = %q, want %q", target, got, want)
		}
	}
}

func TestRequireSecureAllowsHTTPOnlyOnLocalhost(t *testing.T) {
	for target, allowed := range map[string]bool{
		"https://auth.example.com":  true,
		"http://localhost:8000":     true,
		"http://127.0.0.1:9000/x":   true,
		"http://[::1]/token":        true,
		"http://auth.example.com":   false,
		"ftp://auth.example.com":    false,
		"http://localhost.evil.com": false,
	} {
		if err := requireSecure(target); (err == nil) != allowed {
			t.Errorf("requireSecure(%q) = %v, want allowed %v", target, err, allowed)
		}
	}
}

func TestPatternsMatchLikeStrIs(t *testing.T) {
	for _, test := range []struct {
		patterns []string
		value    string
		want     bool
	}{
		{[]string{"github-*"}, "github-search", true},
		{[]string{"github-*"}, "gitlab-search", false},
		{[]string{"*"}, "anything", true},
		{[]string{"a.b"}, "aXb", false},
		{[]string{"exact"}, "exact", true},
		{[]string{"*-issue*"}, "create-issue-comment", true},
		{[]string{"Case"}, "case", false},
		{nil, "x", false},
		{[]string{"multi*"}, "multi\nline", true},
	} {
		if got := matchesAny(test.patterns, test.value); got != test.want {
			t.Errorf("matchesAny(%v, %q) = %v, want %v", test.patterns, test.value, got, test.want)
		}
	}
}

func TestPreferredVersionsAreTheNewestInCommon(t *testing.T) {
	if version, ok := preferredFrom([]string{"2025-06-18", "2026-07-28"}); !ok || version != "2026-07-28" {
		t.Fatalf("unexpected %s", version)
	}
	if version, ok := preferredFrom([]string{"2024-11-05", "2025-06-18"}); !ok || version != "2025-06-18" {
		t.Fatalf("unexpected %s", version)
	}
	if _, ok := preferredFrom([]string{"2024-11-05"}); ok {
		t.Fatal("expected no version in common")
	}
}

func TestLocalNames(t *testing.T) {
	for host, local := range map[string]bool{
		"app.test": true, "printer.local": true, "db.internal": true, "x.localhost": true,
		"localhost": true, "example.com": false, "test.example.com": false,
	} {
		if got := isLocalName(host); got != local {
			t.Errorf("isLocalName(%q) = %v, want %v", host, got, local)
		}
	}
}
