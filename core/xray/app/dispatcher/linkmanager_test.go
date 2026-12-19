package dispatcher

import (
	"sync"
	"testing"

	"github.com/xtls/xray-core/common/buf"
)

type fakeWriter struct{ closed bool }

func (w *fakeWriter) WriteMultiBuffer(buf.MultiBuffer) error { return nil }
func (w *fakeWriter) Close() error                           { w.closed = true; return nil }

type fakeReader struct{ interrupted bool }

func (r *fakeReader) ReadMultiBuffer() (buf.MultiBuffer, error) { return nil, nil }
func (r *fakeReader) Interrupt()                                { r.interrupted = true }

// After CloseAll (user deleted), AddLink must fail so an in-flight
// connection that passed the limiter check before deletion cannot
// survive by registering afterwards.
func TestLinkManagerTombstone(t *testing.T) {
	lm := &LinkManager{links: make(map[*ManagedWriter]buf.Reader)}
	w1 := &ManagedWriter{writer: &fakeWriter{}, manager: lm}
	r1 := &fakeReader{}
	if !lm.AddLink(w1, r1) {
		t.Fatal("AddLink on live manager failed")
	}
	lm.CloseAll()
	if !w1.writer.(*fakeWriter).closed || !r1.interrupted {
		t.Fatal("CloseAll did not close/interrupt live link")
	}
	if !lm.Closed() {
		t.Fatal("manager not marked closed")
	}
	w2 := &ManagedWriter{writer: &fakeWriter{}, manager: lm}
	if lm.AddLink(w2, &fakeReader{}) {
		t.Fatal("AddLink after CloseAll succeeded: deleted user connection survives")
	}
	// CloseAll is idempotent.
	lm.CloseAll()
}

// ResetLinkManager replaces only a closed tombstone.
func TestResetLinkManager(t *testing.T) {
	d := &DefaultDispatcher{}
	lm := d.linkManagerFor("tag|u1")
	if d.linkManagerFor("tag|u1") != lm {
		t.Fatal("linkManagerFor not stable")
	}
	// Live manager: reset is a no-op.
	d.ResetLinkManager("tag|u1")
	if d.linkManagerFor("tag|u1") != lm {
		t.Fatal("live manager replaced by reset")
	}
	lm.CloseAll()
	d.ResetLinkManager("tag|u1")
	fresh := d.linkManagerFor("tag|u1")
	if fresh == lm || fresh.Closed() {
		t.Fatal("tombstone not replaced with fresh manager")
	}
	w := &ManagedWriter{writer: &fakeWriter{}, manager: fresh}
	if !fresh.AddLink(w, &fakeReader{}) {
		t.Fatal("AddLink on fresh manager failed")
	}
	// The old tombstone still rejects.
	if lm.AddLink(&ManagedWriter{writer: &fakeWriter{}, manager: lm}, &fakeReader{}) {
		t.Fatal("old tombstone accepted a link after reset")
	}
	// Unknown email: no-op, does not create an entry.
	d.ResetLinkManager("tag|nobody")
	if _, ok := d.LinkManagers.Load("tag|nobody"); ok {
		t.Fatal("reset created entry for unknown user")
	}
}

// Concurrent AddLink/RemoveWriter/CloseAll must not race or panic
// (map access). Run with -race.
func TestLinkManagerConcurrent(t *testing.T) {
	lm := &LinkManager{links: make(map[*ManagedWriter]buf.Reader)}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				w := &ManagedWriter{writer: &fakeWriter{}, manager: lm}
				lm.AddLink(w, &fakeReader{})
				lm.RemoveWriter(w)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 50; j++ {
			lm.CloseAll()
		}
	}()
	wg.Wait()
	if !lm.Closed() {
		t.Fatal("manager should be closed after CloseAll churn")
	}
}

// Rejection log throttle: first emits, repeats within the window
// are suppressed and counted.
func TestLogRejectThrottled(t *testing.T) {
	d := &DefaultDispatcher{}
	var emitted []string
	emit := func(msg string) { emitted = append(emitted, msg) }
	for i := 0; i < 10; i++ {
		d.logRejectThrottled("tag", "limited", "Limited u by ip", emit)
	}
	if len(emitted) != 1 {
		t.Fatalf("emitted=%v, want exactly 1", emitted)
	}
	// Different kind/tag not suppressed.
	d.logRejectThrottled("tag", "domain-rule", "domain reject", emit)
	d.logRejectThrottled("other", "limited", "Limited u by ip", emit)
	if len(emitted) != 3 {
		t.Fatalf("emitted=%v, want 3", emitted)
	}
}
