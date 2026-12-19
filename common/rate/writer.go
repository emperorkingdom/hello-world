package rate

import (
	"time"

	"github.com/juju/ratelimit"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
)

type Writer struct {
	writer  buf.Writer
	limiter *ratelimit.Bucket
}

func NewRateLimitWriter(writer buf.Writer, limiter *ratelimit.Bucket) buf.Writer {
	return &Writer{
		writer:  writer,
		limiter: limiter,
	}
}

func (w *Writer) Close() error {
	return common.Close(w.writer)
}

func (w *Writer) WriteMultiBuffer(mb buf.MultiBuffer) error {
	w.limiter.Wait(int64(mb.Len()))
	return w.writer.WriteMultiBuffer(mb)
}

type TimeoutReader struct {
	reader  buf.TimeoutReader
	limiter *ratelimit.Bucket
}

func NewRateLimitTimeoutReader(reader buf.TimeoutReader, limiter *ratelimit.Bucket) buf.TimeoutReader {
	return &TimeoutReader{
		reader:  reader,
		limiter: limiter,
	}
}

func (r *TimeoutReader) ReadMultiBuffer() (buf.MultiBuffer, error) {
	mb, err := r.reader.ReadMultiBuffer()
	if err == nil && mb.Len() > 0 {
		r.limiter.Wait(int64(mb.Len()))
	}
	return mb, err
}

func (r *TimeoutReader) ReadMultiBufferTimeout(timeout time.Duration) (buf.MultiBuffer, error) {
	mb, err := r.reader.ReadMultiBufferTimeout(timeout)
	if err == nil && mb.Len() > 0 {
		r.limiter.Wait(int64(mb.Len()))
	}
	return mb, err
}
