//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

// Package gns connects room transport to GameNetworkingSockets.
package gns

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/core/nativeabi"
)

type Library struct {
	listen, connect, destroy, pump, read, send, closeConn, conditions nativeabi.Procedure
	certificateRequest, setCertificate, clearCredentials              nativeabi.Procedure
	configureLanes, sendLane, laneStatus                              nativeabi.Procedure
}

// Load checks the transport ABI before any endpoint or credential is created.
func Load(path string) (*Library, error) {
	lib := &Library{}
	var abi nativeabi.Procedure
	release, err := nativeabi.Load(path, []nativeabi.Binding{
		{Name: "astra_net_abi_version", Destination: &abi},
		{Name: "astra_net_listen", Destination: &lib.listen},
		{Name: "astra_net_connect", Destination: &lib.connect},
		{Name: "astra_net_destroy", Destination: &lib.destroy},
		{Name: "astra_net_pump", Destination: &lib.pump},
		{Name: "astra_net_read", Destination: &lib.read},
		{Name: "astra_net_send", Destination: &lib.send},
		{Name: "astra_net_configure_lanes", Destination: &lib.configureLanes},
		{Name: "astra_net_send_lane", Destination: &lib.sendLane},
		{Name: "astra_net_lane_status", Destination: &lib.laneStatus},
		{Name: "astra_net_close", Destination: &lib.closeConn},
		{Name: "astra_net_test_conditions", Destination: &lib.conditions},
		{Name: "astra_net_certificate_request", Destination: &lib.certificateRequest},
		{Name: "astra_net_set_certificate", Destination: &lib.setCertificate},
		{Name: "astra_net_clear_credentials", Destination: &lib.clearCredentials},
	})
	if err != nil {
		return nil, err
	}
	if version := nativeabi.ReadUint32(abi); version != 1 {
		release()
		return nil, fmt.Errorf("GNS transport ABI %d, expected 1", version)
	}
	return lib, nil
}
