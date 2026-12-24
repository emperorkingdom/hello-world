package conf

import (
	"encoding/json"
	"testing"
)

func TestReviewReportSetting(t *testing.T) {
	for _, field := range []string{"ReportMinTraffic", "MinReportTraffic"} {
		t.Run(field, func(t *testing.T) {
			var n NodeConfig
			if err := json.Unmarshal([]byte(`{"NodeID":1,"Core":"xray","`+field+`":64}`), &n); err != nil {
				t.Fatal(err)
			}
			if n.Options.ReportMinTraffic != 64 {
				t.Errorf("%s=64 loaded as %d KB without error", field, n.Options.ReportMinTraffic)
			}
		})
	}
}

func TestReviewExplicitZeroWins(t *testing.T) {
	var opt Options
	if err := json.Unmarshal([]byte(`{"MinReportTraffic":64,"ReportMinTraffic":0}`), &opt); err != nil {
		t.Fatal(err)
	}
	if opt.ReportMinTraffic != 0 {
		t.Fatal("old setting overrides explicit zero")
	}
}
