//go:build !windows && !linux

package hoststats

func readResources() sample { return sample{} }
