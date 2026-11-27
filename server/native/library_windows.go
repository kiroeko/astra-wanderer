//go:build windows && amd64

// Package native connects the Go room to the Windows C ABI and UDP transport.
package native

import (
	"fmt"
	"path/filepath"
	"syscall"
)

type Library struct {
	listen, connect, destroy, pump, read, send, closeConn, conditions      *syscall.LazyProc
	certificateRequest, setCertificate, clearCredentials                   *syscall.LazyProc
	arenaCreate, arenaDestroy, arenaSetPlayer, arenaState, arenaStep       *syscall.LazyProc
	arenaSpawn                                                             *syscall.LazyProc
	expeditionCreate, expeditionSetPlayer, expeditionState, expeditionStep *syscall.LazyProc
	expeditionCreateMap                                                    *syscall.LazyProc
	tickRate                                                               *syscall.LazyProc
}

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
		arenaCreate:        dll.NewProc("astra_arena_create"), arenaDestroy: dll.NewProc("astra_arena_destroy"),
		arenaSetPlayer: dll.NewProc("astra_arena_set_player"),
		arenaSpawn:     dll.NewProc("astra_arena_spawn_player"),
		arenaState:     dll.NewProc("astra_arena_state"), arenaStep: dll.NewProc("astra_arena_step_players"),
		expeditionCreate: dll.NewProc("astra_expedition_create"), expeditionSetPlayer: dll.NewProc("astra_expedition_set_player"),
		expeditionCreateMap: dll.NewProc("astra_expedition_create_map"),
		expeditionState:     dll.NewProc("astra_expedition_state"), expeditionStep: dll.NewProc("astra_expedition_step"),
		tickRate: dll.NewProc("astra_sim_tick_rate"),
	}
	abi := dll.NewProc("astra_abi_version")
	for _, proc := range []*syscall.LazyProc{
		abi, lib.listen, lib.connect, lib.destroy, lib.pump, lib.read, lib.send, lib.closeConn, lib.conditions,
		lib.arenaCreate, lib.arenaDestroy, lib.arenaSetPlayer, lib.arenaSpawn, lib.arenaState, lib.arenaStep, lib.tickRate,
		lib.expeditionCreate, lib.expeditionCreateMap, lib.expeditionSetPlayer, lib.expeditionState, lib.expeditionStep,
	} {
		if err := proc.Find(); err != nil {
			return nil, err
		}
	}
	version, _, _ := abi.Call()
	if uint32(version) != 1 {
		return nil, fmt.Errorf("astra native ABI %d, expected 1", uint32(version))
	}
	return lib, nil
}
