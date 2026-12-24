package core

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
)

type Selector struct {
	cores map[string]Core
	// order keeps cores in config order so core selection is
	// deterministic; iterating the map made the chosen core random
	// when several cores support the same protocol and the node
	// config did not specify Core/CoreName.
	order []coreEntry
	nodes sync.Map
	// adding reserves tags with an AddNode in flight. The nodes
	// map alone left a check-then-act race: two concurrent
	// AddNode calls for the same tag both passed the duplicate
	// check and both registered in the core, the second Store
	// silently overwriting the first.
	adding sync.Map
}

type coreEntry struct {
	name string
	core Core
}

func NewSelector(c []conf.CoreConfig) (Core, error) {
	cs := make(map[string]Core, len(c))
	order := make([]coreEntry, 0, len(c))
	closeBuilt := func() {
		for _, e := range order {
			_ = e.core.Close()
		}
	}
	for _, t := range c {
		f, ok := cores[strings.ToLower(strings.TrimSpace(t.Type))]
		if !ok {
			closeBuilt()
			return nil, fmt.Errorf("unknown core type %q (registered: %s)",
				t.Type, strings.Join(RegisteredCore(), ", "))
		}
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = strings.ToLower(strings.TrimSpace(t.Type))
		}
		// Check the name before constructing: constructors read
		// files and may bind resources, and a duplicate discovered
		// afterwards leaked the just-built core.
		if _, dup := cs[name]; dup {
			closeBuilt()
			return nil, fmt.Errorf("duplicate core name %q: set a distinct \"Name\" for each core of the same type", name)
		}
		core1, err := f(&t)
		if err != nil {
			closeBuilt()
			return nil, err
		}
		cs[name] = core1
		order = append(order, coreEntry{name: name, core: core1})
	}
	return &Selector{
		cores: cs,
		order: order,
	}, nil
}

func (s *Selector) Start() error {
	for i, e := range s.order {
		if err := e.core.Start(); err != nil {
			// Roll back already-started cores instead of leaving
			// them running with their ports bound.
			for _, started := range s.order[:i] {
				_ = started.core.Close()
			}
			return fmt.Errorf("start core %q: %w", e.name, err)
		}
	}
	return nil
}

