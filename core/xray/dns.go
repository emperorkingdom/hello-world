package xray

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"encoding/json"

	"github.com/emperorkingdom/hello-world/api/panel"
	log "github.com/sirupsen/logrus"
	coreConf "github.com/xtls/xray-core/infra/conf"
)

// Panel DNS is applied by writing the shared DnsConfigPath file and
// letting the config watcher reload the core. All xray nodes share
// that one file, so contributions are kept in a per-tag registry and
// merged deterministically before writing: previously each AddNode
// overwrote the file with only its own DNS, so two nodes with
// different panel DNS flipped the file back and forth and the watcher
// restarted everything every few seconds forever. Bad panel DNS now
// degrades to default DNS with an error log instead of failing the
// whole node.
var (
	dnsMu       sync.Mutex
	dnsRegistry = map[string]panel.RawDNS{}
)

func registerNodeDNS(tag string, node *panel.NodeInfo) {
	dnsMu.Lock()
	defer dnsMu.Unlock()
	if len(node.RawDNS.DNSJson) == 0 && len(node.RawDNS.DNSMap) == 0 {
		delete(dnsRegistry, tag)
	} else {
		dnsRegistry[tag] = node.RawDNS
	}
	writeMergedDNSLocked()
}

func unregisterNodeDNS(tag string) {
	dnsMu.Lock()
	defer dnsMu.Unlock()
	if _, ok := dnsRegistry[tag]; !ok {
		return
	}
	delete(dnsRegistry, tag)
	writeMergedDNSLocked()
}

func writeMergedDNSLocked() {
	if len(dnsRegistry) == 0 {
		return // leave existing file; removing panel DNS needs manual cleanup
	}
	dnsPath := os.Getenv("XRAY_DNS_PATH")
	if dnsPath == "" {
		log.Warn("panel DNS routes ignored: XrayConfig.DnsConfigPath not set")
		return
	}
	tags := make([]string, 0, len(dnsRegistry))
	for tag := range dnsRegistry {
		tags = append(tags, tag)
	}
	sort.Strings(tags)

	// DNSJson (full config) from the first tag wins; warn on conflict.
	var jsonTags []string
	for _, tag := range tags {
		if len(dnsRegistry[tag].DNSJson) != 0 {
			jsonTags = append(jsonTags, tag)
		}
	}
	if len(jsonTags) > 0 {
		if len(jsonTags) > 1 {
			log.Warnf("multiple nodes supply panel DNS JSON %v, using %s", jsonTags, jsonTags[0])
		}
		var prettyJSON bytes.Buffer
		if err := json.Indent(&prettyJSON, dnsRegistry[jsonTags[0]].DNSJson, "", " "); err != nil {
			log.WithField("err", err).Error("bad panel DNS JSON, keeping default DNS")
			return
		}
		if err := saveDnsConfig(prettyJSON.Bytes(), dnsPath); err != nil {
			log.WithField("err", err).Error("save panel DNS failed, keeping previous DNS")
		}
		return
	}

	dnsConfig := DNSConfig{
		Servers: []interface{}{"1.1.1.1", "localhost"},
		Tag:     "dns_inbound",
	}
	seen := map[string]bool{}
	for _, tag := range tags {
		keys := make([]string, 0, len(dnsRegistry[tag].DNSMap))
		for k := range dnsRegistry[tag].DNSMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			value := dnsRegistry[tag].DNSMap[k]
			address, ok := value["address"].(string)
			if !ok || address == "" {
				continue
			}
			entry := map[string]interface{}{}
			for ek, ev := range value {
				entry[ek] = ev
			}
			if strings.Contains(address, ":") && !strings.Contains(address, "/") {
				host, port, err := net.SplitHostPort(address)
				if err != nil {
					log.WithField("err", err).Error("bad panel DNS address, skipping entry")
					continue
				}
				var uint16Port uint16
				if p, err := strconv.ParseUint(port, 10, 16); err == nil {
					uint16Port = uint16(p)
				}
				entry["address"] = host
				entry["port"] = uint16Port
			}
			raw, _ := json.Marshal(entry)
			if seen[string(raw)] {
				continue
			}
			seen[string(raw)] = true
			dnsConfig.Servers = append(dnsConfig.Servers, entry)
		}
	}
	dnsConfigJSON, err := json.MarshalIndent(dnsConfig, "", "  ")
	if err != nil {
		log.WithField("err", err).Error("marshal panel DNS failed, keeping previous DNS")
		return
	}
	if err := saveDnsConfig(dnsConfigJSON, dnsPath); err != nil {
		log.WithField("err", err).Error("save panel DNS failed, keeping previous DNS")
	}
}

func saveDnsConfig(dns []byte, dnsPath string) error {
	currentData, err := os.ReadFile(dnsPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		currentData = nil
	}
	if bytes.Equal(currentData, dns) {
		return nil // unchanged: no watcher reload
	}
	coreDnsConfig := &coreConf.DNSConfig{}
	if err := json.Unmarshal(dns, coreDnsConfig); err != nil {
		return err
	}
	if _, err := coreDnsConfig.Build(); err != nil {
		return err
	}
	// Atomic write so the watcher never reads a truncated file.
	// Unique temp name (a fixed ".tmp" collided with another
	// process sharing the path and left partial files behind on
	// write errors, e.g. disk full), flushed before rename so a
	// power loss cannot leave an empty DNS file that then fails
	// every core reload.
	dir := filepath.Dir(dnsPath)
	tmpFile, err := os.CreateTemp(dir, ".v2bx-dns-*")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	defer os.Remove(tmp)
	if err := tmpFile.Chmod(0644); err != nil {
		tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(dns); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dnsPath); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
