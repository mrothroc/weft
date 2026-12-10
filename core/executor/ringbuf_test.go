package executor

import (
	"bytes"
	"sync"
	"testing"
)

func TestRingBuffer_BasicWrite(t *testing.T) {
	rb := NewRingBuffer(10)

	n, err := rb.Write([]byte("hello"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 5 {
		t.Fatalf("expected n=5, got %d", n)
	}
	if rb.Len() != 5 {
		t.Fatalf("expected Len()=5, got %d", rb.Len())
	}
	if got := string(rb.Bytes()); got != "hello" {
		t.Fatalf("expected %q, got %q", "hello", got)
	}
}

func TestRingBuffer_ExactFill(t *testing.T) {
	rb := NewRingBuffer(5)
	rb.Write([]byte("abcde"))

	if rb.Len() != 5 {
		t.Fatalf("expected Len()=5, got %d", rb.Len())
	}
	if got := string(rb.Bytes()); got != "abcde" {
		t.Fatalf("expected %q, got %q", "abcde", got)
	}
}

func TestRingBuffer_WrapAround(t *testing.T) {
	rb := NewRingBuffer(5)
	rb.Write([]byte("abcde"))
	rb.Write([]byte("fg"))

	// Buffer should contain "cdefg" (oldest 'ab' overwritten)
	if rb.Len() != 5 {
		t.Fatalf("expected Len()=5, got %d", rb.Len())
	}
	if got := string(rb.Bytes()); got != "cdefg" {
		t.Fatalf("expected %q, got %q", "cdefg", got)
	}
}

func TestRingBuffer_OversizedWrite(t *testing.T) {
	rb := NewRingBuffer(5)
	rb.Write([]byte("abcdefghij"))

	// Only last 5 bytes should be kept.
	if got := string(rb.Bytes()); got != "fghij" {
		t.Fatalf("expected %q, got %q", "fghij", got)
	}
}

func TestRingBuffer_MultipleSmallWrites(t *testing.T) {
	rb := NewRingBuffer(8)
	rb.Write([]byte("ab"))
	rb.Write([]byte("cd"))
	rb.Write([]byte("ef"))
	rb.Write([]byte("gh"))

	if got := string(rb.Bytes()); got != "abcdefgh" {
		t.Fatalf("expected %q, got %q", "abcdefgh", got)
	}

	// One more write should wrap.
	rb.Write([]byte("ij"))
	if got := string(rb.Bytes()); got != "cdefghij" {
		t.Fatalf("expected %q, got %q", "cdefghij", got)
	}
}

func TestRingBuffer_Tail(t *testing.T) {
	rb := NewRingBuffer(10)
	rb.Write([]byte("abcdefghij"))

	if got := string(rb.Tail(3)); got != "hij" {
		t.Fatalf("expected %q, got %q", "hij", got)
	}
	if got := string(rb.Tail(10)); got != "abcdefghij" {
		t.Fatalf("expected %q, got %q", "abcdefghij", got)
	}
	// Tail larger than content returns all.
	if got := string(rb.Tail(20)); got != "abcdefghij" {
		t.Fatalf("expected %q, got %q", "abcdefghij", got)
	}
}

func TestRingBuffer_TailAfterWrap(t *testing.T) {
	rb := NewRingBuffer(5)
	rb.Write([]byte("abcdefgh"))

	// Buffer contains "defgh".
	if got := string(rb.Tail(3)); got != "fgh" {
		t.Fatalf("expected %q, got %q", "fgh", got)
	}
}

func TestRingBuffer_Empty(t *testing.T) {
	rb := NewRingBuffer(10)

	if rb.Len() != 0 {
		t.Fatalf("expected Len()=0, got %d", rb.Len())
	}
	if got := rb.Bytes(); len(got) != 0 {
		t.Fatalf("expected empty bytes, got %q", got)
	}
	if got := rb.Tail(5); len(got) != 0 {
		t.Fatalf("expected empty tail, got %q", got)
	}
}

func TestRingBuffer_EmptyWrite(t *testing.T) {
	rb := NewRingBuffer(10)
	n, err := rb.Write([]byte{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected n=0, got %d", n)
	}
	if rb.Len() != 0 {
		t.Fatalf("expected Len()=0, got %d", rb.Len())
	}
}

func TestRingBuffer_Reset(t *testing.T) {
	rb := NewRingBuffer(10)
	rb.Write([]byte("hello"))
	rb.Reset()

	if rb.Len() != 0 {
		t.Fatalf("expected Len()=0 after reset, got %d", rb.Len())
	}
	if got := rb.Bytes(); len(got) != 0 {
		t.Fatalf("expected empty after reset, got %q", got)
	}
}

func TestRingBuffer_DefaultSize(t *testing.T) {
	rb := NewRingBuffer(0)
	if rb.size != 256*1024 {
		t.Fatalf("expected default size 256KB, got %d", rb.size)
	}

	rb2 := NewRingBuffer(-1)
	if rb2.size != 256*1024 {
		t.Fatalf("expected default size 256KB for negative, got %d", rb2.size)
	}
}

func TestRingBuffer_ConcurrentWrites(t *testing.T) {
	rb := NewRingBuffer(1024)
	var wg sync.WaitGroup
	data := bytes.Repeat([]byte("x"), 100)

	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				rb.Write(data)
			}
		}()
	}
	wg.Wait()

	// Should not panic. Buffer should have valid data.
	got := rb.Bytes()
	if len(got) != 1024 {
		t.Fatalf("expected buffer full at 1024 bytes, got %d", len(got))
	}
}

func TestRingBuffer_ImplementsWriter(t *testing.T) {
	var _ interface{ Write([]byte) (int, error) } = (*RingBuffer)(nil)
}
