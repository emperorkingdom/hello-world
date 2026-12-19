package xray

import (
	"log"
	"os"
	"sync"

	"github.com/emperorkingdom/hello-world/common/logrotate"
	applog "github.com/xtls/xray-core/app/log"
	clog "github.com/xtls/xray-core/common/log"
)

// Xray's file log writer appends without bound; an access log
// (one line per connection) eventually fills the disk, after
// which cert renewal, DNS/geo writes and everything else fail.
// Register a rotating creator for LogType_File: same 0600 perm
// and same timestamp prefix as xray's own writer, but capped at
// logrotate.DefaultMaxBytes with one .1 backup. The registry is
// process-global and creators only receive a path, so access and
// error logs (and several xray cores) share the cap; identical
// paths share one writer via logrotate.Acquire dedup.
var registerLogRotateOnce sync.Once

func registerRotatingFileLog() {
	registerLogRotateOnce.Do(func() {
		_ = applog.RegisterHandlerCreator(applog.LogType_File,
			func(_ applog.LogType, options applog.HandlerCreatorOptions) (clog.Handler, error) {
				// Probe acquire+release so an unwritable path
				// still fails fast at core construction, like
				// xray's CreateFileLogWriter open+close check.
				probe, err := logrotate.Acquire(options.Path, 0o600)
				if err != nil {
					return nil, err
				}
				_ = probe.Close()
				path := options.Path
				creator := func() clog.Writer {
					w, err := logrotate.Acquire(path, 0o600)
					if err != nil {
						// Never return nil (silently dropped
						// logs): fall back to stderr with the
						// same timestamp format.
						return &rotatingLogWriter{logger: log.New(os.Stderr, "", log.Ldate|log.Ltime|log.Lmicroseconds)}
					}
					return &rotatingLogWriter{
						w:      w,
						logger: log.New(w, "", log.Ldate|log.Ltime|log.Lmicroseconds),
					}
				}
				return clog.NewLogger(creator), nil
			})
	})
}

type rotatingLogWriter struct {
	w      *logrotate.Writer // nil on stderr fallback
	logger *log.Logger
}

func (w *rotatingLogWriter) Write(s string) error {
	return w.logger.Output(2, s)
}

func (w *rotatingLogWriter) Close() error {
	if w.w == nil {
		return nil
	}
	return w.w.Close()
}
