package hy2

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apernet/hysteria/core/v2/server"
	"github.com/apernet/hysteria/extras/v2/correctnet"
	"github.com/apernet/hysteria/extras/v2/obfs"
	"github.com/apernet/hysteria/extras/v2/outbounds"
	"github.com/apernet/hysteria/extras/v2/outbounds/acl"
	"github.com/apernet/hysteria/extras/v2/sniff"
	eUtils "github.com/apernet/hysteria/extras/v2/utils"
	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	"go.uber.org/zap"
)

type masqHandlerLogWrapper struct {
	H      http.Handler
	QUIC   bool
	Logger *zap.Logger
}

func (m *masqHandlerLogWrapper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.Logger.Debug("masquerade request",
		zap.String("addr", r.RemoteAddr),
		zap.String("method", r.Method),
		zap.String("host", r.Host),
		zap.String("url", r.URL.String()),
		zap.Bool("quic", m.QUIC))
	m.H.ServeHTTP(w, r)
}

const (
	Byte     = 1
	Kilobyte = Byte * 1000
	Megabyte = Kilobyte * 1000
	Gigabyte = Megabyte * 1000
	Terabyte = Gigabyte * 1000
)

const (
	defaultStreamReceiveWindow = 8388608                            // 8MB
	defaultConnReceiveWindow   = defaultStreamReceiveWindow * 5 / 2 // 20MB
	defaultMaxIdleTimeout      = 30 * time.Second
	defaultMaxIncomingStreams  = 4096
	defaultUDPIdleTimeout      = 60 * time.Second
)

func (n *Hysteria2node) getTLSConfig(config *conf.Options) (*server.TLSConfig, error) {
	if config.CertConfig == nil {
		return nil, fmt.Errorf("the CertConfig is not vail")
	}
	switch config.CertConfig.CertMode {
	case "none", "":
		return nil, fmt.Errorf("the CertMode cannot be none")
	default:
		certFile, keyFile := config.CertConfig.ExpandedCertFile(), config.CertConfig.ExpandedKeyFile()
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, err
		}
		reloader := &certReloader{certFile: certFile, keyFile: keyFile, lastGood: &cert}
		return &server.TLSConfig{
			Certificates: []tls.Certificate{cert},
			GetCertificate: func(tlsinfo *tls.ClientHelloInfo) (*tls.Certificate, error) {
				return reloader.load(), nil
			},
		}, nil
	}
}

// certReloader re-reads the cert/key pair per handshake so an ACME
// renewal takes effect without a node reload, but falls back to the
// last pair that loaded: during the two-file swap (new key renamed
// in, new cert not yet) or if a renewal writes a corrupt pair, a
// handshake must keep serving the old certificate instead of
// failing until the files happen to match again.
//
// The pair is cached by file stamp (mtime+size of both files):
// parsing an X509 pair on every handshake let a handshake flood
// burn CPU/disk IO at attacker-controlled rate. A stamp change
// (renewal swap) triggers one re-parse; a failed parse is also
// stamp-cached so corrupt files do not reintroduce the flood.
type certReloader struct {
	certFile string
	keyFile  string
	mu       sync.Mutex
	lastGood *tls.Certificate
	stamp    certStamp
	stamped  bool
}

type certStamp struct {
	certMod  time.Time
	certSize int64
	keyMod   time.Time
	keySize  int64
}

func (r *certReloader) fileStamp() (certStamp, bool) {
	ci, err := os.Stat(r.certFile)
	if err != nil {
		return certStamp{}, false
	}
	ki, err := os.Stat(r.keyFile)
	if err != nil {
		return certStamp{}, false
	}
	return certStamp{ci.ModTime(), ci.Size(), ki.ModTime(), ki.Size()}, true
}

func (r *certReloader) load() *tls.Certificate {
	stamp, ok := r.fileStamp()
	r.mu.Lock()
	defer r.mu.Unlock()
	if ok && r.stamped && stamp == r.stamp && r.lastGood != nil {
		return r.lastGood
	}
	cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if ok {
		// Cache the stamp even on failure: retry only when the
		// files change again.
		r.stamp = stamp
		r.stamped = true
	}
	if err != nil {
		return r.lastGood
	}
	r.lastGood = &cert
	return &cert
}

