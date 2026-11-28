//go:build windows && amd64

package gns

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type Endpoint struct {
	lib    *Library
	handle uintptr
	port   uint16
	buffer []byte
}

type networkEvent struct {
	kind       netcode.EventKind
	connection netcode.Connection
	size       uint32
	detail     int32
}

func bit(value bool) uintptr {
	if value {
		return 1
	}
	return 0
}

// Listen opens a UDP endpoint. Use an explicit allowDirectIP flag for trusted
// direct-IP development connections that lack authenticated peer certificates.
func (lib *Library) Listen(address string, capacity int, allowDirectIP bool) (*Endpoint, error) {
	if capacity < 1 || capacity > 4096 {
		return nil, errors.New("invalid UDP connection capacity")
	}
	bind, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, err
	}
	if bind.Port() != 0 {
		return lib.listenOn(address, capacity, allowDirectIP)
	}
	// GNS requires an explicit port. Ask Windows for a free port, and retry
	// if another listener takes it before GNS binds.
	for range 5 {
		probe, probeErr := net.ListenUDP("udp", net.UDPAddrFromAddrPort(bind))
		if probeErr != nil {
			return nil, probeErr
		}
		port := probe.LocalAddr().(*net.UDPAddr).AddrPort().Port()
		probe.Close()
		var ep *Endpoint
		ep, err = lib.listenOn(netip.AddrPortFrom(bind.Addr(), port).String(), capacity, allowDirectIP)
		if err == nil {
			return ep, nil
		}
	}
	return nil, err
}

func (lib *Library) listenOn(address string, capacity int, allowDirectIP bool) (*Endpoint, error) {
	addr, err := syscall.BytePtrFromString(address)
	if err != nil {
		return nil, err
	}
	ep := &Endpoint{lib: lib, buffer: make([]byte, netcode.MaxPacketBytes)}
	status, _, _ := lib.listen.Call(uintptr(unsafe.Pointer(addr)), uintptr(capacity), bit(allowDirectIP),
		uintptr(unsafe.Pointer(&ep.handle)), uintptr(unsafe.Pointer(&ep.port)))
	if int32(status) != 1 {
		return nil, fmt.Errorf("listen on %s: native status %d", address, int32(status))
	}
	return ep, nil
}

func (lib *Library) Dial(address string, allowDirectIP bool) (*Endpoint, netcode.Connection, error) {
	addr, err := syscall.BytePtrFromString(address)
	if err != nil {
		return nil, 0, err
	}
	ep := &Endpoint{lib: lib, buffer: make([]byte, netcode.MaxPacketBytes)}
	var connection netcode.Connection
	status, _, _ := lib.connect.Call(uintptr(unsafe.Pointer(addr)), bit(allowDirectIP),
		uintptr(unsafe.Pointer(&ep.handle)), uintptr(unsafe.Pointer(&connection)))
	if int32(status) != 1 {
		return nil, 0, fmt.Errorf("connect to %s: native status %d", address, int32(status))
	}
	return ep, connection, nil
}

func (ep *Endpoint) Port() uint16 { return ep.port }

func (ep *Endpoint) Pump() error {
	if ep.handle == 0 {
		return errors.New("UDP endpoint is closed")
	}
	ep.lib.pump.Call()
	return nil
}

func (ep *Endpoint) Read() (netcode.TransportEvent, bool, error) {
	var event networkEvent
	status, _, _ := ep.lib.read.Call(ep.handle, uintptr(unsafe.Pointer(&event)),
		uintptr(unsafe.Pointer(unsafe.SliceData(ep.buffer))), uintptr(len(ep.buffer)))
	if int32(status) < 0 {
		return netcode.TransportEvent{}, false, fmt.Errorf("read UDP endpoint: native status %d", int32(status))
	}
	if status == 0 {
		return netcode.TransportEvent{}, false, nil
	}
	received := netcode.TransportEvent{Kind: event.kind, Connection: event.connection, Data: ep.buffer[:event.size:event.size]}
	switch event.kind {
	case netcode.Disconnected:
		received.Reason = event.detail
	case netcode.Message:
		received.Unreliable = event.detail == 1
	}
	return received, true, nil
}

func (ep *Endpoint) Send(connection netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	status, _, _ := ep.lib.send.Call(ep.handle, uintptr(connection), uintptr(unsafe.Pointer(unsafe.SliceData(data))),
		uintptr(len(data)), bit(bool(delivery)))
	if int32(status) < 0 {
		return false, fmt.Errorf("send on connection %d: native status %d", connection, int32(status))
	}
	return status == 1, nil
}

func (ep *Endpoint) Disconnect(connection netcode.Connection, linger bool) {
	ep.lib.closeConn.Call(ep.handle, uintptr(connection), bit(linger))
}

func (ep *Endpoint) Close() error {
	if ep.handle != 0 {
		ep.lib.destroy.Call(ep.handle)
		ep.handle = 0
	}
	return nil
}

func (lib *Library) SetTestConditions(lagMillis, jitterMillis, lossBasisPoints uint32) error {
	status, _, _ := lib.conditions.Call(uintptr(lagMillis), uintptr(jitterMillis), uintptr(lossBasisPoints))
	if int32(status) != 1 {
		return fmt.Errorf("set UDP test conditions: native status %d", int32(status))
	}
	return nil
}
