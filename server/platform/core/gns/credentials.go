//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package gns

import (
	"fmt"
	"syscall"
)

func (lib *Library) CertificateRequest() ([]byte, error) {
	buffer := make([]byte, 4096)
	var length uint32
	status := lib.certificateRequestNative(buffer, &length)
	if status != 1 || length == 0 || length > uint32(len(buffer)) {
		return nil, fmt.Errorf("create GNS certificate request: native status %d", status)
	}
	return buffer[:length], nil
}

func (lib *Library) SetCertificate(authority string, certificate []byte) error {
	root, err := syscall.BytePtrFromString(authority)
	if err != nil || len(certificate) == 0 || len(certificate) > 4096 {
		return fmt.Errorf("invalid GNS credential bundle")
	}
	status := lib.setCertificateNative(root, certificate)
	if status != 1 {
		return fmt.Errorf("install GNS certificate: native status %d", status)
	}
	return nil
}

func (lib *Library) ClearCredentials() error {
	status := lib.clearCredentialsNative()
	if status != 1 {
		return fmt.Errorf("clear GNS credentials: native status %d", status)
	}
	return nil
}
