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
}

type coreEntry struct {
	name string
	core Core
}

func NewSelector(c []conf.CoreConfig) (Core, error) {
	cs := make(map[string]Core, len(c))
	order := make([]coreEntry, 0, len(c))
	for _, t := range c {
		f, ok := cores[strings.ToLower(t.Type)]
		if !ok {
			return nil, errors.New("unknown core type: " + t.Type)
		}
		core1, err := f(&t)
		if err != nil {
			return nil, err
		}
		name := t.Name
		if name == "" {
			name = t.Type
		}
		if _, dup := cs[name]; dup {
			return nil, errors.New("duplicate core name: " + name)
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
	for _, e := range s.order {
		if err := e.core.Start(); err != nil {
			return err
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
	var core Core
	if len(option.CoreName) > 0 {
		// use name to select core
		if c, ok := s.cores[option.CoreName]; ok {
			core = c
		}
	} else if len(option.Core) > 0 {
		// use type to select core; first match in config order
		for _, e := range s.order {
			if option.Core == e.core.Type() {
				core = e.core
				break
			}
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
		return errors.New("the node type is not support")
	}
	if len(option.Core) == 0 {
		// Parse the flat per-core options for the chosen core.
		// Keep RawOptions: clearing it made every later AddNode
		// (node reload) fail to unmarshal, and UnmarshalJSON may
		// reset Core to "" from the raw JSON, so restore it after.
		if len(option.RawOptions) > 0 {
			if err := option.UnmarshalJSON(option.RawOptions); err != nil {
				return fmt.Errorf("unmarshal option error: %s", err)
			}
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
		err := t.(Core).DelNode(tag)
		s.nodes.Delete(tag)
		return err
	}
	return nil
}

func (s *Selector) AddUsers(p *AddUsersParams) (added int, err error) {
	t, e := s.nodes.Load(p.Tag)
	if !e {
		return 0, errors.New("the node is not have")
	}
	return t.(Core).AddUsers(p)
}

func (s *Selector) GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error) {
	t, e := s.nodes.Load(tag)
	if !e {
		return nil, errors.New("the node is not have")
	}
	return t.(Core).GetUserTrafficSlice(tag, reset)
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
