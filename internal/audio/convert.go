package audio

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// ToPCM16 returns a WAV whose audio is 16-bit linear PCM.
//
// If the input is already PCM it is returned unchanged. µ-law (tag 7) and A-law
// (tag 6) are decoded sample-by-sample into 16-bit PCM and re-wrapped in a fresh
// WAV header. Any other format tag is an error, because we must not hand
// Lustigman audio we cannot vouch for (03-Lustigman-Answers.md: PCM only).
//
// Ref: ITU-T G.711 for the µ-law/A-law decode tables.
func ToPCM16(b []byte) ([]byte, Info, error) {
	const op = "audio.ToPCM16"
	info, err := Parse(b)
	if err != nil {
		return nil, Info{}, fmt.Errorf("%s: %w", op, err)
	}

	switch info.FormatTag {
	case formatPCM:
		// Already linear PCM; nothing to convert. The sender uses it as-is.
		return b, info, nil
	case formatULaw, formatALaw:
		// decode below
	default:
		return nil, info, fmt.Errorf("%s: unsupported format tag %d (%s)", op, info.FormatTag, info.FormatName())
	}

	src := b[info.DataOffset : info.DataOffset+info.DataLen]
	pcm := make([]byte, len(src)*2) // one 8-bit sample becomes one 16-bit sample
	decode := decodeULaw
	if info.FormatTag == formatALaw {
		decode = decodeALaw
	}
	for i, v := range src {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(decode(v)))
	}

	out := buildPCMWAV(pcm, info.Channels, info.SampleRate)
	outInfo, err := Parse(out)
	if err != nil {
		// A WAV we built ourselves must parse; if not, it is a bug, not bad input.
		return nil, info, fmt.Errorf("%s: re-parse converted wav: %w", op, err)
	}
	return out, outInfo, nil
}

// buildPCMWAV wraps 16-bit PCM sample bytes in a canonical 44-byte WAV header.
func buildPCMWAV(pcm []byte, channels uint16, sampleRate uint32) []byte {
	var buf bytes.Buffer
	byteRate := sampleRate * uint32(channels) * (targetBits / 8)
	blockAlign := channels * (targetBits / 8)

	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+len(pcm))) // RIFF chunk size
	buf.WriteString("WAVE")

	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16)) // PCM fmt chunk size
	_ = binary.Write(&buf, binary.LittleEndian, uint16(formatPCM))
	_ = binary.Write(&buf, binary.LittleEndian, channels)
	_ = binary.Write(&buf, binary.LittleEndian, sampleRate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, blockAlign)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(targetBits))

	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pcm)))
	buf.Write(pcm)
	return buf.Bytes()
}

// decodeULaw converts one G.711 µ-law byte to a signed 16-bit PCM sample.
//
// Ref: ITU-T G.711. Standard decode: invert bits, split sign/exponent/mantissa,
// rebuild the magnitude and subtract the bias.
func decodeULaw(u uint8) int16 {
	const bias = 0x84
	u = ^u
	sign := u & 0x80
	exponent := (u >> 4) & 0x07
	mantissa := u & 0x0F
	magnitude := (int(mantissa) << 3) + bias
	magnitude <<= exponent
	magnitude -= bias
	if sign != 0 {
		return int16(-magnitude)
	}
	return int16(magnitude)
}

// decodeALaw converts one G.711 A-law byte to a signed 16-bit PCM sample.
//
// Ref: ITU-T G.711. A-law toggles the even bits before decoding; the exponent
// and mantissa are rebuilt and scaled by 16 to reach 16-bit range.
func decodeALaw(a uint8) int16 {
	a ^= 0x55
	sign := a & 0x80
	exponent := (a >> 4) & 0x07
	mantissa := int(a & 0x0F)
	var magnitude int
	if exponent == 0 {
		magnitude = (mantissa << 4) + 8
	} else {
		magnitude = ((mantissa << 4) + 0x108) << (exponent - 1)
	}
	if sign == 0 {
		return int16(-magnitude)
	}
	return int16(magnitude)
}
