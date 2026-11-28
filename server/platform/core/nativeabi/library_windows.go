//go:build amd64

package nativeabi

import "syscall"

type Procedure = *syscall.Proc

type dynamicModule struct{ dll *syscall.DLL }

func openModule(path string) (dynamicModule, error) {
	dll, err := syscall.LoadDLL(path)
	return dynamicModule{dll}, err
}

func (m dynamicModule) find(name string) (Procedure, error) { return m.dll.FindProc(name) }
func (m dynamicModule) close()                              { _ = m.dll.Release() }

func ReadUint32(procedure Procedure) uint32 {
	value, _, _ := procedure.Call()
	return uint32(value)
}
