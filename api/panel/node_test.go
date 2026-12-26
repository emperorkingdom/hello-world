package panel

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestClient_GetNodeInfo(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/server/UniProxy/config" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(vlessNodeBody))
	})
	if node, err := c.GetNodeInfo(); node == nil || err != nil {
		t.Fatalf("first fetch: node=%v err=%v", node, err)
	}
	if node, err := c.GetNodeInfo(); node != nil || err != nil {
		t.Fatalf("unchanged: node=%v err=%v", node, err)
	}
}

func TestClient_ReportUserTraffic(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/server/UniProxy/push" || r.Header.Get("Idempotency-Key") != "" {
			t.Errorf("unexpected legacy report request")
		}
		var body map[int][2]int64
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body[7] != [2]int64{1000, 1000} {
			t.Errorf("body=%v err=%v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":true}`))
	})
	if err := c.ReportUserTraffic([]UserTraffic{{UID: 7, Upload: 1000}, {UID: 7, Download: 1000}}); err != nil {
		t.Fatal(err)
	}
}
