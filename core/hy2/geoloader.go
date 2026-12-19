package hy2

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/apernet/hysteria/extras/v2/outbounds/acl"
	"github.com/apernet/hysteria/extras/v2/outbounds/acl/v2geo"
	"go.uber.org/zap"
)

const (
	geoipFilename   = "geoip.dat"
	geoipURL        = "https://cdn.jsdelivr.net/gh/Loyalsoldier/v2ray-rules-dat@release/geoip.dat"
	geositeFilename = "geosite.dat"
	geositeURL      = "https://cdn.jsdelivr.net/gh/Loyalsoldier/v2ray-rules-dat@release/geosite.dat"
	geoDlTmpPattern = ".hysteria-geoloader.dlpart.*"

	geoDefaultUpdateInterval = 7 * 24 * time.Hour // 7 days
)

// geoMaxDownloadBytes caps a geo database download; a var so tests
// can exercise the overflow path without streaming 256MiB.
var geoMaxDownloadBytes int64 = 256 << 20

var _ acl.GeoLoader = (*GeoLoader)(nil)

// GeoLoader provides the on-demand GeoIP/GeoSite database
// loading functionality required by the ACL engine.
// Empty filenames = automatic download from built-in URLs.
type GeoLoader struct {
	GeoIPFilename   string
	GeoSiteFilename string
	UpdateInterval  time.Duration

	geoipMap   map[string]*v2geo.GeoIP
	geositeMap map[string]*v2geo.GeoSite

	Logger *zap.Logger
}

func (l *GeoLoader) shouldDownload(filename string) bool {
	info, err := os.Stat(filename)
	if err != nil {
		// NotExist or any other stat failure: try to download
		// (info is nil here; dereferencing it panicked).
		return true
	}
	if info.Size() == 0 {
		// empty files are loadable by v2geo, but we consider it broken
		return true
	}
	dt := time.Since(info.ModTime())
	// A negative interval (config typo) made dt > interval always
	// true, re-downloading tens of MB on every node reload.
	if l.UpdateInterval <= 0 {
		return dt > geoDefaultUpdateInterval
	}
	return dt > l.UpdateInterval
}

func (l *GeoLoader) downloadAndCheck(filename, url string, checkFunc func(filename string) error) error {
	l.geoDownloadFunc(filename, url)

	// Bounded download: http.Get has no timeout, so a hung CDN
	// blocked AddNode (and the whole node start) forever, and an
	// error page / unbounded body would fill the disk.
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		l.geoDownloadErrFunc(err)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := fmt.Errorf("download %s: http status %d", url, resp.StatusCode)
		l.geoDownloadErrFunc(err)
		return err
	}

	f, err := os.CreateTemp(".", geoDlTmpPattern)
	if err != nil {
		l.geoDownloadErrFunc(err)
		return err
	}
	defer os.Remove(f.Name())

	// Read limit+1 so an oversized body is an explicit error
	// instead of a silently truncated database that may pass a
	// lenient integrity check and then replace the good file.
	n, err := io.Copy(f, io.LimitReader(resp.Body, geoMaxDownloadBytes+1))
	if err != nil {
		f.Close()
		l.geoDownloadErrFunc(err)
		return err
	}
	if n > geoMaxDownloadBytes {
		f.Close()
		err = fmt.Errorf("download %s: body exceeds %d bytes", url, geoMaxDownloadBytes)
		l.geoDownloadErrFunc(err)
		return err
	}
	// Flush + check Close: on a full disk the write error can
	// surface only at Sync/Close, and ignoring it renamed a
	// truncated file over the previous good database.
	if err := f.Sync(); err != nil {
		f.Close()
		l.geoDownloadErrFunc(err)
		return err
	}
	if err := f.Close(); err != nil {
		l.geoDownloadErrFunc(err)
		return err
	}

	err = checkFunc(f.Name())
	if err != nil {
		l.geoDownloadErrFunc(fmt.Errorf("integrity check failed: %w", err))
		return err
	}

	err = os.Rename(f.Name(), filename)
	if err != nil {
		l.geoDownloadErrFunc(fmt.Errorf("rename failed: %w", err))
		return err
	}

	return nil
}
func (l *GeoLoader) LoadGeoIP() (map[string]*v2geo.GeoIP, error) {
	if l.geoipMap != nil {
		return l.geoipMap, nil
	}
	autoDL := false
	filename := l.GeoIPFilename
	if filename == "" {
		autoDL = true
		filename = geoipFilename
	}
	if autoDL {
		if !l.shouldDownload(filename) {
			m, err := v2geo.LoadGeoIP(filename)
			if err == nil {
				l.geoipMap = m
				return m, nil
			}
			// file is broken, download it again
		}
		err := l.downloadAndCheck(filename, geoipURL, func(filename string) error {
			_, err := v2geo.LoadGeoIP(filename)
			return err
		})
		if err != nil {
			// as long as the previous download exists, fallback to it
			if _, serr := os.Stat(filename); os.IsNotExist(serr) {
				return nil, err
			}
		}
	}
	m, err := v2geo.LoadGeoIP(filename)
	if err != nil {
		return nil, err
	}
	l.geoipMap = m
	return m, nil
}

func (l *GeoLoader) LoadGeoSite() (map[string]*v2geo.GeoSite, error) {
	if l.geositeMap != nil {
		return l.geositeMap, nil
	}
	autoDL := false
	filename := l.GeoSiteFilename
	if filename == "" {
		autoDL = true
		filename = geositeFilename
	}
	if autoDL {
		if !l.shouldDownload(filename) {
			m, err := v2geo.LoadGeoSite(filename)
			if err == nil {
				l.geositeMap = m
				return m, nil
			}
			// file is broken, download it again
		}
		err := l.downloadAndCheck(filename, geositeURL, func(filename string) error {
			_, err := v2geo.LoadGeoSite(filename)
			return err
		})
		if err != nil {
			// as long as the previous download exists, fallback to it
			if _, serr := os.Stat(filename); os.IsNotExist(serr) {
				return nil, err
			}
		}
	}
	m, err := v2geo.LoadGeoSite(filename)
	if err != nil {
		return nil, err
	}
	l.geositeMap = m
	return m, nil
}

func (l *GeoLoader) geoDownloadFunc(filename, url string) {
	l.Logger.Info("downloading database", zap.String("filename", filename), zap.String("url", url))
}

func (l *GeoLoader) geoDownloadErrFunc(err error) {
	if err != nil {
		l.Logger.Error("failed to download database", zap.Error(err))
	}
}
