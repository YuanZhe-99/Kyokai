package media

import (
	"testing"
	"time"
)

// audioRecorder collects deliveries from the audio reorder buffer.
type audioRecorder struct {
	Sink
	packets []AudioPacket
}

// AudioFormat accepts the negotiated format.
func (*audioRecorder) AudioFormat(AudioFormat) {}

// AudioPacket records each delivered packet and its loss count.
func (s *audioRecorder) AudioPacket(p AudioPacket) { s.packets = append(s.packets, p) }

// TestAudioReorderDeadline checks that several gaps do not restart the wait for older packets.
func TestAudioReorderDeadline(t *testing.T) {
	sink := new(audioRecorder)
	r := audioReceiver{sink: sink}
	start := time.Now()
	push := func(seq uint16, elapsed time.Duration) {
		p := rtpPacket{payloadType: payloadTypeAudio, sequence: seq, payload: []byte{byte(seq)}}
		r.push(p, start.Add(elapsed))
		p.payload[0] = 0
	}
	push(65535, 0)
	push(1, 0)
	push(3, 0)
	push(3, 0)
	push(5, audioReorderWait/2)
	r.tick(start.Add(audioReorderWait))
	if len(sink.packets) != 3 {
		t.Fatalf("delivered %d packets, want 3 at the first deadline", len(sink.packets))
	}
	push(4, audioReorderWait+time.Millisecond)
	if len(sink.packets) != 5 {
		t.Fatalf("missing recovery, delivered %d packets", len(sink.packets))
	}
	for i, seq := range []byte{255, 1, 3, 4, 5} {
		if got := sink.packets[i]; got.Data[0] != seq || got.Lost != []int{0, 1, 1, 0, 0}[i] {
			t.Errorf("packet %d = %+v", i, got)
		}
	}
}

// TestAudioOverflowRecovers checks the packet cap and the next in-order delivery after a burst.
func TestAudioOverflowRecovers(t *testing.T) {
	sink := new(audioRecorder)
	r := audioReceiver{sink: sink}
	now := time.Now()
	push := func(seq uint16) {
		r.push(rtpPacket{payloadType: payloadTypeAudio, sequence: seq, payload: []byte{1}}, now)
	}
	push(0)
	for seq := uint16(2); seq <= maxHeldAudio+2; seq++ {
		push(seq)
	}
	push(maxHeldAudio + 3)
	if len(sink.packets) != maxHeldAudio+3 || sink.packets[1].Lost != 1 || sink.packets[len(sink.packets)-1].Lost != 0 {
		t.Fatalf("deliveries after overflow = %d", len(sink.packets))
	}
}
