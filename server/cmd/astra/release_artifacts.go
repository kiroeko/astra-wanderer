//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type releaseArtifacts struct {
	ServerSHA256    string   `json:"server_sha256"`
	NativeSHA256    string   `json:"native_sha256"`
	ClientManifests []string `json:"client_manifests"`
}

func (h hostSettings) releaseContract() (string, error) {
	artifacts := h.ReleaseArtifacts
	if artifacts == nil {
		return h.Release, nil
	}
	if h.Release == "" || !backend.ValidReleaseDigest(artifacts.ServerSHA256) ||
		h.Role.AllowsRooms() && !backend.ValidReleaseDigest(artifacts.NativeSHA256) ||
		artifacts.NativeSHA256 != "" && !backend.ValidReleaseDigest(artifacts.NativeSHA256) {
		return "", errors.New("host.release_artifacts requires host.release and the SHA-256 hashes of its deployed binaries")
	}
	if n := len(artifacts.ClientManifests); n == 0 || n > 32 {
		return "", errors.New("host.release_artifacts.client_manifests must contain 1 to 32 client manifest SHA-256 hashes")
	}
	digests := slices.Clone(artifacts.ClientManifests)
	slices.Sort(digests)
	for i, digest := range digests {
		if !backend.ValidReleaseDigest(digest) || i > 0 && digest == digests[i-1] {
			return "", errors.New("host.release_artifacts.client_manifests requires distinct lowercase SHA-256 hashes")
		}
	}
	// Keep the same family contract on Windows and Linux. Each platform pins
	// its own binaries, while all participants agree on admitted client builds.
	return h.Release + "\n" + strings.Join(digests, "\n"), nil
}

func (s serveSettings) verifyReleaseArtifacts() (*backend.VerifiedRelease, error) {
	host, artifacts := s.Host, s.Host.ReleaseArtifacts
	if artifacts == nil {
		return nil, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate deployed Go server: %w", err)
	}
	if err := verifyArtifact(executable, artifacts.ServerSHA256); err != nil {
		return nil, fmt.Errorf("verify server release executable: %w", err)
	}
	verified := &backend.VerifiedRelease{ProtocolVersion: netcode.ProtocolVersion, Release: host.Release,
		ServerSHA256: artifacts.ServerSHA256, ClientManifests: artifacts.ClientManifests, Modes: s.roomFingerprints}
	if host.Role.AllowsRooms() {
		if err := verifyArtifact(host.nativeLibraryPath(), artifacts.NativeSHA256); err != nil {
			return nil, fmt.Errorf("verify server release native library: %w", err)
		}
		verified.NativeSHA256 = artifacts.NativeSHA256
	}
	return verified, nil
}

func verifyArtifact(path, expected string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("release artifact is not a regular file")
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != expected {
		return errors.New("SHA-256 does not match the deployment configuration")
	}
	return nil
}

func (h hostSettings) nativeLibraryPath() string {
	if h.DLL != "" {
		return h.DLL
	}
	return defaultNativeLibraryPath()
}
