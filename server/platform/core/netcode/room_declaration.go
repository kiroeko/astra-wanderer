package netcode

import (
	"fmt"
	"slices"
)

// CloneDefinition gives another owner independent room declaration data.
// Schema internals are immutable. Callbacks and live I/O handles stay shared.
func (o RoomOptions) CloneDefinition() RoomOptions {
	o.Initial = slices.Clone(o.Initial)
	o.StateSchemas = slices.Clone(o.StateSchemas)
	for i, schema := range o.StateSchemas {
		if schema != nil {
			isolated := *schema
			o.StateSchemas[i] = &isolated
		}
	}
	o.StateGraphs = slices.Clone(o.StateGraphs)
	for i, graph := range o.StateGraphs {
		if graph != nil {
			isolated := *graph
			o.StateGraphs[i] = &isolated
		}
	}
	o.SignalNames = slices.Clone(o.SignalNames)
	o.Actions = slices.Clone(o.Actions)
	for i := range o.Actions {
		o.Actions[i].PayloadBytes = slices.Clone(o.Actions[i].PayloadBytes)
	}
	o.Plugins = slices.Clone(o.Plugins)
	if len(o.Plugins) != 0 {
		clones := make(map[*RoomPlugin]*RoomPlugin)
		for i, plugin := range o.Plugins {
			o.Plugins[i] = clonePlugin(plugin, clones)
		}
	}
	if o.Recovery != nil {
		recovery := *o.Recovery
		recovery.Checkpoint = slices.Clone(recovery.Checkpoint)
		o.Recovery = &recovery
	}
	return o
}

func clonePlugin(plugin *RoomPlugin, clones map[*RoomPlugin]*RoomPlugin) *RoomPlugin {
	if plugin == nil {
		return nil
	}
	if copy := clones[plugin]; copy != nil {
		return copy
	}
	copy := *plugin
	clones[plugin] = &copy
	copy.Dependencies = slices.Clone(plugin.Dependencies)
	for i, dependency := range copy.Dependencies {
		copy.Dependencies[i] = clonePlugin(dependency, clones)
	}
	return &copy
}

// ValidateContract checks the declarations needed by a room before a world or
// transport is constructed. Instance-local plugins and recovery are validated
// when the room starts.
func (o RoomOptions) ValidateContract() error {
	if o.EndWhenVacant && o.Recovery != nil {
		return fmt.Errorf("room recovery requires retaining a vacant instance")
	}
	if _, err := stateContracts(o.StateSchemas, o.StateGraphs); err != nil {
		return err
	}
	if _, err := registeredActions(o.Actions); err != nil {
		return err
	}
	_, err := newSignalQueue(o.SignalNames)
	return err
}
