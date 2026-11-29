package audio

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// buildWAV makes a minimal WAV with the given format tag and 8-bit or 16-bit data.
func buildWAV(t *testing.T, formatTag uint16, channels uint16, rate uint32, bits uint16, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	blockAlign := channels * bits / 8
	byteRate := rate * uint32(blockAlign)
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+len(data)))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, formatTag)
	_ = binary.Write(&buf, binary.LittleEndian, channels)
	_ = binary.Write(&buf, binary.LittleEndian, rate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, blockAlign)
	_ = binary.Write(&buf, binary.LittleEndian, bits)
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(data)))
	buf.Write(data)
	return buf.Bytes()
}

func TestParseDurationPCM(t *testing.T) {
	// 8000 Hz, mono, 16-bit, 8000 frames = 1 second.
	data := make([]byte, 8000*2)
	wav := buildWAV(t, formatPCM, 1, 8000, 16, data)
	info, err := Parse(wav)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if info.FormatName() != "pcm" {
		t.Errorf("format = %s, want pcm", info.FormatName())
	}
	if got := int(info.Duration.Seconds()); got != 1 {
		t.Errorf("duration = %ds, want 1s", got)
	}
}

func TestParseRejectsNonWAV(t *testing.T) {
	if _, err := Parse([]byte("not a wav at all")); err == nil {
		t.Fatal("expected error for non-WAV input")
	}
}

// G.711 reference points verify the µ-law decode against the standard.
func TestDecodeULawReference(t *testing.T) {
	cases := map[uint8]int16{
		0x00: -32124,
		0x80: 32124,
		0xFF: 0,
	}
	for in, want := range cases {
		if got := decodeULaw(in); got != want {
			t.Errorf("decodeULaw(%#x) = %d, want %d", in, got, want)
		}
	}
}

// G.711 reference points for A-law.
func TestDecodeALawReference(t *testing.T) {
	cases := map[uint8]int16{
		0xD5: 8,
		0x55: -8,
	}
	for in, want := range cases {
		if got := decodeALaw(in); got != want {
			t.Errorf("decodeALaw(%#x) = %d, want %d", in, got, want)
		}
	}
}

func TestToPCM16FromULaw(t *testing.T) {
	// µ-law samples: 0x00 -> -32124, 0xFF -> 0, 0x80 -> 32124.
	ulaw := []byte{0x00, 0xFF, 0x80}
	wav := buildWAV(t, formatULaw, 1, 8000, 8, ulaw)

	out, info, err := ToPCM16(wav)
	if err != nil {
		t.Fatalf("ToPCM16: %v", err)
	}
	if info.FormatName() != "pcm" || info.BitsPerSample != 16 {
		t.Fatalf("converted format = %s %d-bit, want pcm 16-bit", info.FormatName(), info.BitsPerSample)
	}
	pcm := out[info.DataOffset : info.DataOffset+info.DataLen]
	if len(pcm) != 6 {
		t.Fatalf("pcm length = %d, want 6", len(pcm))
	}
	want := []int16{-32124, 0, 32124}
	for i, w := range want {
		got := int16(binary.LittleEndian.Uint16(pcm[i*2:]))
		if got != w {
			t.Errorf("sample %d = %d, want %d", i, got, w)
		}
	}
}

func TestToPCM16PassesPCMThrough(t *testing.T) {
	data := make([]byte, 160)
	wav := buildWAV(t, formatPCM, 1, 8000, 16, data)
	out, _, err := ToPCM16(wav)
	if err != nil {
		t.Fatalf("ToPCM16: %v", err)
	}
	if !bytes.Equal(out, wav) {
		t.Error("PCM input should be returned unchanged")
	}
}

func TestToPCM16RejectsUnknownFormat(t *testing.T) {
	// Format tag 3 (IEEE float) is not something we forward as "PCM".
	wav := buildWAV(t, 3, 1, 8000, 32, make([]byte, 16))
	if _, _, err := ToPCM16(wav); err == nil {
		t.Fatal("expected error for unsupported format tag")
	}
}