func (n *Hysteria2node) getQUICConfig(config *serverConfig) (*server.QUICConfig, error) {
	quic := &server.QUICConfig{}
	if config.QUIC.InitStreamReceiveWindow == 0 {
		quic.InitialStreamReceiveWindow = defaultStreamReceiveWindow
	} else if config.QUIC.InitStreamReceiveWindow < 16384 {
		return nil, fmt.Errorf("QUICConfig.InitialStreamReceiveWindowf must be at least 16384")
	} else {
		quic.InitialStreamReceiveWindow = config.QUIC.InitStreamReceiveWindow
	}
	if config.QUIC.MaxStreamReceiveWindow == 0 {
		quic.MaxStreamReceiveWindow = defaultStreamReceiveWindow
	} else if config.QUIC.MaxStreamReceiveWindow < 16384 {
		return nil, fmt.Errorf("QUICConfig.MaxStreamReceiveWindowf must be at least 16384")
	} else {
		quic.MaxStreamReceiveWindow = config.QUIC.MaxStreamReceiveWindow
	}
	if config.QUIC.InitConnectionReceiveWindow == 0 {
		quic.InitialConnectionReceiveWindow = defaultConnReceiveWindow
	} else if config.QUIC.InitConnectionReceiveWindow < 16384 {
		return nil, fmt.Errorf("QUICConfig.InitialConnectionReceiveWindowf must be at least 16384")
	} else {
		quic.InitialConnectionReceiveWindow = config.QUIC.InitConnectionReceiveWindow
	}
	if config.QUIC.MaxConnectionReceiveWindow == 0 {
		quic.MaxConnectionReceiveWindow = defaultConnReceiveWindow
	} else if config.QUIC.MaxConnectionReceiveWindow < 16384 {
		return nil, fmt.Errorf("QUICConfig.MaxConnectionReceiveWindowf must be at least 16384")
	} else {
		quic.MaxConnectionReceiveWindow = config.QUIC.MaxConnectionReceiveWindow
	}
	if config.QUIC.MaxIdleTimeout == 0 {
		quic.MaxIdleTimeout = defaultMaxIdleTimeout
	} else if config.QUIC.MaxIdleTimeout < 4*time.Second || config.QUIC.MaxIdleTimeout > 120*time.Second {
		return nil, fmt.Errorf("QUICConfig.MaxIdleTimeoutf must be between 4s and 120s")
	} else {
		quic.MaxIdleTimeout = config.QUIC.MaxIdleTimeout
	}
	if config.QUIC.MaxIncomingStreams == 0 {
		quic.MaxIncomingStreams = defaultMaxIncomingStreams
	} else if config.QUIC.MaxIncomingStreams < 8 {
		return nil, fmt.Errorf("QUICConfig.MaxIncomingStreamsf must be at least 8")
	} else {
		quic.MaxIncomingStreams = config.QUIC.MaxIncomingStreams
	}
	// todo fix !linux && !windows && !darwin
	quic.DisablePathMTUDiscovery = false

	return quic, nil
}
func (n *Hysteria2node) getConn(info *panel.NodeInfo, config *conf.Options) (net.PacketConn, error) {
	uAddr, err := net.ResolveUDPAddr("udp", formatAddress(config.ListenIP, info.Common.ServerPort))
	if err != nil {
		return nil, err
	}
	conn, err := correctnet.ListenUDP("udp", uAddr)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(info.Hysteria2.ObfsType) {
	case "", "plain":
		return conn, nil
	case "salamander":
		wrapped, err := obfs.WrapPacketConnSalamander(conn, []byte(info.Hysteria2.ObfsPassword))
		if err != nil {
			// The UDP port is already bound; release it or every
			// retry fails with "address already in use".
			_ = conn.Close()
			return nil, err
		}
		return wrapped, nil
	default:
		_ = conn.Close()
		return nil, fmt.Errorf("unsupported obfuscation type")
	}
}

