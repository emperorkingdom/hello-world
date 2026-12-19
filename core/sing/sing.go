package sing

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/log"

	"github.com/emperorkingdom/hello-world/common/logrotate"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json"
)

var _ vCore.Core = (*Sing)(nil)

type DNSConfig struct {
	Servers []map[string]interface{} `json:"servers"`
	Rules   []map[string]interface{} `json:"rules"`
}

type Sing struct {
	box                       *box.Box
	ctx                       context.Context
	hookServer                *HookServer
	router                    adapter.Router
	logFactory                log.Factory
	users                     *UserMap
	nodeReportMinTrafficBytes map[string]int64
	logWriter                 *logrotate.Writer
	sendIPOutbounds           map[string]string // node tag -> SendIP
}

type UserMap struct {
	uidMap  map[string]int
	mapLock sync.RWMutex
}

func init() {
	vCore.RegisterCore("sing", New)
}

func New(c *conf.CoreConfig) (vCore.Core, error) {
	if c.SingConfig == nil {
		c.SingConfig = conf.NewSingConfig()
	}
	ctx := context.Background()
	ctx = box.Context(ctx, include.InboundRegistry(), include.OutboundRegistry(), include.EndpointRegistry(), include.DNSTransportRegistry(), include.ServiceRegistry(), include.CertificateProviderRegistry())
	options := option.Options{}
	if len(c.SingConfig.OriginalPath) != 0 {
		data, err := os.ReadFile(c.SingConfig.OriginalPath)
		if err != nil {
			return nil, fmt.Errorf("read original config error: %s", err)
		}
		options, err = json.UnmarshalExtendedContext[option.Options](ctx, data)
		if err != nil {
			return nil, fmt.Errorf("unmarshal original config error: %s", err)
		}
	}
	options.Log = &option.LogOptions{
		Disabled:  c.SingConfig.LogConfig.Disabled,
		Level:     c.SingConfig.LogConfig.Level,
		Timestamp: c.SingConfig.LogConfig.Timestamp,
		Output:    c.SingConfig.LogConfig.Output,
	}
	options.NTP = &option.NTPOptions{
		Enabled:       c.SingConfig.NtpConfig.Enable,
		WriteToSystem: true,
		ServerOptions: option.ServerOptions{
			Server:     c.SingConfig.NtpConfig.Server,
			ServerPort: c.SingConfig.NtpConfig.ServerPort,
		},
	}
	// File log output goes through a rotating writer: sing-box
	// otherwise appends to Log.Output without bound until the
	// disk fills. Acquiring here also surfaces an unwritable
	// path at core construction instead of box start.
	var logWriter *logrotate.Writer
	var err error
	if out := c.SingConfig.LogConfig.Output; !c.SingConfig.LogConfig.Disabled &&
		out != "" && out != "stdout" && out != "stderr" {
		logWriter, err = logrotate.Acquire(out, 0o644)
		if err != nil {
			return nil, fmt.Errorf("open sing log file error: %s", err)
		}
	}
	// Do not clobber SING_DNS_PATH: cmd/server reads it after the
	// cores start to watch the DNS file for changes.
	b, err := box.New(box.Options{
		Context:   ctx,
		Options:   options,
		LogWriter: logWriter,
	})
	if err != nil {
		if logWriter != nil {
			_ = logWriter.Close()
		}
		return nil, err
	}
	hs := &HookServer{
		counter: sync.Map{},
	}
	b.Router().AppendTracker(hs)
	return &Sing{
		ctx:        b.Router().GetCtx(),
		box:        b,
		hookServer: hs,
		router:     b.Router(),
		logFactory: b.LogFactory(),
		users: &UserMap{
			uidMap: make(map[string]int),
		},
		nodeReportMinTrafficBytes: make(map[string]int64),
		logWriter:                 logWriter,
		sendIPOutbounds:           make(map[string]string),
	}, nil
}

func (b *Sing) Start() error {
	return b.box.Start()
}

func (b *Sing) Close() error {
	err := b.box.Close()
	if b.logWriter != nil {
		_ = b.logWriter.Close()
		b.logWriter = nil
	}
	return err
}

func (b *Sing) Protocols() []string {
	return []string{
		"vmess",
		"vless",
		"shadowsocks",
		"trojan",
		"tuic",
		"anytls",
		"hysteria",
		"hysteria2",
	}
}

func (b *Sing) Type() string {
	return "sing"
}
