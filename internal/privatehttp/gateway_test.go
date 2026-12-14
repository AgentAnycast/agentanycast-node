package privatehttp

import (
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/agentanycast/agentanycast-node/internal/config"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/net/mock"
)

func TestImportOriginRejectsConflictingRoutes(t *testing.T) {
	network := mocknet.New()
	defer network.Close()
	caller, err := network.GenPeer()
	if err != nil {
		t.Fatal(err)
	}
	owner, err := network.GenPeer()
	if err != nil {
		t.Fatal(err)
	}
	addresses, err := peer.AddrInfoToP2pAddrs(&peer.AddrInfo{ID: owner.ID(), Addrs: owner.Addrs()})
	if err != nil || len(addresses) == 0 {
		t.Fatalf("generate remote address: %v", err)
	}
	other, err := network.GenPeer()
	if err != nil {
		t.Fatal(err)
	}
	otherAddresses, err := peer.AddrInfoToP2pAddrs(&peer.AddrInfo{ID: other.ID(), Addrs: other.Addrs()})
	if err != nil || len(otherAddresses) == 0 {
		t.Fatalf("generate unrelated remote address: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		name, path, peer, message string
	}{
		{"duplicate path", "/mcp", addresses[0].String(), "duplicate or invalid route"},
		{"different peer", "/metadata", otherAddresses[0].String(), "same peer address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reservation, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := reservation.Addr().String()
			reservation.Close()
			gateway, err := Start(caller, config.PrivateHTTPConfig{Imports: []config.HTTPImport{
				{Listen: address, Path: "/mcp", Peer: addresses[0].String()},
				{Listen: address, Path: tc.path, Peer: tc.peer},
			}}, logger)
			if err == nil {
				gateway.Close()
				t.Fatal("conflicting routes were accepted")
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatal(err)
			}
			listener, err := net.Listen("tcp", address)
			if err != nil {
				t.Fatalf("failed configuration left the origin bound: %v", err)
			}
			listener.Close()
		})
	}
}
