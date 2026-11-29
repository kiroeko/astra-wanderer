package netcode

import (
	"errors"
	"fmt"
	"strings"
)

// RoomPlugin is a startup definition shared by modes. New must return a fresh
// instance for each room. Keep the definition immutable after registration.
type RoomPlugin struct {
	Name         string
	Dependencies []*RoomPlugin
	New          func(RoomPluginContext) (RoomPluginHooks, error)
}

type RoomPluginContext struct {
	Room  string
	Epoch uint64
	// Dependencies contains the Value returned by each direct dependency for
	// this room. A plugin can use a Go interface to access its service.
	Dependencies map[string]any
}

type RoomPluginPhase uint8

const (
	RoomPluginDefault RoomPluginPhase = iota
	RoomPluginBefore
	RoomPluginAfter
)

type RoomPluginHook[T any] struct {
	Phase RoomPluginPhase
	Run   func(T) error
}

type RoomPluginLifecycle struct {
	Tick Tick
	Err  error // The cause of closure, if already known.
}

type RoomPluginDeparture uint8

const (
	RoomPluginLinkLost RoomPluginDeparture = iota + 1
	RoomPluginLinkReplaced
	RoomPluginLeft
	RoomPluginResumeExpired
	RoomPluginRoomClosed
	RoomPluginWorldKick
	RoomPluginResumeReleased
)

type RoomPluginPeer struct {
	RoomMember
	Tick      Tick
	Resuming  bool
	Departure RoomPluginDeparture // Set only for Disconnect and Leave.
}

// RoomPluginHooks are owned by one room. Peer hooks run on its tick goroutine.
// An Authorize rejection denies just that link. Other hook errors stop the
// room. Hooks must finish promptly and must not reenter synchronous room calls.
type RoomPluginHooks struct {
	Value             any
	Create            RoomPluginHook[RoomPluginLifecycle]
	Authorize         func(RoomJoinAttempt) RoomJoinDecision
	JoinDenialReasons []string
	Join              RoomPluginHook[RoomPluginPeer]
	Disconnect        RoomPluginHook[RoomPluginPeer]
	Reconnect         RoomPluginHook[RoomPluginPeer]
	Leave             RoomPluginHook[RoomPluginPeer]
	Close             RoomPluginHook[RoomPluginLifecycle]
	Actions           []ActionRegistration
}

type roomPlugins struct {
	create, close                      pluginHooks[RoomPluginLifecycle]
	join, disconnect, reconnect, leave pluginHooks[RoomPluginPeer]
	guards                             []roomJoinGuard
}

type roomPluginError struct {
	operation string
	cause     error
}

func (e *roomPluginError) Error() string { return e.operation + ": " + e.cause.Error() }
func (e *roomPluginError) Unwrap() error { return e.cause }

type pluginHook[T any] struct {
	operation string
	run       func(T) error
}

func (h pluginHook[T]) invoke(event T, tick Tick) (err error) {
	defer func() {
		if err != nil {
			err = &roomPluginError{operation: h.operation, cause: err}
		}
	}()
	defer recoverRoomPanic(&err, &h.operation, tick)
	return h.run(event)
}

type pluginHooks[T any] struct {
	before []pluginHook[T]
	after  []pluginHook[T]
}

func (h *pluginHooks[T]) add(operation string, hook RoomPluginHook[T], fallback RoomPluginPhase) error {
	if hook.Run == nil {
		return nil
	}
	var err error
	phase := hook.Phase
	if phase > RoomPluginAfter {
		err = fmt.Errorf("%s: invalid hook phase %d", operation, phase)
		phase = RoomPluginDefault
	}
	if phase == RoomPluginDefault {
		phase = fallback
	}
	list := &h.before
	if phase == RoomPluginAfter {
		list = &h.after
	}
	*list = append(*list, pluginHook[T]{operation, hook.Run})
	return err
}

func runPluginHooks[T any](hooks []pluginHook[T], event T, tick Tick) error {
	for _, hook := range hooks {
		if err := hook.invoke(event, tick); err != nil {
			return err
		}
	}
	return nil
}

func closePluginHooks[T any](hooks []pluginHook[T], event T, tick Tick) (err error) {
	for i := len(hooks) - 1; i >= 0; i-- {
		err = errors.Join(err, hooks[i].invoke(event, tick))
	}
	return err
}

