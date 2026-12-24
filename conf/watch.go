package conf

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	log "github.com/sirupsen/logrus"
)

// Watch invokes reload (debounced) when the config file (or a DNS
// file) changes; loading the new config is the callback's job, so
// the file watcher and SIGHUP share one serialized reload path in
// cmd/server. Parent directories are watched instead of the files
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
	// dirState tracks each watched directory's identity so a
	// directory that is deleted and recreated (or replaced by a
	// rename, e.g. config-management swapping /etc/V2bX) is
	// detected: fsnotify keeps watching the old inode, so without
	// re-adding, every later edit would be silently missed.
	type dirState struct {
		info os.FileInfo // nil while missing/unwatched
	}
	states := make(map[string]*dirState, len(dirs))
	for dir := range dirs {
		st := &dirState{}
		states[dir] = st
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			if err := watcher.Add(dir); err != nil {
				watcher.Close()
				return fmt.Errorf("watch dir error: %s", err)
			}
			st.info = info
		} else {
			// Optional DNS file in a not-yet-created directory:
			// the ticker below adds it when it appears instead
			// of failing startup.
			log.WithField("dir", dir).Warn("watch dir does not exist yet, will retry")
		}
	}
	// Some backends miss writes after a directory replacement. Sample
	// only the configured targets, and capture the initial state before
	// returning so an immediate edit cannot become the baseline.
	files := make(map[string]os.FileInfo, len(targets))
	for name := range targets {
		files[name], _ = os.Stat(name)
	}
	checkFiles := func() bool {
		changed := false
		for name, old := range files {
			current, err := os.Stat(name)
			if err != nil {
				if os.IsNotExist(err) && old != nil {
					files[name] = nil
					changed = true
				}
				continue
			}
			if old == nil || !os.SameFile(old, current) || old.Size() != current.Size() || !old.ModTime().Equal(current.ModTime()) {
				files[name] = current
				changed = true
			}
		}
		return changed
	}
	go func() {
		defer watcher.Close()
		// recheckDirs re-adds directories that vanished or were
		// replaced since the last check. It reports whether any
		// directory was (re)added, meaning changes may have been
		// missed while unwatched and a reload should be scheduled.
		recheckDirs := func() bool {
			changed := false
			for dir, st := range states {
				info, err := os.Stat(dir)
				if err != nil || !info.IsDir() {
					if st.info != nil {
						_ = watcher.Remove(dir)
						st.info = nil
						log.WithField("dir", dir).Warn("watch dir removed, will re-add when it returns")
					}
					continue
				}
				if st.info != nil && os.SameFile(st.info, info) {
					continue
				}
				// New or replaced directory: drop any stale watch
				// on the old inode, then watch the current one.
				_ = watcher.Remove(dir)
				if err := watcher.Add(dir); err != nil {
					log.WithField("err", err).Error("re-add watch dir failed")
					st.info = nil
					continue
				}
				st.info = info
				changed = true
				log.WithField("dir", dir).Info("watch dir (re)added")
			}
			return changed
		}
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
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
			case <-ticker.C:
				dirsChanged := recheckDirs()
				if checkFiles() || dirsChanged {
					schedule()
				}
			case e, ok := <-watcher.Events:
				if !ok {
					return
				}
				if e.Op == fsnotify.Chmod {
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
				files[abs], _ = os.Stat(abs)
				schedule()
			case <-timerCh:
				timerCh = nil
				log.Info("config file changed, reloading...")
				reload()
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
