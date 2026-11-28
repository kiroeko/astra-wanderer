package backend

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

func authClientAddress(r *http.Request, trusted []netip.Prefix) string {
	address, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		address = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	peer = peer.WithZone("").Unmap()
	if !trustedProxy(peer, trusted) {
		return peer.String()
	}
	// Traverse only through explicitly trusted hops, starting at the socket.
	// Addresses to the left of the first client may have been supplied by it.
	client := peer
	for _, header := range slices.Backward(r.Header.Values("X-Forwarded-For")) {
		for _, hop := range slices.Backward(strings.Split(header, ",")) {
			addr, err := netip.ParseAddr(strings.TrimSpace(hop))
			if err != nil || addr.Zone() != "" {
				return peer.String()
			}
			client = addr.Unmap()
			if !trustedProxy(client, trusted) {
				return client.String()
			}
		}
	}
	return client.String()
}

func trustedProxy(addr netip.Addr, networks []netip.Prefix) bool {
	return slices.ContainsFunc(networks, func(prefix netip.Prefix) bool { return prefix.Contains(addr) })
}
