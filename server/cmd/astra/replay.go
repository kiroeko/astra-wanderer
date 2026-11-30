//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/game/catalog"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func inspectReplay(args []string) error {
	flags := flag.NewFlagSet("replay", flag.ContinueOnError)
	path := flags.String("file", "", "room journal to verify")
	dll := flags.String("dll", defaultNativeLibraryPath(), "native rules library")
	frames := flags.String("ticks", "", "comma-separated frame ticks to display in the given order")
	prefix := flags.Bool("allow-prefix", false, "accept a verified prefix of an interrupted recording")
	if err := flags.Parse(args); err != nil {
		return flagResult(err)
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("replay requires -file")
	}
	rules := catalog.ReplayRulesets(*dll)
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
