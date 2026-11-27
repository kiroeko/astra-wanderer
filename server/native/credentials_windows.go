//go:build windows && amd64

package native

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

func (lib *Library) CertificateRequest() ([]byte, error) {
	if err := lib.certificateRequest.Find(); err != nil {
		return nil, err
	}
	buffer := make([]byte, 4096)
	var length uint32
	status, _, _ := lib.certificateRequest.Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)),
		uintptr(unsafe.Pointer(&length)))
	runtime.KeepAlive(buffer)
	if int32(status) != 1 || length == 0 || length > uint32(len(buffer)) {
		return nil, fmt.Errorf("create GNS certificate request: native status %d", int32(status))
	}
	return buffer[:length], nil
}

func (lib *Library) SetCertificate(authority string, certificate []byte) error {
	if err := lib.setCertificate.Find(); err != nil {
		return err
	}
	root, err := syscall.BytePtrFromString(authority)
	if err != nil || len(certificate) == 0 || len(certificate) > 4096 {
		return fmt.Errorf("invalid GNS credential bundle")
	}
	status, _, _ := lib.setCertificate.Call(uintptr(unsafe.Pointer(root)), uintptr(unsafe.Pointer(&certificate[0])), uintptr(len(certificate)))
	runtime.KeepAlive(root)
	runtime.KeepAlive(certificate)
	if int32(status) != 1 {
		return fmt.Errorf("install GNS certificate: native status %d", int32(status))
	}
	return nil
}

func (lib *Library) ClearCredentials() error {
	if err := lib.clearCredentials.Find(); err != nil {
		return err
	}
	status, _, _ := lib.clearCredentials.Call()
	if int32(status) != 1 {
		return fmt.Errorf("clear GNS credentials: native status %d", int32(status))
	}
	return nil
}
