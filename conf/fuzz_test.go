package conf

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"encoding/json/v2"

	"github.com/emperorkingdom/hello-world/common/json5"
)

// FuzzConfUnmarshal runs the config-load path (json5 trim + json/v2
// unmarshal into Conf) on arbitrary bytes. Inputs mentioning Include
// are skipped: that field fetches a file/URL by design and is not
// what this fuzz is about.
func FuzzConfUnmarshal(f *testing.F) {
	seeds := []string{
		`{"Log":{"Level":"info"},"Cores":[{"Type":"sing"}],"Nodes":[]}`,
		`{"Cores":[{"Type":"XRAY","Log":{"Level":"debug"}}],"Nodes":[{"ApiConfig":{"NodeID":1},"Options":{"Core":"sing"}}]}`,
		`{"Nodes":[{"Options":{"Core":"hysteria2","DeviceOnlineMinTraffic":-1,"ReportMinTraffic":9223372036854775807}}]}`,
		`{"Nodes":[{"Options":{"LimitConfig":{"SpeedLimit":-100,"DynamicSpeedLimitConfig":{"Periodic":1,"Traffic":-1}}}}]}`,
		`{"Nodes":[null,null],"Cores":[null]}`,
		`// comment
{"Nodes":[],}`,
		`{"Nodes":[{"Options":{"Core":"sing","SingOptions":{"DomainStrategy":"prefer_ipv4"}}}]}`,
		`{"Nodes":[{"Options":{"Core":"xray","FallBackConfigs":[{"ProxyProtocolVer":18446744073709551615}]}}]}`,
		``,
		`null`,
		strings.Repeat("[", 5000),
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if bytes.Contains(data, []byte("Include")) {
			t.Skip()
		}
		trimmed, err := io.ReadAll(json5.NewTrimNodeReader(bytes.NewReader(data)))
		if err != nil {
			return
		}
		if len(trimmed) != len(data) {
			t.Fatalf("json5 trim changed length %d -> %d", len(data), len(trimmed))
		}
		c := New()
		_ = json.Unmarshal(trimmed, c)
		var nc NodeConfig
		_ = json.Unmarshal(trimmed, &nc)
		var o Options
		_ = json.Unmarshal(trimmed, &o)
		var cc CoreConfig
		_ = json.Unmarshal(trimmed, &cc)
	})
}

func TestOptionsTrafficThresholdClamp(t *testing.T) {
	var o Options
	err := json.Unmarshal([]byte(`{"ReportMinTraffic":-5,"DeviceOnlineMinTraffic":9223372036854775807}`), &o)
	if err != nil {
		t.Fatal(err)
	}
	if o.ReportMinTraffic != 0 {
		t.Fatalf("ReportMinTraffic=%d, want 0", o.ReportMinTraffic)
	}
	if o.DeviceOnlineMinTraffic != 1<<40 {
		t.Fatalf("DeviceOnlineMinTraffic=%d, want %d", o.DeviceOnlineMinTraffic, int64(1<<40))
	}
}