func (n *Hysteria2node) getBandwidthConfig(info *panel.NodeInfo) *server.BandwidthConfig {
	band := &server.BandwidthConfig{}
	// ClampMbps: an absurd panel value would overflow the uint64
	// multiplication and wrap to a tiny/zero bandwidth cap.
	if up := panel.ClampMbps(info.Hysteria2.UpMbps); up > 0 {
		band.MaxTx = uint64(up) * Megabyte / 8
	}
	if down := panel.ClampMbps(info.Hysteria2.DownMbps); down > 0 {
		band.MaxRx = uint64(down) * Megabyte / 8
	}
	return band
}

func (n *Hysteria2node) getRequestHook(c *serverConfig) (server.RequestHook, error) {
	if c.Sniff.Enable {
		s := &sniff.Sniffer{
			Timeout:       c.Sniff.Timeout,
			RewriteDomain: c.Sniff.RewriteDomain,
		}
		if c.Sniff.TCPPorts != "" {
			s.TCPPorts = eUtils.ParsePortUnion(c.Sniff.TCPPorts)
			if s.TCPPorts == nil {
				return nil, fmt.Errorf("sniff.tcpPorts: invalid port union")
			}
		}
		if c.Sniff.UDPPorts != "" {
			s.UDPPorts = eUtils.ParsePortUnion(c.Sniff.UDPPorts)
			if s.UDPPorts == nil {
				return nil, fmt.Errorf("sniff.udpPorts: invalid port union")
			}
		}
		return s, nil
	}
	return nil, nil
}

