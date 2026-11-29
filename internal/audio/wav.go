package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// WAV format tags we recognise. Ref: WAVEFORMATEX wFormatTag.
const (
	formatPCM   = 1 // linear 16-bit (what we send)
	formatALaw  = 6 // ITU-T G.711 A-law
	formatULaw  = 7 // ITU-T G.711 µ-law
	formatExt   = 0xFFFE
	targetBits  = 16
	maxWAVBytes = 20 << 20 // 20 MB: Lustigman's documented upload limit (poc/README.md)
)

// Info describes a parsed WAV container.
type Info struct {
	FormatTag     uint16        // 1 PCM, 6 A-law, 7 µ-law
	Channels      uint16        //
	SampleRate    uint32        // samples per second
	BitsPerSample uint16        //
	Duration      time.Duration // data bytes / byte rate
	DataOffset    int           // byte offset of the data chunk payload
	DataLen       int           // length in bytes of the data chunk payload
}

// FormatName returns a human label for logs and the UI.
func (i Info) FormatName() string {
	switch i.FormatTag {
	case formatPCM:
		return "pcm"
	case formatALaw:
		return "alaw"
	case formatULaw:
		return "ulaw"
	default:
		return fmt.Sprintf("tag%d", i.FormatTag)
	}
}

// ErrNotWAV means the bytes are not a RIFF/WAVE container.
var ErrNotWAV = errors.New("not a RIFF/WAVE file")

// Parse reads the RIFF header and the fmt and data chunks.
//
// Why a hand-written parser: the standard library's encoding/wav does not exist,
// and we must handle µ-law/A-law tags and extra chunks (fact, LIST) that
// Voicemail Pro may emit. We walk chunks rather than assuming a fixed layout.
// Ref: RIFF/WAVE chunk structure (WAVEFORMATEX docs, linked in doc.go).
func Parse(b []byte) (Info, error) {
	const op = "audio.Parse"
	if len(b) < 12 {
		return Info{}, fmt.Errorf("%s: %w: %d bytes", op, ErrNotWAV, len(b))
	}
	if string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return Info{}, fmt.Errorf("%s: %w", op, ErrNotWAV)
	}

	var info Info
	haveFmt, haveData := false, false

	// Chunks start after the 12-byte RIFF header. Each is: 4-byte id, 4-byte
	// little-endian size, then size bytes, padded to an even length.
	for pos := 12; pos+8 <= len(b); {
		id := string(b[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(b[pos+4 : pos+8]))
		body := pos + 8
		if size < 0 || body+size > len(b) {
			// Truncated chunk. Accept what we parsed if we already have fmt+data;
			// otherwise it is a real error. AVAYA: some recordings report a data
			// size larger than the bytes actually present.
			if id == "data" && haveFmt {
				size = len(b) - body
			} else {
				break
			}
		}

		switch id {
		case "fmt ":
			if size < 16 {
				return Info{}, fmt.Errorf("%s: fmt chunk too short: %d bytes", op, size)
			}
			info.FormatTag = binary.LittleEndian.Uint16(b[body : body+2])
			info.Channels = binary.LittleEndian.Uint16(b[body+2 : body+4])
			info.SampleRate = binary.LittleEndian.Uint32(b[body+4 : body+8])
			info.BitsPerSample = binary.LittleEndian.Uint16(b[body+14 : body+16])
			// WAVE_FORMAT_EXTENSIBLE hides the real tag in a sub-format GUID whose
			// first two bytes are the tag. Ref: WAVEFORMATEXTENSIBLE.
			if info.FormatTag == formatExt && size >= 26 {
				info.FormatTag = binary.LittleEndian.Uint16(b[body+24 : body+26])
			}
			haveFmt = true
		case "data":
			info.DataOffset = body
			info.DataLen = size
			haveData = true
		}

		// Advance past this chunk, honouring RIFF's even-byte padding.
		advance := 8 + size
		if size%2 == 1 {
			advance++
		}
		pos += advance
		if haveFmt && haveData {
			// data is almost always last and may be followed by metadata we ignore.
			break
		}
	}

	if !haveFmt {
		return Info{}, fmt.Errorf("%s: no fmt chunk", op)
	}
	if !haveData {
		return Info{}, fmt.Errorf("%s: no data chunk", op)
	}
	if info.Channels == 0 || info.SampleRate == 0 || info.BitsPerSample == 0 {
		return Info{}, fmt.Errorf("%s: invalid fmt (channels=%d rate=%d bits=%d)",
			op, info.Channels, info.SampleRate, info.BitsPerSample)
	}

	// Duration = data bytes / (sampleRate * channels * bytesPerSample). Computed
	// from the header, not the WAV's claimed frame count, so it is right for
	// µ-law (8-bit) as well as PCM (16-bit).
	bytesPerFrame := int(info.Channels) * int(info.BitsPerSample) / 8
	if bytesPerFrame > 0 {
		frames := info.DataLen / bytesPerFrame
		info.Duration = time.Duration(frames) * time.Second / time.Duration(info.SampleRate)
	}
	return info, nil
}
