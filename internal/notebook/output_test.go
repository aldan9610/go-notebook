package notebook

import (
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOutputBufferAppendAndString(t *testing.T) {
	b := NewOutputBuffer(100)
	b.AppendString("hola ")
	b.Write([]byte("mundo"))
	assert.Equal(t, "hola mundo", b.String())
	assert.Equal(t, 10, b.Len())
	assert.False(t, b.Truncated())
}

func TestOutputBufferTruncatesAtCap(t *testing.T) {
	b := NewOutputBuffer(16)
	n, err := b.Write([]byte(strings.Repeat("a", 10)))
	assert.NoError(t, err)
	assert.Equal(t, 10, n, "Write reports the full length even when truncating")

	// second write overflows: kept up to the cap, marker added once
	n, err = b.Write([]byte(strings.Repeat("b", 10)))
	assert.NoError(t, err)
	assert.Equal(t, 10, n)
	s := b.String()
	assert.True(t, b.Truncated())
	assert.True(t, strings.HasPrefix(s, strings.Repeat("a", 10)))
	assert.Equal(t, 1, strings.Count(s, truncationMarker))
	assert.LessOrEqual(t, b.Len(), 16+len(truncationMarker))

	// further writes change nothing
	b.AppendString("más")
	assert.Equal(t, s, b.String())
}

func TestOutputBufferEmptyWrite(t *testing.T) {
	b := NewOutputBuffer(4)
	n, err := b.Write(nil)
	assert.NoError(t, err)
	assert.Equal(t, 0, n)
	assert.False(t, b.Truncated())
}

func TestOutputBufferReset(t *testing.T) {
	b := NewOutputBuffer(4)
	b.Write([]byte("toolong"))
	assert.True(t, b.Truncated())
	b.Reset()
	assert.Empty(t, b.String())
	assert.False(t, b.Truncated())
	b.AppendString("ok")
	assert.Equal(t, "ok", b.String())
}

func TestOutputBufferDefaultCap(t *testing.T) {
	assert.Greater(t, NewOutputBuffer(0).limit, 0)
	assert.Greater(t, NewOutputBuffer(-5).limit, 0)
}

func TestOutputBufferConcurrentAccess(t *testing.T) {
	b := NewOutputBuffer(1 << 20)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				b.AppendString("línea\n")
				_ = b.String()
				_ = b.Truncated()
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 16*500*7, b.Len())
}