func (n *Hysteria2node) getOutboundConfig(c *serverConfig, rawDNS panel.RawDNS, sendIP string) (server.Outbound, error) {
	// Resolver, ACL, actual outbound are all implemented through the Outbound interface.
	// Depending on the config, we build a chain like this:
	// Resolver(ACL(Outbounds...))

	// Outbounds
	// SendIP pins egress source address (previously warn-ignored
	// on hy2). It applies to direct outbounds; a socks5/http
	// outbound's egress is the proxy's, so combining them is a
	// config error rather than a silently unpinned node.
	var sendAddr net.IP
	if sendIP != "" {
		if sendIP == "origin" || sendIP == "srcip" {
			return nil, fmt.Errorf("hysteria2 core: SendIP %q is not supported (use a local IP address)", sendIP)
		}
		sendAddr = net.ParseIP(sendIP)
		if sendAddr == nil {
			return nil, fmt.Errorf("hysteria2 core: invalid SendIP %q", sendIP)
		}
	}
	var obs []outbounds.OutboundEntry
	if len(c.Outbounds) == 0 {
		// Guarantee we have at least one outbound
		var ob outbounds.PluggableOutbound
		var err error
		if sendAddr != nil {
			ob, err = directOutboundWithSendIP(serverConfigOutboundDirect{}, sendAddr)
			if err != nil {
				return nil, err
			}
		} else {
			ob = outbounds.NewDirectOutboundSimple(outbounds.DirectOutboundModeAuto)
		}
		obs = []outbounds.OutboundEntry{{Name: "default", Outbound: ob}}
	} else {
		obs = make([]outbounds.OutboundEntry, len(c.Outbounds))
		for i, entry := range c.Outbounds {
			if entry.Name == "" {
				return nil, fmt.Errorf("empty outbound name")
			}
			var ob outbounds.PluggableOutbound
			var err error
			switch strings.ToLower(entry.Type) {
			case "direct":
				if sendAddr != nil {
					ob, err = directOutboundWithSendIP(entry.Direct, sendAddr)
				} else {
					ob, err = serverConfigOutboundDirectToOutbound(entry.Direct)
				}
			case "socks5":
				if sendAddr != nil {
					return nil, fmt.Errorf("hysteria2 core: SendIP cannot pin a socks5 outbound (egress is the proxy's)")
				}
				ob, err = serverConfigOutboundSOCKS5ToOutbound(entry.SOCKS5)
			case "http":
				if sendAddr != nil {
					return nil, fmt.Errorf("hysteria2 core: SendIP cannot pin an http outbound (egress is the proxy's)")
				}
				ob, err = serverConfigOutboundHTTPToOutbound(entry.HTTP)
			default:
				err = fmt.Errorf("outbounds.type unsupported outbound type")
			}
			if err != nil {
				return nil, err
			}
			obs[i] = outbounds.OutboundEntry{Name: entry.Name, Outbound: ob}
		}
	}
	// The ACL engine injects an unpinned builtin "direct"
	// outbound when no entry carries that name; with SendIP set
	// that would leak egress, so provide a pinned one.
	if sendAddr != nil && (c.ACL.File != "" || len(c.ACL.Inline) > 0) {
		hasDirect := false
		for _, entry := range obs {
			if strings.EqualFold(entry.Name, "direct") {
				hasDirect = true
				break
			}
		}
		if !hasDirect {
			ob, err := directOutboundWithSendIP(serverConfigOutboundDirect{}, sendAddr)
			if err != nil {
				return nil, err
			}
			obs = append(obs, outbounds.OutboundEntry{Name: "direct", Outbound: ob})
		}
	}
	var uOb outbounds.PluggableOutbound // "unified" outbound

	// ACL
	hasACL := false
	if c.ACL.File != "" && len(c.ACL.Inline) > 0 {
		return nil, fmt.Errorf("cannot set both acl.file and acl.inline")
	}
	gLoader := &GeoLoader{
		GeoIPFilename:   c.ACL.GeoIP,
		GeoSiteFilename: c.ACL.GeoSite,
		UpdateInterval:  c.ACL.GeoUpdateInterval,
		Logger:          n.Logger,
	}

	if c.ACL.File != "" {
		hasACL = true
		data, err := os.ReadFile(c.ACL.File)
		if err != nil {
			return nil, err
		}
		rules, err := acl.TranslateText(string(data), c.ACL.File)
		if err != nil {
			return nil, err
		}
		acl, err := outbounds.NewACLEngine(rules, obs, gLoader)
		if err != nil {
			return nil, err
		}
		uOb = acl
	} else if len(c.ACL.Inline) > 0 {
		n.Logger.Debug("found ACL Inline:", zap.Strings("Inline", c.ACL.Inline))
		hasACL = true
		rules, err := acl.TranslateText(strings.Join(c.ACL.Inline, "\n"), "inline")
		if err != nil {
			return nil, err
		}
		acl, err := outbounds.NewACLEngine(rules, obs, gLoader)
		if err != nil {
			return nil, err
		}
		uOb = acl
	} else {
		// No ACL, use the first outbound
		uOb = obs[0].Outbound
	}

	// base is the ACL-or-direct stage before the config resolver;
	// panel DNS feeds into it directly (see dns.go).
	base := uOb
	switch strings.ToLower(c.Resolver.Type) {
	case "", "system":
		if hasACL {
			// If the user uses ACL, we must put a resolver in front of it,
			// for IP rules to work on domain requests.
			uOb = outbounds.NewSystemResolver(uOb)
		}
		// Otherwise we can just rely on outbound handling on its own.
	case "tcp":
		if c.Resolver.TCP.Addr == "" {
			return nil, fmt.Errorf("empty resolver address")
		}
		uOb = outbounds.NewStandardResolverTCP(c.Resolver.TCP.Addr, c.Resolver.TCP.Timeout, uOb)
	case "udp":
		if c.Resolver.UDP.Addr == "" {
			return nil, fmt.Errorf("empty resolver address")
		}
		uOb = outbounds.NewStandardResolverUDP(c.Resolver.UDP.Addr, c.Resolver.UDP.Timeout, uOb)
	case "tls", "tcp-tls":
		if c.Resolver.TLS.Addr == "" {
			return nil, fmt.Errorf("empty resolver address")
		}
		uOb = outbounds.NewStandardResolverTLS(c.Resolver.TLS.Addr, c.Resolver.TLS.Timeout, c.Resolver.TLS.SNI, c.Resolver.TLS.Insecure, uOb)
	case "https", "http":
		if c.Resolver.HTTPS.Addr == "" {
			return nil, fmt.Errorf("empty resolver address")
		}
		uOb = outbounds.NewDoHResolver(c.Resolver.HTTPS.Addr, c.Resolver.HTTPS.Timeout, c.Resolver.HTTPS.SNI, c.Resolver.HTTPS.Insecure, uOb)
	default:
		return nil, fmt.Errorf("unsupported resolver type")
	}
	// Panel DNS dispatch in front of the whole chain; a no-op
	// returning uOb unchanged when the panel sent no DNS routes.
	uOb = wrapPanelDNS(rawDNS, base, uOb, n.Logger)
	Outbound := &outbounds.PluggableOutboundAdapter{PluggableOutbound: uOb}

	return Outbound, nil
}

