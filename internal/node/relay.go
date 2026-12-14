package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	"github.com/multiformats/go-multiaddr"
)

func reservationRelays(cfg HostConfig) ([]peer.AddrInfo, error) {
	if len(cfg.RelayReservations) != 0 && !cfg.EnableRelayClient {
		return nil, errors.New("relay_reservations requires enable_relay_client")
	}
	relays := make([]multiaddr.Multiaddr, 0, len(cfg.RelayReservations))
	for _, configured := range cfg.RelayReservations {
		address, err := multiaddr.NewMultiaddr(configured)
		if err != nil {
			return nil, fmt.Errorf("invalid reservation relay %q: %w", configured, err)
		}
		if _, err := address.ValueForProtocol(multiaddr.P_CIRCUIT); err == nil {
			return nil, errors.New("reservation relays require a direct address")
		}
		if info, err := peer.AddrInfoFromP2pAddr(address); err != nil || len(info.Addrs) == 0 {
			return nil, errors.New("reservation relay must include a peer ID and explicit dial address")
		}
		relays = append(relays, address)
	}
	return peer.AddrInfosFromP2pAddrs(relays...)
}

// keepReservation refreshes before expiry and retries when the authenticated
// relay connection drops. The caller uses the configured circuit multiaddress.
func (h *Host) keepReservation(ctx context.Context, relay peer.AddrInfo) {
	disconnected := make(chan struct{}, 1)
	notifier := &network.NotifyBundle{DisconnectedF: func(n network.Network, c network.Conn) {
		if c.RemotePeer() == relay.ID && n.Connectedness(relay.ID) == network.NotConnected {
			select {
			case disconnected <- struct{}{}:
			default:
			}
		}
	}}
	h.Network().Notify(notifier)
	defer h.Network().StopNotify(notifier)

	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		reservation, err := client.Reserve(attempt, h, relay)
		cancel()
		delay := 5 * time.Second
		if err != nil {
			if ctx.Err() == nil {
				h.logger.Warn("relay reservation failed", "peer", relay.ID, "error", err)
			}
		} else {
			remaining := time.Until(reservation.Expiration)
			delay = max(time.Second, remaining-min(time.Minute, remaining/5))
			h.logger.Info("relay reserved", "peer", relay.ID, "expires", reservation.Expiration,
				"circuit_limit", reservation.LimitDuration, "byte_limit", reservation.LimitData)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-disconnected:
		}
		timer.Stop()
	}
}
