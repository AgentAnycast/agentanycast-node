package privatehttp

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentanycast/agentanycast-node/internal/config"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestGrantScopeAndExpiry(t *testing.T) {
	cfg := config.HTTPExport{Path: "/a2a", Upstream: "http://127.0.0.1:9000/rpc", GrantDir: filepath.Join(t.TempDir(), "grants")}
	check := func(c config.HTTPExport, owner, caller peer.ID, state string) {
		t.Helper()
		grant, err := ReadGrant(c, owner, caller)
		if err != nil || grant.State != state {
			t.Fatalf("expected %s, got %+v (%v)", state, grant, err)
		}
	}
	check(cfg, "owner", "client", "absent")
	if _, err := UpdateGrant(cfg, "owner", "client", time.Hour); err != nil {
		t.Fatal(err)
	}
	check(cfg, "owner", "client", "active")
	check(cfg, "other", "client", "absent")
	check(cfg, "owner", "other", "absent")
	alternate := cfg
	alternate.Path = "/other"
	check(alternate, "owner", "client", "absent")
	alternate = cfg
	alternate.Upstream = "http://127.0.0.1:9000/different"
	check(alternate, "owner", "client", "upstream_changed")
	if _, err := UpdateGrant(alternate, "owner", "client", 0); err != nil {
		t.Fatal(err)
	}
	check(cfg, "owner", "client", "absent")
	if _, err := UpdateGrant(cfg, "owner", "client", time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	check(cfg, "owner", "client", "expired")
}

func TestGrantFailsClosed(t *testing.T) {
	cfg := config.HTTPExport{Path: "/mcp", Upstream: "http://127.0.0.1:9000/rpc", GrantDir: filepath.Join(t.TempDir(), "grants")}
	for _, bad := range []config.HTTPExport{
		{Path: cfg.Path, Upstream: cfg.Upstream, AllowedPeers: []string{"client"}, GrantDir: cfg.GrantDir},
		{Path: cfg.Path, Upstream: cfg.Upstream, GrantDir: "relative"},
		{Path: cfg.Path, Upstream: "http://example.com:9000/rpc", GrantDir: cfg.GrantDir},
	} {
		if _, err := validateExport(bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if _, err := UpdateGrant(cfg, "owner", "client", time.Hour); err != nil {
		t.Fatal(err)
	}
	original, _ := grantPath(cfg, "owner", "client")
	raw, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := grantPath(cfg, "owner", "other")
	for _, data := range [][]byte{raw, []byte("broken"), make([]byte, 17000)} {
		if err = os.WriteFile(other, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = ReadGrant(cfg, "owner", "other"); err == nil {
			t.Fatal("foreign or malformed grant admitted")
		}
	}
	if err = os.Chmod(cfg.GrantDir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = ReadGrant(cfg, "owner", "client"); err == nil {
		t.Fatal("public grants directory admitted")
	}
}
