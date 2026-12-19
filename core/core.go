package core

import (
	"fmt"
	"sort"
	"strings"

	"github.com/emperorkingdom/hello-world/conf"
)

var (
	cores = map[string]func(c *conf.CoreConfig) (Core, error){}
)

func NewCore(c []conf.CoreConfig) (Core, error) {
	if len(c) == 0 {
		return nil, fmt.Errorf("no cores configured: check the \"Cores\" list")
	}
	// multi core
	if len(c) > 1 {
		return NewSelector(c)
	}
	// one core
	if f, ok := cores[strings.ToLower(strings.TrimSpace(c[0].Type))]; ok {
		return f(&c[0])
	}
	return nil, fmt.Errorf("unknown core type %q (registered: %s)",
		c[0].Type, strings.Join(RegisteredCore(), ", "))
}

func RegisterCore(t string, f func(c *conf.CoreConfig) (Core, error)) {
	cores[t] = f
}

func RegisteredCore() []string {
	cs := make([]string, 0, len(cores))
	for k := range cores {
		cs = append(cs, k)
	}
	sort.Strings(cs)
	return cs
}
