package notebook

import (
	"bytes"
	"sync"
)

// MaxOutputBytes caps the output kept in memory per cell. Longer output
// is truncated with a marker; the flag is exposed in the snapshot.
const MaxOutputBytes = 1 << 20 // 1 MiB

// truncationMarker is appended once when the cap is reached.
const truncationMarker = "\n… [salida truncada en 1 MiB]"

// OutputBuffer is a concurrency-safe byte buffer with a size cap. The
// runner goroutine streams into it while HTTP handlers read snapshots.
type OutputBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

// NewOutputBuffer creates a buffer keeping at most limit bytes.
func NewOutputBuffer(limit int) *OutputBuffer {
	if limit <= 0 {
		limit = MaxOutputBytes
	}
	return &OutputBuffer{limit: limit}
}

// Write appends p up to the cap. It always reports len(p) bytes written
// so writers never see a short write when the cap is reached.
func (b *OutputBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.appendLocked(p)
	return len(p), nil
}

// AppendString appends a string subject to the cap.
func (b *OutputBuffer) AppendString(s string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.appendLocked([]byte(s))
}

func (b *OutputBuffer) appendLocked(p []byte) {
	room := b.limit - b.buf.Len()
	if room <= 0 {
		// already full (the marker itself may exceed the limit a little)
		if !b.truncated {
			b.buf.WriteString(truncationMarker)
			b.truncated = true
		}
		return
	}
	if len(p) > room {
		b.buf.Write(p[:room])
		b.buf.WriteString(truncationMarker)
		b.truncated = true
		return
	}
	b.buf.Write(p)
}

// String returns the accumulated output.
func (b *OutputBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Len returns the number of buffered bytes.
func (b *OutputBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

// Truncated reports whether output was dropped because of the cap.
func (b *OutputBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// Reset empties the buffer and clears the truncation flag.
func (b *OutputBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
	b.truncated = false
}