func (n *Hysteria2node) getMasqHandler(tlsconfig *server.TLSConfig, conn net.PacketConn, c *serverConfig) (http.Handler, error) {
	var handler http.Handler
	switch strings.ToLower(c.Masquerade.Type) {
	case "", "404":
		handler = http.NotFoundHandler()
	case "file":
		if c.Masquerade.File.Dir == "" {
			return nil, fmt.Errorf("masquerade.file.dir empty file directory")
		}
		handler = http.FileServer(http.Dir(c.Masquerade.File.Dir))
	case "proxy":
		if c.Masquerade.Proxy.URL == "" {
			return nil, fmt.Errorf("masquerade.proxy.url empty proxy url")
		}
		u, err := url.Parse(c.Masquerade.Proxy.URL)
		if err != nil {
			return nil, fmt.Errorf("masquerade.proxy.url %s", err)
		}
		handler = &httputil.ReverseProxy{
			Director: func(req *http.Request) {
				req.URL.Scheme = u.Scheme
				req.URL.Host = u.Host

				if clientIP, _, err := net.SplitHostPort(req.RemoteAddr); err == nil {
					xff := req.Header.Get("X-Forwarded-For")
					if xff != "" {
						clientIP = xff + ", " + clientIP
					}
					req.Header.Set("X-Forwarded-For", clientIP)
				}

				if c.Masquerade.Proxy.RewriteHost {
					req.Host = req.URL.Host
				}
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				n.Logger.Error("HTTP reverse proxy error", zap.Error(err))
				w.WriteHeader(http.StatusBadGateway)
			},
		}
	case "string":
		if c.Masquerade.String.Content == "" {
			return nil, fmt.Errorf("masquerade.string.content empty string content")
		}
		if c.Masquerade.String.StatusCode != 0 &&
			(c.Masquerade.String.StatusCode < 200 ||
				c.Masquerade.String.StatusCode > 599 ||
				c.Masquerade.String.StatusCode == 233) {
			// 233 is reserved for Hysteria authentication
			return nil, fmt.Errorf("masquerade.string.statusCode invalid status code (must be 200-599, except 233)")
		}
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for k, v := range c.Masquerade.String.Headers {
				w.Header().Set(k, v)
			}
			if c.Masquerade.String.StatusCode != 0 {
				w.WriteHeader(c.Masquerade.String.StatusCode)
			} else {
				w.WriteHeader(http.StatusOK) // Use 200 OK by default
			}
			_, _ = w.Write([]byte(c.Masquerade.String.Content))
		})
	default:
		return nil, fmt.Errorf("masquerade.type unsupported masquerade type")
	}
	MasqHandler := &masqHandlerLogWrapper{H: handler, QUIC: true, Logger: n.Logger}

	if c.Masquerade.ListenHTTP != "" || c.Masquerade.ListenHTTPS != "" {
		if c.Masquerade.ListenHTTP != "" && c.Masquerade.ListenHTTPS == "" {
			return nil, fmt.Errorf("masquerade.listenHTTPS having only HTTP server without HTTPS is not supported")
		}
		// The upstream masq.MasqTCPServer exposes no way to stop it,
		// so run equivalent http.Servers ourselves and keep the
		// handles on the node; DelNode shuts them down instead of
		// leaking the listen ports forever.
		n.startMasqTCPServers(tlsconfig, conn, c, handler)
	}

	return MasqHandler, nil
}

