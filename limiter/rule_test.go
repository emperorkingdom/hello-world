package limiter

import (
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
