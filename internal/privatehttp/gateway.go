// Package privatehttp carries standard HTTP on an authenticated libp2p stream.
package privatehttp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/agentanycast/agentanycast-node/internal/config"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/net/gostream"
	"github.com/multiformats/go-multiaddr"
)

// Protocol carries unmodified HTTP/1.1 requests and responses. Application
// protocols and authorization remain the responsibility of the two endpoints.
const Protocol = protocol.ID("/agentanycast/private-http/0.1.0")

const maxBody = 16 << 20

type Gateway struct {
	servers    []*http.Server
	transports []*http.Transport
}

type export struct {
	allowed map[peer.ID]struct{}
	config  config.HTTPExport
	handler http.Handler
}

type incoming struct {
	listener net.Listener
	server   *http.Server
}

// Start validates all routes and binds listeners before starting any server.
func Start(h host.Host, cfg config.PrivateHTTPConfig, logger *slog.Logger) (*Gateway, error) {
	g := &Gateway{}
	var listeners []incoming
	imports := make(map[string][]config.HTTPImport)
	var addresses []string
	for _, cfgImport := range cfg.Imports {
		if _, exists := imports[cfgImport.Listen]; !exists {
			addresses = append(addresses, cfgImport.Listen)
		}
		imports[cfgImport.Listen] = append(imports[cfgImport.Listen], cfgImport)
	}
	for _, address := range addresses {
		entry, transport, err := importListener(h, imports[address], logger)
		if err != nil {
			for _, open := range listeners {
				_ = open.listener.Close()
			}
			return nil, fmt.Errorf("private HTTP import %q: %w", address, err)
		}
		g.transports = append(g.transports, transport)
		listeners = append(listeners, entry)
	}
	if len(cfg.Exports) != 0 {
		entry, transport, err := exportListener(h, cfg.Exports, logger)
		if err != nil {
			for _, open := range listeners {
				_ = open.listener.Close()
			}
			return nil, fmt.Errorf("private HTTP exports: %w", err)
		}
		g.transports = append(g.transports, transport)
		listeners = append(listeners, entry)
	}
	for _, entry := range listeners {
		g.servers = append(g.servers, entry.server)
		go func() {
			if err := entry.server.Serve(entry.listener); !errors.Is(err, http.ErrServerClosed) {
				logger.Error("private HTTP listener stopped", "address", entry.listener.Addr().String(), "error", err)
			}
		}()
		logger.Info("private HTTP listener ready", "address", entry.listener.Addr().String())
	}
	return g, nil
}

func (g *Gateway) Close() {
	for _, server := range g.servers {
		_ = server.Close()
	}
	for _, transport := range g.transports {
		transport.CloseIdleConnections()
	}
}

func importListener(h host.Host, configs []config.HTTPImport, logger *slog.Logger) (incoming, *http.Transport, error) {
	cfg := configs[0]
	name, _, err := net.SplitHostPort(cfg.Listen)
	if err != nil || !net.ParseIP(name).IsLoopback() {
		return incoming{}, nil, errors.New("listen must use a literal loopback address and port")
	}
	address, err := multiaddr.NewMultiaddr(cfg.Peer)
	if err != nil {
		return incoming{}, nil, fmt.Errorf("peer must be a libp2p multiaddress: %w", err)
	}
	info, err := peer.AddrInfoFromP2pAddr(address)
	if err != nil || len(info.Addrs) == 0 || info.ID == h.ID() {
		return incoming{}, nil, errors.New("peer must name a remote peer and an explicit dial address")
	}

	transport := newTransport()
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		// Circuit-relay connections carry the same authenticated remote peer
		// identity. Opt in to using them when dialing this configured service.
		ctx = network.WithAllowLimitedConn(ctx, "private HTTP")
		if err := connect(ctx, h, *info); err != nil {
			logger.Warn("private HTTP peer connection failed", "peer", info.ID, "error", err)
			return nil, err
		}
		conn, err := gostream.Dial(ctx, h, info.ID, Protocol)
		if err != nil {
			logger.Warn("private HTTP peer stream failed", "peer", info.ID, "error", err)
		}
		return conn, err
	}
	routes := make(map[string]http.Handler, len(configs))
	for _, item := range configs {
		// An OAuth resource and its discovery metadata share an origin and
		// therefore must share the same pinned remote address.
		if item.Peer != cfg.Peer {
			return incoming{}, nil, errors.New("routes on one listener must use the same peer address")
		}
		if _, exists := routes[item.Path]; exists || !validPath(item.Path) {
			return incoming{}, nil, fmt.Errorf("duplicate or invalid route %q", item.Path)
		}
		routes[item.Path] = reverseProxy(&url.URL{Scheme: "http", Host: "peer", Path: item.Path}, transport, logger)
	}
	local, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return incoming{}, nil, err
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The local endpoint is intended for local CLI and SDK callers. Host
		// and Origin checks prevent a web page from reaching it via DNS rebinding.
		if r.Host != local.Addr().String() || r.Header.Get("Origin") != "" {
			http.Error(w, "private HTTP local caller required", http.StatusForbidden)
			return
		}
		proxy := routes[r.URL.Path]
		if proxy == nil {
			http.NotFound(w, r)
			return
		}
		if !accept(w, r, r.URL.Path) {
			return
		}
		proxy.ServeHTTP(w, r)
	})
	return incoming{local, newServer(handler)}, transport, nil
}