// startMasqTCPServers binds and serves the optional TCP masquerade
// HTTP/HTTPS listeners. A bind failure is logged but not fatal: the
// QUIC node itself must keep serving (same availability semantics as
// the previous fire-and-forget goroutine).
func (n *Hysteria2node) startMasqTCPServers(tlsconfig *server.TLSConfig, conn net.PacketConn, c *serverConfig, handler http.Handler) {
	quicPort := extractPortFromAddr(conn.LocalAddr().String())
	httpsPort := extractPortFromAddr(c.Masquerade.ListenHTTPS)
	tcpHandler := &masqHandlerLogWrapper{H: handler, QUIC: false, Logger: n.Logger}

	serve := func(addr string, srv *http.Server, tlsConf *tls.Config) {
		ln, err := correctnet.Listen("tcp", addr)
		if err != nil {
			n.Logger.Error("failed to listen masquerade TCP",
				zap.String("listen", addr), zap.Error(err))
			return
		}
		n.masqMu.Lock()
		n.masqServers = append(n.masqServers, srv)
		n.masqMu.Unlock()
		go func() {
			var err error
			if tlsConf != nil {
				srv.TLSConfig = tlsConf
				err = srv.ServeTLS(ln, "", "")
			} else {
				err = srv.Serve(ln)
			}
			if err != nil && err != http.ErrServerClosed {
				n.Logger.Error("failed to serve masquerade HTTP(S)",
					zap.String("listen", addr), zap.Error(err))
			}
		}()
	}

	if c.Masquerade.ListenHTTP != "" {
		httpHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.Masquerade.ForceHTTPS {
				if httpsPort == 0 || httpsPort == 443 {
					// Omit port if it's the default
					http.Redirect(w, r, "https://"+r.Host+r.RequestURI, http.StatusMovedPermanently)
				} else {
					http.Redirect(w, r, fmt.Sprintf("https://%s:%d%s", r.Host, httpsPort, r.RequestURI), http.StatusMovedPermanently)
				}
				return
			}
			tcpHandler.ServeHTTP(newAltSvcHijackResponseWriter(w, quicPort), r)
		})
		n.Logger.Info("masquerade HTTP server up and running", zap.String("listen", c.Masquerade.ListenHTTP))
		serve(c.Masquerade.ListenHTTP, masqHTTPServer(httpHandler), nil)
	}
	if c.Masquerade.ListenHTTPS != "" {
		httpsHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tcpHandler.ServeHTTP(newAltSvcHijackResponseWriter(w, quicPort), r)
		})
		n.Logger.Info("masquerade HTTPS server up and running", zap.String("listen", c.Masquerade.ListenHTTPS))
		serve(c.Masquerade.ListenHTTPS, masqHTTPServer(httpsHandler), &tls.Config{
			Certificates:   tlsconfig.Certificates,
			GetCertificate: tlsconfig.GetCertificate,
		})
	}
}

// masqHTTPServer builds a masquerade TCP server with timeouts:
// the masquerade ports are public, and a bare http.Server lets
// slow-loris clients hold connections/goroutines/fds forever.
func masqHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

// stopMasqTCPServers shuts down the TCP masquerade servers started
// for this node, releasing their listen ports.
func (n *Hysteria2node) stopMasqTCPServers() {
	n.masqMu.Lock()
	servers := n.masqServers
	n.masqServers = nil
	n.masqMu.Unlock()
	for _, srv := range servers {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
		cancel()
	}
}

// altSvcHijackResponseWriter mirrors the upstream masq package: it
// forces the Alt-Svc header to advertise this node's QUIC port.
type altSvcHijackResponseWriter struct {
	Port int
	http.ResponseWriter
}

func (w *altSvcHijackResponseWriter) WriteHeader(statusCode int) {
	w.Header().Set("Alt-Svc", fmt.Sprintf(`h3=":%d"; ma=2592000`, w.Port))
	w.ResponseWriter.WriteHeader(statusCode)
}

type altSvcHijackResponseWriterHijacker struct {
	altSvcHijackResponseWriter
}

func (w *altSvcHijackResponseWriterHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.ResponseWriter.(http.Hijacker).Hijack()
}

func newAltSvcHijackResponseWriter(w http.ResponseWriter, port int) http.ResponseWriter {
	if _, ok := w.(http.Hijacker); ok {
		return &altSvcHijackResponseWriterHijacker{
			altSvcHijackResponseWriter: altSvcHijackResponseWriter{
				Port:           port,
				ResponseWriter: w,
			},
		}
	}
	return &altSvcHijackResponseWriter{
		Port:           port,
		ResponseWriter: w,
	}
}

