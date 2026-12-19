package conf

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	log "github.com/sirupsen/logrus"
)

// Watch reloads the config when the config file (or a DNS file)
// changes. Parent directories are watched instead of the files
// themselves so atomic-rename edits (vim, sed -i, config management)
// keep being detected after the first replace; events for other
// files in those directories are ignored.
//
// Reloads are debounced with a resetting timer and run serially in
// this goroutine: the previous implementation dropped events that
// arrived within 10s of the previous one (an edit made just after a
// reload started was lost until the next edit) and could run two
// reloads concurrently.
func (p *Conf) Watch(filePath, xDnsPath string, sDnsPath string, reload func()) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("new watcher error: %s", err)
	}
	targets := map[string]bool{}
	dirs := map[string]bool{}
	for _, f := range []string{filePath, xDnsPath, sDnsPath} {
		if f == "" {
			continue
		}
		abs, err := filepath.Abs(f)
		if err != nil {
			abs = f
		}
		targets[abs] = true
		dirs[filepath.Dir(abs)] = true
	}
	for dir := range dirs {
		if err := watcher.Add(dir); err != nil {
			watcher.Close()
			return fmt.Errorf("watch dir error: %s", err)
		}
	}
	go func() {
		defer watcher.Close()
		var timer *time.Timer
		var timerCh <-chan time.Time
		schedule := func() {
			if timer == nil {
				timer = time.NewTimer(5 * time.Second)
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(5 * time.Second)
			}
			timerCh = timer.C
		}
		for {
			select {
			case e, ok := <-watcher.Events:
				if !ok {
					return
				}
				if e.Has(fsnotify.Chmod) {
					continue
				}
				name := strings.TrimSuffix(e.Name, "~")
				abs, err := filepath.Abs(name)
				if err != nil {
					abs = name
				}
				if !targets[abs] {
					continue
				}
				schedule()
			case <-timerCh:
				timerCh = nil
				log.Info("config file changed, reloading...")
				// Load into a temp first: a broken config must
				// not wipe the running config or trigger reload.
				nc := New()
				if err := nc.LoadFromPath(filePath); err != nil {
					log.WithField("err", err).Error("reload config error, keep old config")
					continue
				}
				*p = *nc
				reload()
				log.Info("reload config success")
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				if err != nil {
					log.WithField("err", err).Error("file watcher error")
				}
			}
		}
	}()
	return nil
}
