//go:build windows && amd64

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/kiroeko/astra-wanderer/server/gameplay/farm"
	"github.com/kiroeko/astra-wanderer/server/native"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

func inspectReplay(args []string) error {
	flags := flag.NewFlagSet("replay", flag.ContinueOnError)
	path := flags.String("file", "", "room journal to verify")
	dll := flags.String("dll", defaultDLLPath(), "native rules library")
	frames := flags.String("ticks", "", "comma-separated frame ticks to display in the given order")
	legacy := flags.String("legacy-ruleset", "arena/v1", "rules for unlabelled journals")
	prefix := flags.Bool("allow-prefix", false, "accept a verified prefix of an interrupted recording")
	if err := flags.Parse(args); err != nil {
		return flagResult(err)
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("replay requires -file")
	}
	load := sync.OnceValues(func() (*native.Library, error) { return native.Load(*dll) })
	nativeWorld := func(create func(*native.Library, []byte) (netcode.World, error)) netcode.WorldFactory {
		return func(initial []byte) (netcode.World, error) {
			lib, err := load()
			if err != nil {
				return nil, err
			}
			return create(lib, initial)
		}
	}
	rules := netcode.ReplayRulesets{
		"arena/v1":               nativeWorld((*native.Library).ReplayArenaV1),
		"expedition/v1":          nativeWorld((*native.Library).ReplayExpeditionV1),
		native.ArenaRuleset:      nativeWorld((*native.Library).NewArena),
		native.ExpeditionRuleset: nativeWorld((*native.Library).NewExpedition),
		farm.ReplayRuleset:       farm.NewWorld,
	}
	if rules[*legacy] == nil {
		return fmt.Errorf("unknown legacy ruleset %q", *legacy)
	}
	rules[""] = rules[*legacy]
	file, err := os.Open(*path)
	if err != nil {
		return err
	}
	defer file.Close()
	encoder := json.NewEncoder(os.Stdout)
	if *frames == "" {
		report, err := rules.Verify(file, nil, *prefix)
		if err != nil {
			return err
		}
		return encoder.Encode(report)
	}
	views, err := netcode.BuildReplayViews(file, rules, "", *prefix)
	if err != nil {
		return err
	}
	defer views.Close()
	if report := views.Report(); !report.Complete {
		fmt.Fprintf(os.Stderr, "Interrupted recording, verified through tick %d.\n", report.LastTick)
	}
	for _, part := range strings.Split(*frames, ",") {
		n, err := strconv.ParseUint(strings.TrimSpace(part), 10, 64)
		if err != nil {
			return err
		}
		frame, err := views.FrameAt(netcode.Tick(n))
		if err != nil {
			return err
		}
		if err := encoder.Encode(struct {
			Tick  uint64
			Frame netcode.Frame
		}{n, frame}); err != nil {
			return err
		}
	}
	return nil
}
