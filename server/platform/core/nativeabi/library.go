//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

// Package nativeabi resolves the process-wide native bridge ABI.
package nativeabi

import "path/filepath"

type Binding struct {
	Name        string
	Destination *Procedure
}

// Load resolves the complete required symbol set. The returned function
// releases a rejected library before an ABI check succeeds. Accepted bridge
// libraries remain loaded for the lifetime of the process.
func Load(path string, bindings []Binding) (release func(), err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	module, err := openModule(path)
	if err != nil {
		return nil, err
	}
	for _, binding := range bindings {
		procedure, err := module.find(binding.Name)
		if err != nil {
			module.close()
			return nil, err
		}
		*binding.Destination = procedure
	}
	return module.close, nil
}