func orderRoomPlugins(definitions []*RoomPlugin) ([]*RoomPlugin, error) {
	byName := make(map[string]*RoomPlugin, len(definitions))
	explicit := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		if definition == nil || !validRoomName(definition.Name) || definition.New == nil {
			return nil, errors.New("invalid room plugin definition")
		}
		if explicit[definition.Name] {
			return nil, fmt.Errorf("duplicate room plugin %q", definition.Name)
		}
		explicit[definition.Name] = true
		byName[definition.Name] = definition
	}
	var path []string
	var ordered []*RoomPlugin
	visiting := make(map[string]bool)
	added := make(map[string]bool)
	var visit func(*RoomPlugin) error
	visit = func(definition *RoomPlugin) error {
		if definition == nil || !validRoomName(definition.Name) {
			return errors.New("invalid room plugin dependency")
		}
		name := definition.Name
		if named := byName[name]; named != nil {
			if !explicit[name] && named != definition {
				return fmt.Errorf("conflicting definitions for room plugin dependency %q", name)
			}
			definition = named
		} else {
			byName[name] = definition
		}
		if definition.New == nil {
			return fmt.Errorf("room plugin %q has no factory", name)
		}
		if visiting[name] {
			return fmt.Errorf("room plugin dependency cycle: %s -> %s", strings.Join(path, " -> "), name)
		}
		if added[name] {
			return nil
		}
		visiting[name] = true
		path = append(path, name)
		for _, dependency := range definition.Dependencies {
			if err := visit(dependency); err != nil {
				return fmt.Errorf("room plugin %q: %w", name, err)
			}
		}
		path = path[:len(path)-1]
		visiting[name] = false
		added[name] = true
		ordered = append(ordered, definition)
		return nil
	}
	for _, definition := range definitions {
		if err := visit(definition); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}

func setupRoomPlugins(room string, epoch uint64, definitions []*RoomPlugin, actions map[uint32]registeredAction) (roomPlugins, map[uint32]registeredAction, error) {
	var plugins roomPlugins
	if len(definitions) == 0 {
		return plugins, actions, nil
	}
	ordered, err := orderRoomPlugins(definitions)
	if err != nil {
		return plugins, nil, err
	}
	values := make(map[string]any, len(ordered))
	for _, definition := range ordered {
		context := RoomPluginContext{Room: room, Epoch: epoch, Dependencies: make(map[string]any, len(definition.Dependencies))}
		for _, dependency := range definition.Dependencies {
			context.Dependencies[dependency.Name] = values[dependency.Name]
		}
		operation := fmt.Sprintf("room plugin %q", definition.Name)
		hooks, factoryErr := newRoomPlugin(definition.New, context, operation+" factory")
		if err := errors.Join(factoryErr, plugins.register(operation, hooks)); err != nil {
			return plugins, nil, err
		}
		values[definition.Name] = hooks.Value
		if hooks.Actions != nil && actions == nil {
			actions = make(map[uint32]registeredAction, len(hooks.Actions))
		}
		for _, action := range hooks.Actions {
			if err := registerAction(actions, action, definition.Name); err != nil {
				return plugins, nil, fmt.Errorf("%s: %w", operation, err)
			}
		}
	}
	return plugins, actions, nil
}

func newRoomPlugin(factory func(RoomPluginContext) (RoomPluginHooks, error), context RoomPluginContext, operation string) (_ RoomPluginHooks, err error) {
	defer recoverRoomPanic(&err, &operation, 0)
	hooks, err := factory(context)
	if err != nil {
		err = fmt.Errorf("%s: %w", operation, err)
	}
	return hooks, err
}

func (p *roomPlugins) register(operation string, hooks RoomPluginHooks) error {
	var guardErr error
	if hooks.Authorize != nil || len(hooks.JoinDenialReasons) != 0 {
		var guard roomJoinGuard
		guard, guardErr = newRoomJoinGuard(operation+" authorize", hooks.Authorize, hooks.JoinDenialReasons)
		if guardErr == nil {
			p.guards = append(p.guards, guard)
		}
	}
	return errors.Join(
		guardErr,
		p.create.add(operation+" create", hooks.Create, RoomPluginBefore),
		p.join.add(operation+" join", hooks.Join, RoomPluginBefore),
		p.disconnect.add(operation+" disconnect", hooks.Disconnect, RoomPluginAfter),
		p.reconnect.add(operation+" reconnect", hooks.Reconnect, RoomPluginBefore),
		p.leave.add(operation+" leave", hooks.Leave, RoomPluginAfter),
		p.close.add(operation+" close", hooks.Close, RoomPluginAfter),
	)
}

func (p *roomPlugins) shutdown(world World, tick Tick, cause error) error {
	before := closePluginHooks(p.close.before, RoomPluginLifecycle{Tick: tick, Err: cause}, tick)
	var worldErr error
	if world != nil {
		worldErr = closeWorld(world)
	}
	err := errors.Join(cause, before, worldErr)
	after := closePluginHooks(p.close.after, RoomPluginLifecycle{Tick: tick, Err: err}, tick)
	return errors.Join(err, after)
}

func (s *seat) pluginPeer(tick Tick) RoomPluginPeer {
	state := MemberConnected
	if s.peer == nil {
		state = MemberReconnecting
	}
	return RoomPluginPeer{RoomMember: RoomMember{Principal: s.principal, Actor: s.id, State: state}, Tick: tick}
}
