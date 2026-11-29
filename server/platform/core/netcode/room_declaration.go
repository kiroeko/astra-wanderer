package netcode

// ValidateContract checks the declarations needed by a room before a world or
// transport is constructed. Instance-local plugins and recovery are validated
// when the room starts.
func (o RoomOptions) ValidateContract() error {
	if _, err := stateContracts(o.StateSchemas, o.StateGraphs); err != nil {
		return err
	}
	if _, err := registeredActions(o.Actions); err != nil {
		return err
	}
	_, err := newSignalQueue(o.SignalNames)
	return err
}
