package recorder

import (
	"reflect"
	"testing"

	"github.com/pion/rtp"
)

func pkt(seq uint16) *rtp.Packet {
	return &rtp.Packet{
		Header:  rtp.Header{SequenceNumber: seq},
		Payload: []byte{byte(seq), byte(seq >> 8)}, // non-empty so writers accept it
	}
}

// seqsOf extracts the sequence numbers from a slice of packets.
func seqsOf(pkts []*rtp.Packet) []uint16 {
	out := make([]uint16, 0, len(pkts))
	for _, p := range pkts {
		out = append(out, p.SequenceNumber)
	}
	return out
}

// feed pushes a stream of sequence numbers and returns the full emitted order
// including a final flush.
func feed(r *Reorderer, seqs ...uint16) []uint16 {
	var got []uint16
	for _, s := range seqs {
		got = append(got, seqsOf(r.Push(pkt(s)))...)
	}
	got = append(got, seqsOf(r.Flush())...)
	return got
}

func TestSeqLess(t *testing.T) {
	cases := []struct {
		a, b uint16
		want bool
	}{
		{1, 2, true},
		{2, 1, false},
		{1, 1, false},
		{65535, 0, true},  // wraparound: 0 comes after 65535
		{0, 65535, false}, // 65535 does not come before 0
		{65530, 5, true},  // spans the wrap boundary
		{5, 65530, false},
	}
	for _, c := range cases {
		if got := seqLess(c.a, c.b); got != c.want {
			t.Errorf("seqLess(%d,%d)=%v want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestInOrder(t *testing.T) {
	r := NewReorderer(50)
	got := feed(r, 1, 2, 3, 4, 5)
	want := []uint16{1, 2, 3, 4, 5}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// In-order packets must emit immediately, never lingering in the buffer.
	if r.Len() != 0 {
		t.Fatalf("buffer not empty after in-order feed: %d", r.Len())
	}
}

func TestInOrderEmitsImmediately(t *testing.T) {
	r := NewReorderer(50)
	for _, s := range []uint16{10, 11, 12} {
		out := r.Push(pkt(s))
		if len(out) != 1 || out[0].SequenceNumber != s {
			t.Fatalf("push %d emitted %v, want immediate single emit", s, seqsOf(out))
		}
	}
}

func TestOutOfOrder(t *testing.T) {
	r := NewReorderer(50)
	// 1 then 3 (held) then 2 (unblocks 2,3).
	if got := seqsOf(r.Push(pkt(1))); !reflect.DeepEqual(got, []uint16{1}) {
		t.Fatalf("push 1 => %v", got)
	}
	if got := seqsOf(r.Push(pkt(3))); len(got) != 0 {
		t.Fatalf("push 3 should hold, got %v", got)
	}
	if got := seqsOf(r.Push(pkt(2))); !reflect.DeepEqual(got, []uint16{2, 3}) {
		t.Fatalf("push 2 => %v want [2 3]", got)
	}
}

func TestReorderWindowRun(t *testing.T) {
	r := NewReorderer(50)
	got := feed(r, 1, 3, 2, 5, 4)
	want := []uint16{1, 2, 3, 4, 5}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestGapEmittedOnFlush(t *testing.T) {
	r := NewReorderer(50)
	// 3 is lost. 4 stays buffered until flush (window never overflows).
	got := feed(r, 1, 2, 4)
	want := []uint16{1, 2, 4}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestGapSkippedOnOverflow(t *testing.T) {
	r := NewReorderer(2)
	// 3 lost; 4,5 buffered fills window; 6 overflows and forces the skip.
	got := feed(r, 1, 2, 4, 5, 6)
	want := []uint16{1, 2, 4, 5, 6}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestWraparound(t *testing.T) {
	r := NewReorderer(50)
	got := feed(r, 65534, 65535, 0, 1, 2)
	want := []uint16{65534, 65535, 0, 1, 2}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestOutOfOrderAcrossWrap(t *testing.T) {
	r := NewReorderer(50)
	// 65535 emits, then 1 held, then 0 unblocks 0 and 1.
	if got := seqsOf(r.Push(pkt(65535))); !reflect.DeepEqual(got, []uint16{65535}) {
		t.Fatalf("push 65535 => %v", got)
	}
	if got := seqsOf(r.Push(pkt(1))); len(got) != 0 {
		t.Fatalf("push 1 should hold, got %v", got)
	}
	if got := seqsOf(r.Push(pkt(0))); !reflect.DeepEqual(got, []uint16{0, 1}) {
		t.Fatalf("push 0 => %v want [0 1]", got)
	}
}

func TestDuplicateDropped(t *testing.T) {
	r := NewReorderer(50)
	_ = r.Push(pkt(1)) // emits 1, cursor -> 2
	// duplicate of already-emitted 1 must be dropped
	if got := seqsOf(r.Push(pkt(1))); len(got) != 0 {
		t.Fatalf("duplicate of emitted packet should drop, got %v", got)
	}
	// buffered duplicate must also be dropped
	_ = r.Push(pkt(4)) // held
	if got := seqsOf(r.Push(pkt(4))); len(got) != 0 {
		t.Fatalf("duplicate of buffered packet should drop, got %v", got)
	}
	if r.Len() != 1 {
		t.Fatalf("expected exactly one buffered packet, got %d", r.Len())
	}
}

func TestLatePacketDropped(t *testing.T) {
	r := NewReorderer(50)
	feedGot := feed(r, 1, 2, 3)
	if !reflect.DeepEqual(feedGot, []uint16{1, 2, 3}) {
		t.Fatalf("setup feed => %v", feedGot)
	}
	// Cursor has advanced past 2; a late 2 arriving now must be dropped.
	if got := seqsOf(r.Push(pkt(2))); len(got) != 0 {
		t.Fatalf("late packet should drop, got %v", got)
	}
}

func TestFlushEmpty(t *testing.T) {
	r := NewReorderer(50)
	if got := r.Flush(); len(got) != 0 {
		t.Fatalf("flush of empty buffer => %v", seqsOf(got))
	}
}

func TestCapacityClamped(t *testing.T) {
	r := NewReorderer(0)
	if r.capacity != 1 {
		t.Fatalf("capacity 0 should clamp to 1, got %d", r.capacity)
	}
}
