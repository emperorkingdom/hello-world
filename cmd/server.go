package cmd

import (
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/emperorkingdom/hello-world/common/logrotate"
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
	initialLogOutput := c.LogConfig.Output
	if initialLogOutput != "" {
		// Size-capped rotation: a plain append file grew without
		// bound until the disk filled, after which cert renewal,
		// DNS/geo writes and everything else started failing.
		// (Stdout/journald, the default, already rotates.)
		w, err := logrotate.Acquire(initialLogOutput, 0o644)
		if err != nil {
			log.WithField("err", err).Error("Open log file failed, using stdout instead")
		} else {
			defer w.Close()
			log.SetOutput(w)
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
		_ = vc.Close()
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
		_ = vc.Close()
		os.Exit(1)
	}
	log.Info("Nodes started")
	xdns := os.Getenv("XRAY_DNS_PATH")
	sdns := os.Getenv("SING_DNS_PATH")
	// gate serializes config reload (watch goroutine) against
	// shutdown (signal path): both close/start nodes and swap vc,
	// and racing them could double-close controllers or leak the
	// freshly started core. It also remembers shutdown has begun:
	// the mutex alone did not stop a reload that was queued in
	// the watcher from starting *after* nodes.Close() returned
	// and the signal path unlocked, resurrecting nodes/core while
	// the deferred vc.Close() and process exit were in flight.
	var gate lifecycleGate
	// reloadFromDisk is the single serialized reload path shared
	// by the file watcher and SIGHUP: load into a temp first (a
	// broken config keeps the running one), then restart nodes
	// and core under the lifecycle gate.
	reloadFromDisk := func(reason string) {
		gate.reload(func() {
			nc := conf.New()
			if err := nc.LoadFromPath(config); err != nil {
				log.WithField("err", err).Error("reload config error, keep old config")
				return
			}
			*c = *nc
			log.WithField("reason", reason).Info("reloading config...")
			applyLogLevel(c.LogConfig.Level)
			if c.LogConfig.Output != initialLogOutput {
				log.Warn("Log.Output change requires a restart to take effect")
			}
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
			log.Info("reload config success")
		})
	}
	if watch {
		err = c.Watch(config, xdns, sdns, func() { reloadFromDisk("file changed") })
		if err != nil {
			log.WithField("err", err).Error("start watch failed")
			os.Exit(1)
		}
	}
	// SIGHUP reloads the config instead of terminating (the Go
	// default): systemd reload, logrotate postrotate and operator
	// habit all send SIGHUP expecting a daemon to re-read its
	// config, and killing the node process on it dropped every
	// user until systemd restarted it. Reloads serialize with
	// the file watcher and shutdown through the lifecycle gate;
	// a SIGHUP during shutdown is ignored by the gate.
	hupSignals := make(chan os.Signal, 1)
	signal.Notify(hupSignals, syscall.SIGHUP)
	defer signal.Stop(hupSignals)
	go func() {
		for range hupSignals {
			reloadFromDisk("SIGHUP")
		}
	}()
	// clear memory
	runtime.GC()
	// wait exit signal
	{
		osSignals := make(chan os.Signal, 2)
		signal.Notify(osSignals, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(osSignals)
		<-osSignals
		// A second signal during shutdown forces exit. Shutdown
		// can legitimately take tens of seconds (final traffic
		// reports against a dead panel, per node), and with
		// signal.Notify still registered the second Ctrl-C /
		// SIGTERM was swallowed, leaving SIGKILL as the only way
		// out before systemd's stop timeout.
		go func() {
			sig := <-osSignals
			log.WithField("signal", sig.String()).Warn("second signal received, forcing exit")
			if sig == syscall.SIGINT {
				os.Exit(130)
			}
			os.Exit(143)
		}()
		gate.shutdown(func() {
			// Close nodes first so controllers can drain and
			// report their final traffic before the core goes
			// away (deferred vc.Close above).
			nodes.Close()
		})
	}
}

// lifecycleGate serializes config reload against shutdown and
// latches the shutting-down state so a reload queued before the
// signal cannot run after shutdown has started.
type lifecycleGate struct {
	mu           sync.Mutex
	shuttingDown bool
}

// reload runs fn unless shutdown has begun; reports whether it ran.
func (g *lifecycleGate) reload(fn func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shuttingDown {
		log.Info("config reload skipped: shutdown in progress")
		return false
	}
	fn()
	return true
}

func (g *lifecycleGate) shutdown(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.shuttingDown = true
	fn()
}
