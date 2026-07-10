package recorder

import "github.com/pion/rtp"

// Reorderer is a small, bounded, in-order reorder (jitter) buffer keyed by RTP
// sequence number. It buffers up to a fixed window of packets and emits them in
// ascending sequence order, correctly handling 16-bit sequence-number
// wraparound.
//
// It is a pure data structure with no timers: the "wait a bounded time for a
// missing packet, then give up" behaviour is expressed as a bounded packet
// window (capacity). While the window is not full it holds back packets that
// follow a gap, giving the missing packet a chance to arrive out of order. Once
// the window overflows, the gap is declared lost and the buffer skips forward
// to the oldest buffered packet so playback keeps moving.
//
// Reorderer is NOT safe for concurrent use; the single owning track goroutine
// drives it.
type Reorderer struct {
	capacity int
	buf      map[uint16]*rtp.Packet
	next     uint16 // next sequence number expected to be emitted
	started  bool
}

// NewReorderer creates a reorder buffer with the given window size in packets.
// A capacity below 1 is clamped to 1.
func NewReorderer(capacity int) *Reorderer {
	if capacity < 1 {
		capacity = 1
	}
	return &Reorderer{
		capacity: capacity,
		buf:      make(map[uint16]*rtp.Packet, capacity+1),
	}
}

// Push adds a packet and returns the slice of packets (possibly empty) that are
// now ready to be emitted, in ascending sequence order. Duplicates and packets
// older than the emit cursor are dropped.
func (r *Reorderer) Push(pkt *rtp.Packet) []*rtp.Packet {
	seq := pkt.SequenceNumber
	if !r.started {
		r.started = true
		r.next = seq
	}
	// Already emitted (late or duplicate of a passed sequence): drop.
	if seqLess(seq, r.next) {
		return nil
	}
	// Duplicate of a still-buffered packet: drop.
	if _, exists := r.buf[seq]; exists {
		return nil
	}
	r.buf[seq] = pkt

	var out []*rtp.Packet
	out = r.drainContiguous(out)

	// If we are still holding more than the window allows, the head packet is
	// presumed lost. Skip the gap by advancing the cursor to the oldest
	// buffered packet, then drain the next contiguous run. Repeat until we are
	// back within the window.
	for len(r.buf) > r.capacity {
		oldest, ok := r.oldestSeq()
		if !ok {
			break
		}
		r.next = oldest
		out = r.drainContiguous(out)
	}
	return out
}

// Flush returns every remaining buffered packet in ascending sequence order,
// skipping any gaps. Call it once when the track is finalizing.
func (r *Reorderer) Flush() []*rtp.Packet {
	var out []*rtp.Packet
	for len(r.buf) > 0 {
		oldest, ok := r.oldestSeq()
		if !ok {
			break
		}
		r.next = oldest
		out = r.drainContiguous(out)
	}
	return out
}

// Len reports how many packets are currently buffered.
func (r *Reorderer) Len() int { return len(r.buf) }

// drainContiguous emits packets starting at r.next while they are present,
// advancing the cursor. Appends to (and returns) out.
func (r *Reorderer) drainContiguous(out []*rtp.Packet) []*rtp.Packet {
	for {
		p, ok := r.buf[r.next]
		if !ok {
			return out
		}
		out = append(out, p)
		delete(r.buf, r.next)
		r.next++
	}
}

// oldestSeq returns the buffered sequence number closest ahead of the emit
// cursor (smallest forward distance), i.e. the oldest packet still held.
func (r *Reorderer) oldestSeq() (uint16, bool) {
	var best, bestDist uint16
	found := false
	for seq := range r.buf {
		dist := seq - r.next // uint16 wraps: forward distance from the cursor
		if !found || dist < bestDist {
			found = true
			best = seq
			bestDist = dist
		}
	}
	return best, found
}

// seqLess reports whether sequence a is strictly before sequence b using
// RFC 1982 serial-number arithmetic over 16 bits (handles wraparound).
func seqLess(a, b uint16) bool {
	return a != b && (b-a) < 0x8000
}