func (n *Hysteria2node) getHyConfig(info *panel.NodeInfo, config *conf.Options, c *serverConfig) (*server.Config, error) {
	tls, err := n.getTLSConfig(config)
	if err != nil {
		return nil, err
	}
	quic, err := n.getQUICConfig(c)
	if err != nil {
		return nil, err
	}
	conn, err := n.getConn(info, config)
	if err != nil {
		return nil, err
	}
	// From here on the UDP port is bound: any failure must release
	// it (and any masquerade TCP servers already started), or the
	// next AddNode retry fails to bind the same port.
	sniff, err := n.getRequestHook(c)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	Outbound, err := n.getOutboundConfig(c, info.RawDNS, config.SendIP)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	Masq, err := n.getMasqHandler(tls, conn, c)
	if err != nil {
		n.stopMasqTCPServers()
		_ = conn.Close()
		return nil, err
	}
	return &server.Config{
		TLSConfig:             *tls,
		QUICConfig:            *quic,
		StatelessResetKey:     reloadKeys.forListener(conn.LocalAddr()),
		Conn:                  conn,
		RequestHook:           sniff,
		Outbound:              &limitOutbound{tag: n.Tag, next: Outbound},
		BandwidthConfig:       *n.getBandwidthConfig(info),
		IgnoreClientBandwidth: info.Hysteria2.Ignore_Client_Bandwidth,
		DisableUDP:            c.DisableUDP,
		UDPIdleTimeout:        c.UDPIdleTimeout,
		EventLogger:           n.EventLogger,
		TrafficLogger:         n.TrafficLogger,
		MasqHandler:           Masq,
	}, nil
}

func extractPortFromAddr(addr string) int {
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return 0
	}
	return port
}

func formatAddress(ip string, port int) string {
	// JoinHostPort handles IPv6 bracketing (and an already
	// bracketed "[::1]" copied from a URL, which the old
	// Sprintf turned into the unresolvable "[[::1]]:port").
	ip = strings.TrimSpace(ip)
	if len(ip) >= 2 && ip[0] == '[' && ip[len(ip)-1] == ']' {
		ip = ip[1 : len(ip)-1]
	}
	return net.JoinHostPort(ip, strconv.Itoa(port))
}

// directOutboundWithSendIP builds a direct outbound bound to
// sendAddr. The mode is forced to the address family: binding
// only IPv4 while still allowing IPv6 destinations would leak
// egress through the unbound family. An explicit bindIPv4/6 or
// bindDevice in the server config conflicts with SendIP and is
// rejected rather than silently overriding either.
func directOutboundWithSendIP(c serverConfigOutboundDirect, sendAddr net.IP) (outbounds.PluggableOutbound, error) {
	if c.BindIPv4 != "" || c.BindIPv6 != "" || c.BindDevice != "" {
		return nil, fmt.Errorf("hysteria2 core: SendIP conflicts with outbounds.direct bindIPv4/bindIPv6/bindDevice")
	}
	// An explicit mode pinning the other family conflicts;
	// auto/64/46 are tightened to the SendIP family below.
	switch strings.ToLower(c.Mode) {
	case "", "auto", "64", "46":
	case "4":
		if sendAddr.To4() == nil {
			return nil, fmt.Errorf("hysteria2 core: SendIP is IPv6 but outbounds.direct mode is 4")
		}
	case "6":
		if sendAddr.To4() != nil {
			return nil, fmt.Errorf("hysteria2 core: SendIP is IPv4 but outbounds.direct mode is 6")
		}
	default:
		return nil, fmt.Errorf("hysteria2 core: unknown outbounds.direct mode %q", c.Mode)
	}
	if ip4 := sendAddr.To4(); ip4 != nil {
		return outbounds.NewDirectOutboundBindToIPs(outbounds.DirectOutboundMode4, ip4, nil)
	}
	return outbounds.NewDirectOutboundBindToIPs(outbounds.DirectOutboundMode6, nil, sendAddr)
}
