// Vendored from open-screen-sharing (https://github.com/nekohasekai/open-screen-sharing),
// internal/rfb/media/audio.go, commit 5137abbc8f84eca12850de2a86dc0f6d5635c6eb.
// Copyright (C) 2026 nekohasekai. License: GPL-3.0-or-later, with the additional term that no
// derivative work may use the name of that application or imply association with it without
// prior consent. Modified by Kyokai: import paths.
package media

import "time"

const (
	// AVConference VCPayloadUtils returns 48000 Hz and 480 samples per frame
	// for payload 101, and the RemoteDesktopSystemAudio negotiator settings
	// use 2 channels (AVConference 2235.63.5.2, macOS 27.0.1 26A434, UUID
	// 93D8C8C0-8B9C-3A5E-A47D-01B5FAF73E1B,
	// +[VCPayloadUtils sampleRateForPayload:] 0x1c0eb35c4..0x1c0eb3638,
	// +[VCPayloadUtils codecSamplesPerFrameForPayload:blockSize:sampleRate:] 0x1c0eb38ac..0x1c0eb3908,
	// -[AVCMediaStreamNegotiatorSettingsRemoteDesktopSystemAudio audioChannelCount] 0x1c11b033c;
	// AVConference 2260.14.1, macOS 27.2 26B5101f, UUID
	// EDFB99EF-2F5E-35DD-8E63-089CBD102EFE,
	// +[VCPayloadUtils sampleRateForPayload:] 0x1c052dca4..0x1c052dd18,
	// +[VCPayloadUtils codecSamplesPerFrameForPayload:blockSize:sampleRate:] 0x1c052df8c..0x1c052dfe8,
	// -[AVCMediaStreamNegotiatorSettingsRemoteDesktopSystemAudio audioChannelCount] 0x1c082ca88).
	audioSampleRate      = 48000
	audioChannels        = 2
	audioFramesPerPacket = 480
	audioFormatAACELD    = 0x61616365
)

var audioSpecificConfig = []byte{0xf8, 0xe6, 0x50, 0x00}

func audioMagicCookie(specificConfig []byte) []byte {
	decoderSpecific := append([]byte{0x05, byte(len(specificConfig))}, specificConfig...)
	decoderConfig := []byte{
		0x04, byte(13 + len(decoderSpecific)),
		0x40,
		0x15,
		0x00, 0x18, 0x00,
		0, 0, 0, 0,
		0, 0, 0, 0,
	}
	decoderConfig = append(decoderConfig, decoderSpecific...)
	cookie := []byte{0x03, byte(3 + len(decoderConfig)), 0x00, 0x01, 0x00}
	return append(cookie, decoderConfig...)
}

func audioFormat() AudioFormat {
	return AudioFormat{
		FormatID:            audioFormatAACELD,
		SampleRate:          audioSampleRate,
		Channels:            audioChannels,
		FramesPerPacket:     audioFramesPerPacket,
		AudioSpecificConfig: append([]byte(nil), audioSpecificConfig...),
		MagicCookie:         audioMagicCookie(audioSpecificConfig),
	}
}

// heldAudio keeps each packet's original deadline across consecutive gaps.
type heldAudio struct {
	packet  rtpPacket
	arrival time.Time
}

type audioReceiver struct {
	sink         Sink
	announced    bool
	ssrc         uint32
	haveSequence bool
	next         uint16
	held         map[uint16]heldAudio
	timestamps   timestampExtender
}

const (
	audioReorderWait = 20 * time.Millisecond
	maxHeldAudio     = 32
)

func (r *audioReceiver) push(packet rtpPacket, arrival time.Time) {
	if packet.payloadType != payloadTypeAudio || len(packet.payload) == 0 {
		return
	}
	if r.haveSequence && packet.ssrc != r.ssrc {
		r.skip(arrival, true)
		r.haveSequence = false
		r.timestamps = timestampExtender{}
		r.announced = false
	}
	if !r.announced {
		r.announced = true
		r.sink.AudioFormat(audioFormat())
	}
	if !r.haveSequence {
		r.haveSequence = true
		r.ssrc = packet.ssrc
		r.next = packet.sequence
		if r.held == nil {
			r.held = make(map[uint16]heldAudio)
		}
	}
	switch {
	case packet.sequence == r.next:
		packet.payload = append([]byte(nil), packet.payload...)
		r.deliver(packet, 0)
		r.drain()
	case sequenceNewer(packet.sequence, r.next):
		if _, held := r.held[packet.sequence]; held {
			return
		}
		packet.payload = append([]byte(nil), packet.payload...)
		r.held[packet.sequence] = heldAudio{packet, arrival}
		if len(r.held) > maxHeldAudio {
			r.skip(arrival, false)
		}
	}
}

// tick releases packets whose reorder window has elapsed.
func (r *audioReceiver) tick(now time.Time) {
	r.skip(now, false)
}

// skip advances in sequence order until the remaining packets can still wait.
func (r *audioReceiver) skip(now time.Time, all bool) {
	for len(r.held) > 0 {
		var lowest uint16
		first := true
		due := all || len(r.held) > maxHeldAudio
		for sequence, held := range r.held {
			due = due || now.Sub(held.arrival) >= audioReorderWait
			if first || sequenceNewer(lowest, sequence) {
				lowest = sequence
				first = false
			}
		}
		if !due {
			return
		}
		held := r.held[lowest]
		delete(r.held, lowest)
		r.deliver(held.packet, int(lowest-r.next))
		r.drain()
	}
}

// drain delivers the contiguous packets after a gap closes.
func (r *audioReceiver) drain() {
	for len(r.held) > 0 {
		held, found := r.held[r.next]
		if !found {
			return
		}
		delete(r.held, r.next)
		r.deliver(held.packet, 0)
	}
}

func (r *audioReceiver) deliver(packet rtpPacket, lost int) {
	r.next = packet.sequence + 1
	r.sink.AudioPacket(AudioPacket{
		Data:      packet.payload,
		Timestamp: r.timestamps.extend(packet.timestamp),
		Lost:      lost,
	})
}
