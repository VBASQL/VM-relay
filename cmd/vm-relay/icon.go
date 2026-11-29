package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"runtime"
)

// trayIcon returns a 16x16 status icon in the format the current OS's tray wants:
// an ICO wrapper on Windows, a PNG elsewhere. The colour signals state.
func trayIcon(c color.RGBA) []byte {
	pngBytes := squarePNG(c)
	if runtime.GOOS == "windows" {
		return wrapICO(pngBytes)
	}
	return pngBytes
}

// Status colours.
var (
	iconOK     = color.RGBA{0x3b, 0x82, 0xf6, 0xff} // blue: running, sending
	iconPaused = color.RGBA{0xf5, 0x9e, 0x0b, 0xff} // amber: paused / dry run
	iconAlert  = color.RGBA{0xef, 0x44, 0x44, 0xff} // red: active alert
)

// squarePNG draws a filled rounded square on transparency.
func squarePNG(c color.RGBA) []byte {
	const n = 16
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			// Trim the corners for a rounded look.
			if (x == 0 || x == n-1) && (y == 0 || y == n-1) {
				continue
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// wrapICO packages PNG bytes into a single-image ICO. Windows Vista and later
// accept PNG-encoded icon entries, so no bitmap conversion is needed.
func wrapICO(pngBytes []byte) []byte {
	var buf bytes.Buffer
	// ICONDIR: reserved(0), type(1=icon), count(1)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	// ICONDIRENTRY
	buf.WriteByte(16)                                       // width
	buf.WriteByte(16)                                       // height
	buf.WriteByte(0)                                        // palette
	buf.WriteByte(0)                                        // reserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))  // colour planes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32)) // bits per pixel
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pngBytes)))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(22)) // offset: 6 + 16
	buf.Write(pngBytes)
	return buf.Bytes()
}