// connect retries transport setup only. No HTTP request bytes or credentials
// have been sent at this point, even if a relay was briefly unavailable.
func connect(ctx context.Context, h host.Host, info peer.AddrInfo) error {
	delay := 200 * time.Millisecond
	for {
		err := h.Connect(ctx, info)
		if err == nil {
			return nil
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("connect to configured peer: %w", err)
		case <-timer.C:
			delay = min(2*time.Second, 2*delay)
		}
	}
}

func exportListener(h host.Host, configs []config.HTTPExport, logger *slog.Logger) (incoming, *http.Transport, error) {
	transport := newTransport()
	routes := make(map[string]export, len(configs))
	for _, cfg := range configs {
		if _, exists := routes[cfg.Path]; exists || !validPath(cfg.Path) {
			return incoming{}, nil, fmt.Errorf("duplicate or invalid route %q", cfg.Path)
		}
		target, err := validateExport(cfg)
		if err != nil {
			return incoming{}, nil, err
		}
		allowed := make(map[peer.ID]struct{}, len(cfg.AllowedPeers))
		for _, subject := range cfg.AllowedPeers {
			id, err := peer.Decode(subject)
			if err != nil {
				return incoming{}, nil, fmt.Errorf("route %q: invalid allowed peer: %w", cfg.Path, err)
			}
			allowed[id] = struct{}{}
		}
		routes[cfg.Path] = export{allowed, cfg, reverseProxy(target, transport, logger)}
	}
	listener, err := gostream.Listen(h, Protocol)
	if err != nil {
		return incoming{}, nil, err
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// gostream exposes the authenticated peer as the socket's remote
		// address. HTTP headers from the request cannot replace that identity.
		id, err := peer.Decode(r.RemoteAddr)
		route := routes[r.URL.Path]
		_, allowed := route.allowed[id]
		if err == nil && route.config.GrantDir != "" {
			grant, readErr := ReadGrant(route.config, h.ID(), id)
			allowed = readErr == nil && grant.State == "active"
			if readErr != nil {
				logger.Warn("private HTTP grant unavailable", "route", route.config.Path, "error", readErr)
			}
		}
		if err != nil || !allowed {
			http.Error(w, "private HTTP route not allowed", http.StatusForbidden)
			return
		}
		if !accept(w, r, r.URL.Path) {
			return
		}
		route.handler.ServeHTTP(w, r)
	})
	return incoming{listener, newServer(handler)}, transport, nil
}

func validPath(value string) bool {
	return strings.HasPrefix(value, "/") && path.Clean(value) == value &&
		(&url.URL{Path: value}).EscapedPath() == value
}

func accept(w http.ResponseWriter, r *http.Request, expectedPath string) bool {
	if r.URL.IsAbs() || r.URL.Host != "" || r.URL.EscapedPath() != expectedPath {
		http.NotFound(w, r)
		return false
	}
	if r.Header.Get("Upgrade") != "" {
		http.Error(w, "private HTTP does not support upgrades", http.StatusBadRequest)
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodDelete:
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	if r.ContentLength > maxBody {
		http.Error(w, "private HTTP request is too large", http.StatusRequestEntityTooLarge)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	return true
}

func newTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.DisableKeepAlives = true
	transport.ResponseHeaderTimeout = 90 * time.Second
	return transport
}

func newServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, IdleTimeout: 15 * time.Second,
		MaxHeaderBytes: 64 << 10,
	}
}

func reverseProxy(upstream *url.URL, transport http.RoundTripper, logger *slog.Logger) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = upstream.Scheme
			r.Out.URL.Host = upstream.Host
			r.Out.URL.Path = upstream.Path
			r.Out.URL.RawPath = ""
			r.Out.Host = upstream.Host
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			logger.Warn("private HTTP forwarding failed", "route", r.URL.Path)
			http.Error(w, "private HTTP upstream unavailable", http.StatusBadGateway)
		},
	}
}
