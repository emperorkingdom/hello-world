package cmd

import (
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
	"github.com/emperorkingdom/hello-world/node"
	log "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

var (
	config string
	watch  bool
)

var serverCommand = cobra.Command{
	Use:   "server",
	Short: "Run V2bX server",
	Run:   serverHandle,
	Args:  cobra.NoArgs,
}

func init() {
	serverCommand.PersistentFlags().
		StringVarP(&config, "config", "c",
			"/etc/V2bX/config.json", "config file path")
	serverCommand.PersistentFlags().
		BoolVarP(&watch, "watch", "w",
			true, "watch file path change")
	command.AddCommand(&serverCommand)
}

// parseLogLevel normalizes a config Log.Level. Case/whitespace
// variants and the common "warning" spelling previously fell
// through silently, leaving the level at info while the operator
// believed debug/error logging was on. Unknown values report
// ok=false so the caller can warn instead of guessing.
func parseLogLevel(s string) (log.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "info":
		return log.InfoLevel, true
	case "debug":
		return log.DebugLevel, true
	case "trace":
		return log.TraceLevel, true
	case "warn", "warning":
		return log.WarnLevel, true
	case "error":
		return log.ErrorLevel, true
	case "fatal":
		return log.FatalLevel, true
	case "panic":
		return log.PanicLevel, true
	default:
		return log.InfoLevel, false
	}
}

func applyLogLevel(s string) {
	level, ok := parseLogLevel(s)
	if !ok {
		log.WithField("level", s).Warn("unknown Log.Level, using info (want debug/info/warn/error)")
	}
	log.SetLevel(level)
}

func serverHandle(_ *cobra.Command, _ []string) {
	showVersion()
	c := conf.New()
	err := c.LoadFromPath(config)
	if err != nil {
		log.WithField("err", err).Error("Load config file failed")
		os.Exit(1)
	}
	applyLogLevel(c.LogConfig.Level)
	if c.LogConfig.Output != "" {
		f, err := os.OpenFile(c.LogConfig.Output, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			log.WithField("err", err).Error("Open log file failed, using stdout instead")
		} else {
			defer f.Close()
			log.SetOutput(f)
		}
	}
	limiter.Init()
	log.Info("Start V2bX...")
	vc, err := vCore.NewCore(c.CoresConfig)
	if err != nil {
		log.WithField("err", err).Error("new core failed")
		os.Exit(1)
	}
	err = vc.Start()
	if err != nil {
		log.WithField("err", err).Error("Start core failed")
		os.Exit(1)
	}
	// Close whichever core is current at exit (reload replaces vc;
	// a plain defer vc.Close() would capture the original core).
	defer func() { _ = vc.Close() }()
	log.Info("Core ", vc.Type(), " started")
	nodes := node.New()
	err = nodes.Start(c.NodeConfig, vc)
	if err != nil {
		log.WithField("err", err).Error("Run nodes failed")
		os.Exit(1)
	}
	log.Info("Nodes started")
	xdns := os.Getenv("XRAY_DNS_PATH")
	sdns := os.Getenv("SING_DNS_PATH")
	// reloadMu serializes config reload (watch goroutine) against
	// shutdown (signal path): both close/start nodes and swap vc,
	// and racing them could double-close controllers or leak the
	// freshly started core.
	var reloadMu sync.Mutex
	if watch {
		err = c.Watch(config, xdns, sdns, func() {
			reloadMu.Lock()
			defer reloadMu.Unlock()
			nodes.Close()
			err = vc.Close()
			if err != nil {
				log.WithField("err", err).Error("Restart node failed")
			}
			vc, err = vCore.NewCore(c.CoresConfig)
			if err != nil {
				// Old core/nodes are already closed; exiting lets
				// systemd restart with the new config instead of
				// the process idling with no nodes running.
				log.WithField("err", err).Error("New core failed, exiting for restart")
				os.Exit(1)
			}
			err = vc.Start()
			if err != nil {
				log.WithField("err", err).Error("Start core failed, exiting for restart")
				os.Exit(1)
			}
			log.Info("Core ", vc.Type(), " restarted")
			err = nodes.Start(c.NodeConfig, vc)
			if err != nil {
				log.WithField("err", err).Error("Run nodes failed, exiting for restart")
				os.Exit(1)
			}
			log.Info("Nodes restarted")
			runtime.GC()
		})
		if err != nil {
			log.WithField("err", err).Error("start watch failed")
			os.Exit(1)
		}
	}
	// clear memory
	runtime.GC()
	// wait exit signal
	{
		osSignals := make(chan os.Signal, 1)
		signal.Notify(osSignals, syscall.SIGINT, syscall.SIGTERM)
		<-osSignals
		reloadMu.Lock()
		// Close nodes first so controllers can drain and report
		// their final traffic before the core goes away.
		nodes.Close()
		reloadMu.Unlock()
	}
}
