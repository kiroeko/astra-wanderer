//go:build (amd64 || arm64) && cgo

package nativeabi

/*
#cgo LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

static void *open_module(const char *path, char **diagnostic) {
	void *module = dlopen(path, RTLD_NOW | RTLD_LOCAL);
	if (!module) {
		const char *message = dlerror();
		if (message) *diagnostic = strdup(message);
	}
	return module;
}

static void *find_symbol(void *module, const char *name) {
	return dlsym(module, name);
}

static uint32_t read_uint32(void *symbol) {
	return ((uint32_t (*)(void))symbol)();
}
*/
import "C"

import (
	"fmt"
	"strings"
	"unsafe"
)

type Procedure = unsafe.Pointer

type dynamicModule struct{ handle unsafe.Pointer }

func openModule(path string) (dynamicModule, error) {
	if strings.ContainsRune(path, 0) {
		return dynamicModule{}, fmt.Errorf("native library path contains NUL")
	}
	input := C.CString(path)
	defer C.free(unsafe.Pointer(input))
	var diagnostic *C.char
	handle := C.open_module(input, &diagnostic)
	if handle == nil {
		defer C.free(unsafe.Pointer(diagnostic))
		return dynamicModule{}, fmt.Errorf("open native library %q: %s", path, C.GoString(diagnostic))
	}
	return dynamicModule{handle}, nil
}

func (m dynamicModule) find(name string) (Procedure, error) {
	input := C.CString(name)
	defer C.free(unsafe.Pointer(input))
	procedure := C.find_symbol(m.handle, input)
	if procedure == nil {
		return nil, fmt.Errorf("native library is missing symbol %q", name)
	}
	return procedure, nil
}

func (m dynamicModule) close() { C.dlclose(m.handle) }

func ReadUint32(procedure Procedure) uint32 { return uint32(C.read_uint32(procedure)) }
