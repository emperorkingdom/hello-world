package limiter

import (
	"strings"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
)

// FuzzLimiterRuleMatch feeds arbitrary panel audit rules into
// UpdateRule and then matches arbitrary destinations/protocols.
// Invariants: never panic; a rejected update keeps the old rules;
// an accepted update replaces them exactly (protocol match is exact
// string equality, domain match is regexp search).
func FuzzLimiterRuleMatch(f *testing.F) {
	seeds := []string{
		"example\\.com$\n.*\\.ads\\..*\n--\nwww.example.com\nbittorrent",
		"[invalid\n--\nexample.com\ntls",
		"(?i)EXAMPLE\n--\nexample.org\n",
		"\n--\n\n",
		"a{100000}\n--\naaaa\nhttp",
		"protocol:tls\n--\nprotocol:tls\nprotocol:tls",
		strings.Repeat("x", 5000) + "\n--\nx\ntls",
		"^(a+)+$\n--\n" + strings.Repeat("a", 200) + "b\ntls",
		"\\p{Lu}+\n--\nABC\nQUIC",
		".*\n--\n\n",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			t.Skip()
		}
		parts := strings.Split(string(data), "\n--\n")
		var patterns []string
		rest := ""
		if len(parts) >= 2 {
			if parts[0] != "" {
				patterns = strings.Split(parts[0], "\n")
			}
			rest = parts[1]
		} else {
			rest = string(data)
		}
		dest, proto, _ := strings.Cut(rest, "\n")
		// Cap pattern count so one iteration stays cheap; the
		// count cap itself is covered by TestUpdateRuleCaps.
		if len(patterns) > 64 {
			patterns = patterns[:64]
		}
		l := &Limiter{}
		if err := l.UpdateRule(&panel.Rules{
			Regexp:   []string{`old\.example$`},
			Protocol: []string{"oldproto"},
		}); err != nil {
			t.Fatal(err)
		}
		err := l.UpdateRule(&panel.Rules{
			Regexp:   patterns,
			Protocol: []string{proto, "tls"},
		})
		if err != nil {
			if !l.CheckDomainRule("old.example") || !l.CheckProtocolRule("oldproto") {
				t.Fatal("rejected UpdateRule must keep old rules")
			}
			return
		}
		if l.CheckDomainRule("old.example") && len(patterns) == 0 {
			t.Fatal("accepted empty rules must clear old domain rules")
		}
		wantProto := proto == "tls" || true // proto itself is in the list
		if got := l.CheckProtocolRule(proto); got != wantProto {
			t.Fatalf("CheckProtocolRule(%q)=%v, want %v", proto, got, wantProto)
		}
		if !l.CheckProtocolRule("tls") {
			t.Fatal("protocol rule tls lost")
		}
		// Domain result must agree with the compiled patterns.
		want := false
		for i := range l.DomainRules {
			if l.DomainRules[i].MatchString(dest) {
				want = true
				break
			}
		}
		if got := l.CheckDomainRule(dest); got != want {
			t.Fatalf("CheckDomainRule(%q)=%v, want %v", dest, got, want)
		}
		// Nil rules must be an error, not a panic.
		if err := l.UpdateRule(nil); err == nil {
			t.Fatal("UpdateRule(nil) must error")
		}
	})
}