func (s *Selector) Close() error {
	var errs []error
	for _, e := range s.order {
		if err := e.core.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func isSupported(protocol string, protocols []string) bool {
	for i := range protocols {
		if protocol == protocols[i] {
			return true
		}
	}
	return false
}

// defaultCorePriority lists, per protocol, the core types to prefer
// when the node config specifies neither Core nor CoreName. It keeps
// the historical single-core behavior: hysteria2 nodes run on the
// dedicated hysteria2 core, and vless/trojan/shadowsocks nodes
// run on xray (the original core for them) even if a sing core is
// also configured. vmess is the exception since v0.2.3-wei: new xray
// rejects VMess security=auto, so vmess defaults to sing (which
// handles it); xray remains the fallback. sing is also the only core
// for tuic/anytls/hysteria. Set Core/CoreName in the node config to
// override.
func defaultCorePriority(protocol string) []string {
	switch protocol {
	case "hysteria2":
		return []string{"hysteria2", "sing"}
	case "vmess":
		return []string{"sing", "xray"}
	case "vless", "trojan", "shadowsocks":
		return []string{"xray", "sing"}
	default:
		return []string{"sing", "xray", "hysteria2"}
	}
}

func (s *Selector) AddNode(tag string, info *panel.NodeInfo, option *conf.Options) error {
	if _, exists := s.nodes.Load(tag); exists {
		// A second controller with the same tag would silently
		// merge its users into the first node's inbound.
		return errors.New("duplicate node tag: " + tag)
	}
	if _, inFlight := s.adding.LoadOrStore(tag, struct{}{}); inFlight {
		return errors.New("duplicate node tag (add in progress): " + tag)
	}
	defer s.adding.Delete(tag)
	// Re-check after reserving: a racer may have stored the node
	// and released its reservation between our first check and
	// acquiring ours.
	if _, exists := s.nodes.Load(tag); exists {
		return errors.New("duplicate node tag: " + tag)
	}
	var core Core
	if len(option.CoreName) > 0 {
		// use name to select core
		c, ok := s.cores[option.CoreName]
		if !ok {
			names := make([]string, 0, len(s.order))
			for _, e := range s.order {
				names = append(names, e.name)
			}
			return fmt.Errorf("CoreName %q not found (configured cores: %s)",
				option.CoreName, strings.Join(names, ", "))
		}
		core = c
		if len(option.Core) > 0 && option.Core != core.Type() {
			return fmt.Errorf("Core %q conflicts with CoreName %q (a %s core)",
				option.Core, option.CoreName, core.Type())
		}
	} else if len(option.Core) > 0 {
		// use type to select core; first match in config order
		for _, e := range s.order {
			if option.Core == e.core.Type() {
				core = e.core
				break
			}
		}
		if core == nil {
			types := make([]string, 0, len(s.order))
			for _, e := range s.order {
				types = append(types, e.core.Type())
			}
			return fmt.Errorf("Core %q is not configured (configured cores: %s)",
				option.Core, strings.Join(types, ", "))
		}
	} else {
		// No core specified: deterministic priority by protocol,
		// config order within the same core type.
		for _, wantType := range defaultCorePriority(info.Type) {
			for _, e := range s.order {
				if e.core.Type() == wantType && isSupported(info.Type, e.core.Protocols()) {
					core = e.core
					break
				}
			}
			if core != nil {
				break
			}
		}
		if core == nil {
			// Protocol not in the priority table (or no listed
			// core supports it): first supporting core in
			// config order.
			for _, e := range s.order {
				if isSupported(info.Type, e.core.Protocols()) {
					core = e.core
					break
				}
			}
		}
	}
	if core == nil {
		return fmt.Errorf("no configured core supports node type %q", info.Type)
	}
	if !isSupported(info.Type, core.Protocols()) {
		// e.g. Core/CoreName pinning a vless node to the hysteria2
		// core: that core dereferences its per-protocol node struct
		// (nil here) and panicked. Reject with the actual mismatch.
		return fmt.Errorf("core %s does not support node type %q (supports: %s)",
			core.Type(), info.Type, strings.Join(core.Protocols(), ", "))
	}
	if len(option.Core) == 0 {
		// Parse the flat per-core options for the chosen core.
		// The previous implementation re-unmarshalled RawOptions
		// into Options, but with Core still "" that parsed no
		// per-core fields at all, so flat options (EnableDNS,
		// EnableTFO, ...) were silently ignored unless the
		// operator also pinned Core explicitly.
		if err := option.EnsureCoreOptions(core.Type()); err != nil {
			return fmt.Errorf("unmarshal option error: %s", err)
		}
		option.Core = core.Type()
	}
	err := core.AddNode(tag, info, option)
	if err != nil {
		return err
	}
	s.nodes.Store(tag, core)
	return nil
}

// DelNode is idempotent: deleting an absent node is success, so a
// node-change retry after a partially completed reload (node already
// deleted, later step failed) cannot get stuck forever.
func (s *Selector) DelNode(tag string) error {
	if t, e := s.nodes.Load(tag); e {
		// A partial failure must remain addressable on the next pull.
		if err := t.(Core).DelNode(tag); err != nil {
			return err
		}
		s.nodes.Delete(tag)
	}
	return nil
}

func (s *Selector) AddUsers(p *AddUsersParams) (added int, err error) {
	t, e := s.nodes.Load(p.Tag)
	if !e {
		return 0, fmt.Errorf("node %q not found", p.Tag)
	}
	return t.(Core).AddUsers(p)
}

func (s *Selector) GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error) {
	t, e := s.nodes.Load(tag)
	if !e {
		return nil, fmt.Errorf("node %q not found", tag)
	}
	return t.(Core).GetUserTrafficSlice(tag, reset)
}

func (s *Selector) DrainFinalTraffic(tag string, uids map[int]bool) ([]panel.UserTraffic, error) {
	t, ok := s.nodes.Load(tag)
	if !ok {
		return nil, fmt.Errorf("node %q not found", tag)
	}
	return DrainFinalTraffic(t.(Core), tag, uids)
}

func (s *Selector) DelUsers(users []panel.UserInfo, tag string, info *panel.NodeInfo) error {
	t, e := s.nodes.Load(tag)
	if !e {
		// Node already gone: its users are gone with it.
		return nil
	}
	return t.(Core).DelUsers(users, tag, info)
}

func (s *Selector) Protocols() []string {
	protocols := make([]string, 0)
	for _, e := range s.order {
		protocols = append(protocols, e.core.Protocols()...)
	}
	return protocols
}

func (s *Selector) Type() string {
	t := "Selector("
	for i, e := range s.order {
		if i > 0 {
			t += " "
		}
		if len(e.name) == 0 {
			t += e.core.Type()
		} else {
			t += e.name
		}
	}
	t += ")"
	return t
}
