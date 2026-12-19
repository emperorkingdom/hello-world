package limiter

import (
	"strings"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
)

func TestUpdateRuleBadRegexpKeepsOld(t *testing.T) {
	l := &Limiter{}
	if err := l.UpdateRule(&panel.Rules{Regexp: []string{"example\\.com"}}); err != nil {
		t.Fatal(err)
	}
	if err := l.UpdateRule(&panel.Rules{Regexp: []string{"[invalid"}}); err == nil {
		t.Fatal("expected error for bad regexp")
	}
	if !l.CheckDomainRule("example.com") {
		t.Fatal("old rules should be kept")
	}
}

func TestUpdateRuleCaps(t *testing.T) {
	l := &Limiter{}
	many := &panel.Rules{Regexp: make([]string, maxDomainRules+1)}
	for i := range many.Regexp {
		many.Regexp[i] = `example\.com$`
	}
	if err := l.UpdateRule(many); err == nil {
		t.Fatal("expected too-many-rules error")
	}
	long := &panel.Rules{Regexp: []string{strings.Repeat("a", maxRulePatternLn+1)}}
	if err := l.UpdateRule(long); err == nil {
		t.Fatal("expected pattern-too-long error")
	}
	if len(l.DomainRules) != 0 {
		t.Fatal("rejected rules must not be applied")
	}
}
