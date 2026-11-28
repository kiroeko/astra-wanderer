//go:build windows && amd64

// Package gns connects the room transport to GameNetworkingSockets on Windows.
package gns

import (
	"fmt"
	"path/filepath"
	"syscall"
)

type Library struct {
	listen, connect, destroy, pump, read, send, closeConn, conditions *syscall.LazyProc
	certificateRequest, setCertificate, clearCredentials              *syscall.LazyProc
}

// Load checks the transport ABI before any endpoint or credential is created.
func Load(path string) (*Library, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dll := syscall.NewLazyDLL(path)
	if err := dll.Load(); err != nil {
		return nil, err
	}
	lib := &Library{
		listen: dll.NewProc("astra_net_listen"), connect: dll.NewProc("astra_net_connect"),
		destroy: dll.NewProc("astra_net_destroy"), pump: dll.NewProc("astra_net_pump"),
		read: dll.NewProc("astra_net_read"), send: dll.NewProc("astra_net_send"), closeConn: dll.NewProc("astra_net_close"),
		conditions:         dll.NewProc("astra_net_test_conditions"),
		certificateRequest: dll.NewProc("astra_net_certificate_request"),
		setCertificate:     dll.NewProc("astra_net_set_certificate"),
		clearCredentials:   dll.NewProc("astra_net_clear_credentials"),
	}
	abi := dll.NewProc("astra_net_abi_version")
	for _, proc := range []*syscall.LazyProc{
		abi, lib.listen, lib.connect, lib.destroy, lib.pump, lib.read, lib.send, lib.closeConn, lib.conditions,
		lib.certificateRequest, lib.setCertificate, lib.clearCredentials,
	} {
		if err := proc.Find(); err != nil {
			return nil, err
		}
	}
	version, _, _ := abi.Call()
	if uint32(version) != 1 {
		return nil, fmt.Errorf("GNS transport ABI %d, expected 1", uint32(version))
	}
	return lib, nil
}
