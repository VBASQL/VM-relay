package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// AU (Sun/NeXT .snd) encodings we accept. PortaSIP stores voicemail as AU and,
// in practice, hands it back as AU even when WAV is requested.
// Ref: Sun/NeXT audio file format (".snd" magic, big-endian header).
const (
	auMagic    = ".snd"
	auULaw     = 1  // 8-bit G.711 µ-law
	auLinear8  = 2  // 8-bit signed linear PCM
	auLinear16 = 3  // 16-bit signed linear PCM, big-endian
	auALaw     = 27 // 8-bit G.711 A-law
	auHeader   = 24 // minimum header: magic, offset, size, encoding, rate, channels
	auUnknown  = 0xFFFFFFFF
)

// ErrNotAU means the bytes do not start with the AU magic.
var ErrNotAU = errors.New("not an AU (.snd) file")

// IsAU reports whether b starts with the AU magic.
func IsAU(b []byte) bool { return len(b) >= 4 && string(b[:4]) == auMagic }

// AUToWAV re-wraps an AU file as a WAV without changing the codec where WAV can
// carry it: µ-law and A-law stay G.711 (WAV tags 7 and 6), so ToPCM16 and
// AUDIO_FORMAT behave exactly as for an Avaya recording. Linear PCM becomes
// 16-bit little-endian PCM. Any other encoding is an error.
func AUToWAV(b []byte) ([]byte, error) {
	const op = "audio.AUToWAV"
	if !IsAU(b) {
		return nil, fmt.Errorf("%s: %w", op, ErrNotAU)
	}
	if len(b) < auHeader {
		return nil, fmt.Errorf("%s: header truncated (%d bytes)", op, len(b))
	}
	be := binary.BigEndian
	offset := be.Uint32(b[4:8])
	size := be.Uint32(b[8:12])
	encoding := be.Uint32(b[12:16])
	rate := be.Uint32(b[16:20])
	channels := be.Uint32(b[20:24])

	if offset < auHeader || int64(offset) > int64(len(b)) {
		return nil, fmt.Errorf("%s: data offset %d outside the %d-byte file", op, offset, len(b))
	}
	if rate == 0 || channels == 0 || channels > 8 {
		return nil, fmt.Errorf("%s: implausible rate %d / channels %d", op, rate, channels)
	}
	data := b[offset:]
	// The size may be "unknown" (all ones) when the recorder streamed the file;
	// otherwise trust it unless the file is shorter (a truncated recording is
	// still worth delivering).
	if size != auUnknown && int64(size) < int64(len(data)) {
		data = data[:size]
	}
	ch := uint16(channels)

	switch encoding {
	case auULaw:
		return wavWithTag(formatULaw, ch, rate, 8, data), nil
	case auALaw:
		return wavWithTag(formatALaw, ch, rate, 8, data), nil
	case auLinear16:
		n := len(data) &^ 1
		pcm := make([]byte, n)
		for i := 0; i < n; i += 2 {
			pcm[i], pcm[i+1] = data[i+1], data[i] // big-endian → little-endian
		}
		return buildPCMWAV(pcm, ch, rate), nil
	case auLinear8:
		pcm := make([]byte, len(data)*2)
		for i, s := range data {
			binary.LittleEndian.PutUint16(pcm[i*2:], uint16(int16(int8(s))<<8))
		}
		return buildPCMWAV(pcm, ch, rate), nil
	default:
		return nil, fmt.Errorf("%s: unsupported AU encoding %d", op, encoding)
	}
}

// wavWithTag wraps sample bytes of any format tag in a minimal WAV header (a
// 16-byte fmt chunk, which Parse and common players accept for G.711).
func wavWithTag(tag, channels uint16, rate uint32, bits uint16, data []byte) []byte {
	var buf bytes.Buffer
	blockAlign := channels * (bits / 8)
	le := func(v any) { _ = binary.Write(&buf, binary.LittleEndian, v) }

	buf.WriteString("RIFF")
	le(uint32(36 + len(data)))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	le(uint32(16))
	le(tag)
	le(channels)
	le(rate)
	le(rate * uint32(blockAlign))
	le(blockAlign)
	le(bits)
	buf.WriteString("data")
	le(uint32(len(data)))
	buf.Write(data)
	return buf.Bytes()
}
