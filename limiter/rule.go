package limiter

import (
	"fmt"
	"regexp"

	"github.com/emperorkingdom/hello-world/api/panel"
)

func (l *Limiter) CheckDomainRule(destination string) (reject bool) {
	l.ruleMu.RLock()
	defer l.ruleMu.RUnlock()
	for i := range l.DomainRules {
		if l.DomainRules[i].MatchString(destination) {
			return true
		}
	}
	return false
}

func (l *Limiter) CheckProtocolRule(protocol string) (reject bool) {
	l.ruleMu.RLock()
	defer l.ruleMu.RUnlock()
	for i := range l.ProtocolRules {
		if l.ProtocolRules[i] == protocol {
			return true
		}
	}
	return false
}

// Bounds on panel audit rules. Legitimate panels send a handful of
// short domain patterns; without caps a huge route list made
// UpdateRule compile over a million regexps (memory/CPU) and every
// connection then scanned them linearly in CheckDomainRule.
const (
	maxDomainRules   = 10000
	maxRulePatternLn = 4096
)

func (l *Limiter) UpdateRule(rule *panel.Rules) error {
	if rule == nil {
		return fmt.Errorf("nil audit rules")
	}
	if len(rule.Regexp) > maxDomainRules || len(rule.Protocol) > maxDomainRules {
		return fmt.Errorf("too many audit rules: %d domain, %d protocol (max %d)",
			len(rule.Regexp), len(rule.Protocol), maxDomainRules)
	}
	// Compile everything first; on a bad pattern keep the old rules
	// instead of panicking (MustCompile) or half-applying.
	compiled := make([]*regexp.Regexp, 0, len(rule.Regexp))
	for i := range rule.Regexp {
		if len(rule.Regexp[i]) > maxRulePatternLn {
			return fmt.Errorf("domain rule pattern too long: %d bytes", len(rule.Regexp[i]))
		}
		re, err := regexp.Compile(rule.Regexp[i])
		if err != nil {
			return fmt.Errorf("invalid domain rule %q: %w", rule.Regexp[i], err)
		}
		compiled = append(compiled, re)
	}
	l.ruleMu.Lock()
	l.DomainRules = compiled
	l.ProtocolRules = append([]string(nil), rule.Protocol...)
	l.ruleMu.Unlock()
	return nil
}
