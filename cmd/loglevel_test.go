package cmd

import (
	"testing"

	log "github.com/sirupsen/logrus"
)

func TestParseLogLevel(t *testing.T) {
	cases := map[string]struct {
		level log.Level
		ok    bool
	}{
		"debug":   {log.DebugLevel, true},
		"DEBUG":   {log.DebugLevel, true},
		" Debug ": {log.DebugLevel, true},
		"info":    {log.InfoLevel, true},
		"":        {log.InfoLevel, true},
		"warn":    {log.WarnLevel, true},
		"warning": {log.WarnLevel, true},
		"error":   {log.ErrorLevel, true},
		"trace":   {log.TraceLevel, true},
		"verbose": {log.InfoLevel, false},
		"none":    {log.InfoLevel, false},
	}
	for in, want := range cases {
		level, ok := parseLogLevel(in)
		if level != want.level || ok != want.ok {
			t.Fatalf("parseLogLevel(%q)=(%v,%v), want (%v,%v)", in, level, ok, want.level, want.ok)
		}
	}
}
