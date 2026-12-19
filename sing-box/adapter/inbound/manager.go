package inbound

import (
	"context"
	"os"
	"sync"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	E "github.com/sagernet/sing/common/exceptions"
)

var _ adapter.InboundManager = (*Manager)(nil)

type Manager struct {
	registry     adapter.InboundRegistry
	endpoint     adapter.EndpointManager
	access       sync.Mutex
	inbounds     []adapter.Inbound
	inboundByTag map[string]adapter.Inbound
	scope        *adapter.Scope
	stage        adapter.StartStage
	started      bool
}

func NewManager(registry adapter.InboundRegistry, endpoint adapter.EndpointManager) *Manager {
	return &Manager{
		registry:     registry,
		endpoint:     endpoint,
		inboundByTag: make(map[string]adapter.Inbound),
	}
}

func (m *Manager) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	m.access.Lock()
	inbounds := m.inbounds
	m.scope = scope
	m.stage = stage
	m.started = true
	m.access.Unlock()
	for _, inbound := range inbounds {
		name := "inbound/" + inbound.Type() + "[" + inbound.Tag() + "]"
		err := scope.Start(name, inbound, stage)
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) Inbounds() []adapter.Inbound {
	m.access.Lock()
	defer m.access.Unlock()
	return m.inbounds
}

func (m *Manager) Get(tag string) (adapter.Inbound, bool) {
	m.access.Lock()
	inbound, found := m.inboundByTag[tag]
	m.access.Unlock()
	if found {
		return inbound, true
	}
	return m.endpoint.Get(tag)
}

func (m *Manager) Create(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, outboundType string, options any) error {
	inbound, err := m.registry.Create(ctx, router, logger, tag, outboundType, options)
	if err != nil {
		return err
	}
	m.access.Lock()
	_, loaded := m.inboundByTag[tag]
	if loaded {
		m.access.Unlock()
		return E.New("duplicate inbound tag: ", tag)
	}
	m.inbounds = append(m.inbounds, inbound)
	m.inboundByTag[tag] = inbound
	scope, stage, started := m.scope, m.stage, m.started
	m.access.Unlock()
	if started && scope != nil {
		// V2bX adds inbounds dynamically after the box has started;
		// run the new inbound through all start stages reached so far.
		name := "inbound/" + inbound.Type() + "[" + inbound.Tag() + "]"
		for _, st := range adapter.ListStartStages {
			if st > stage {
				break
			}
			if err := scope.Start(name, inbound, st); err != nil {
				// Roll back registration so a retry can re-create the
				// same tag instead of hitting "duplicate inbound tag"
				// or a half-started listener.
				m.access.Lock()
				delete(m.inboundByTag, tag)
				for i, it := range m.inbounds {
					if it == inbound {
						m.inbounds = append(m.inbounds[:i], m.inbounds[i+1:]...)
						break
					}
				}
				m.access.Unlock()
				scope.CloseChild(inbound)
				return err
			}
		}
	}
	return nil
}

// Remove closes and unregisters the inbound with the given tag.
// Added for V2bX dynamic node management (present in the wyx2685 fork,
// removed upstream in 1.14).
func (m *Manager) Remove(tag string) error {
	m.access.Lock()
	inbound, found := m.inboundByTag[tag]
	if !found {
		m.access.Unlock()
		return os.ErrInvalid
	}
	delete(m.inboundByTag, tag)
	for i, it := range m.inbounds {
		if it == inbound {
			m.inbounds = append(m.inbounds[:i], m.inbounds[i+1:]...)
			break
		}
	}
	scope := m.scope
	m.access.Unlock()
	// Inbounds have no Close() in 1.14; their listener/TLS cleanups live
	// on the child scope created by Scope.Start. Closing the child is
	// what actually stops the listener.
	if scope != nil {
		if err := scope.CloseChild(inbound); err != nil {
			return err
		}
	}
	if closer, ok := inbound.(interface{ Close() error }); ok {
		return closer.Close()
	}
	return nil
}
