package dispatcher

import (
	sync "sync"

	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
)

type ManagedWriter struct {
	writer  buf.Writer
	manager *LinkManager
}

func (w *ManagedWriter) WriteMultiBuffer(mb buf.MultiBuffer) error {
	return w.writer.WriteMultiBuffer(mb)
}

func (w *ManagedWriter) Close() error {
	w.manager.RemoveWriter(w)
	return common.Close(w.writer)
}

// LinkManager tracks one user's live links so DelUsers/DelNode can
// interrupt them. CloseAll marks the manager closed permanently:
// it stays in the dispatcher's map as a tombstone so a connection
// that passed the limiter check just before the user was deleted
// cannot register a fresh manager afterwards and survive deletion
// (and leak the map entry). AddUsers replaces a closed manager
// with a fresh one when the user is re-added.
type LinkManager struct {
	links  map[*ManagedWriter]buf.Reader
	closed bool
	mu     sync.Mutex
}

// AddLink registers a link; it returns false if the manager is
// already closed (user/node deleted), in which case the caller
// must reject the connection.
func (m *LinkManager) AddLink(writer *ManagedWriter, reader buf.Reader) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	if m.links == nil {
		m.links = make(map[*ManagedWriter]buf.Reader)
	}
	m.links[writer] = reader
	return true
}

func (m *LinkManager) RemoveWriter(writer *ManagedWriter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.links, writer)
}

// Closed reports whether CloseAll has run.
func (m *LinkManager) Closed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func (m *LinkManager) CloseAll() {
	// Snapshot under lock, close outside it: ManagedWriter.Close
	// calls RemoveWriter which takes the same lock. Iterating the
	// map unlocked raced with AddLink/RemoveWriter (fatal error).
	m.mu.Lock()
	links := m.links
	m.links = make(map[*ManagedWriter]buf.Reader)
	m.closed = true
	m.mu.Unlock()
	for w, r := range links {
		common.Close(w)
		common.Interrupt(r)
	}
}
