// Kyokai: standard RFB Tight and Tight-JPEG encoding decoder (EncodingTight = 7)
// per RFC 6143 / TightVNC specification for TigerVNC, TightVNC, UltraVNC, and wayvnc.

package rfb

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	E "github.com/YuanZhe-99/Kyokai/internal/exceptions"
)

const (
	tightSubencodingMask = 0xF0
	tightFill            = 0x80
	tightJPEG            = 0x90
	tightExplicitFilter  = 0x40
	tightFilterCopy      = 0
	tightFilterPalette   = 1
	tightFilterGradient  = 2
	tightMaxCompactLen   = 32 << 20
)

// decodeTight decodes one EncodingTight (7) rectangle into framebuffer (BGRA,
// 32-bit BGRX with depth 24, so TPIXEL is 3 bytes: R, G, B).
// Inputs: input RFB stream, destination framebuffer, rectangle bounds.
// Returns: an error on malformed headers, oversized compact lengths, or bad zlib/JPEG.
func (d *decoders) decodeTight(input *stream, framebuffer *bgra.Image, x, y, width, height int) error {
	if width == 0 || height == 0 {
		return nil
	}
	ctrl, err := input.u8()
	if err != nil {
		return err
	}
	// Low 4 bits reset zlib streams 0..3.
	for i := range 4 {
		if ctrl&(1<<i) != 0 {
			d.tight[i] = zlibStream{}
		}
	}
	sub := ctrl & tightSubencodingMask
	if sub == tightFill {
		var px [3]byte
		if err := input.readFull(px[:]); err != nil {
			return err
		}
		fillTightRect(framebuffer, x, y, width, height, px[2], px[1], px[0])
		return nil
	}
	if sub == tightJPEG {
		n, err := readTightCompactLength(input)
		if err != nil {
			return err
		}
		if cap(d.payload) < n {
			d.payload = make([]byte, n)
		}
		buf := d.payload[:n]
		if err := input.readFull(buf); err != nil {
			return err
		}
		img, err := jpeg.Decode(bytes.NewReader(buf))
		if err != nil {
			return E.Cause(err, "rfb: decode tight jpeg")
		}
		copyImageToBGRA(framebuffer, x, y, width, height, img)
		return nil
	}
	if ctrl&0x80 != 0 {
		return E.New("rfb: unsupported tight subencoding 0x", ctrl)
	}

	// Basic compression: stream ID in bits 4..5, optional filter ID when bit 6 is set.
	streamID := (ctrl >> 4) & 0x03
	filter := byte(tightFilterCopy)
	if ctrl&tightExplicitFilter != 0 {
		filter, err = input.u8()
		if err != nil {
			return err
		}
	}

	switch filter {
	case tightFilterCopy:
		rawLen := width * height * 3
		data, err := d.readTightData(input, int(streamID), rawLen)
		if err != nil {
			return err
		}
		off := 0
		for row := range height {
			dst := framebuffer.Pix[(y+row)*framebuffer.Stride+x*4:]
			for col := range width {
				dst[col*4+0] = data[off+2] // B
				dst[col*4+1] = data[off+1] // G
				dst[col*4+2] = data[off+0] // R
				dst[col*4+3] = 0xFF
				off += 3
			}
		}
		return nil

	case tightFilterPalette:
		countByte, err := input.u8()
		if err != nil {
			return err
		}
		paletteSize := int(countByte) + 1
		var palBytes [256 * 3]byte
		if err := input.readFull(palBytes[:paletteSize*3]); err != nil {
			return err
		}
		var palette [256]uint32
		for i := range paletteSize {
			r, g, b := palBytes[i*3], palBytes[i*3+1], palBytes[i*3+2]
			palette[i] = uint32(b) | uint32(g)<<8 | uint32(r)<<16 | 0xFF000000
		}
		var rawLen int
		if paletteSize == 2 {
			rawLen = ((width + 7) / 8) * height
		} else {
			rawLen = width * height
		}
		data, err := d.readTightData(input, int(streamID), rawLen)
		if err != nil {
			return err
		}
		if paletteSize == 2 {
			rowBytes := (width + 7) / 8
			for row := range height {
				srcRow := data[row*rowBytes:]
				dst := framebuffer.Pix[(y+row)*framebuffer.Stride+x*4:]
				for col := range width {
					bit := (srcRow[col/8] >> (7 - uint(col%8))) & 1
					binary.LittleEndian.PutUint32(dst[col*4:], palette[bit])
				}
			}
		} else {
			off := 0
			for row := range height {
				dst := framebuffer.Pix[(y+row)*framebuffer.Stride+x*4:]
				for col := range width {
					idx := int(data[off])
					off++
					if idx >= paletteSize {
						idx = 0
					}
					binary.LittleEndian.PutUint32(dst[col*4:], palette[idx])
				}
			}
		}
		return nil

	case tightFilterGradient:
		rawLen := width * height * 3
		data, err := d.readTightData(input, int(streamID), rawLen)
		if err != nil {
			return err
		}
		need := width * 3
		if cap(d.tightGradPrev) < need {
			d.tightGradPrev = make([]int, need)
		} else {
			d.tightGradPrev = d.tightGradPrev[:need]
			clear(d.tightGradPrev)
		}
		if cap(d.tightGradCur) < need {
			d.tightGradCur = make([]int, need)
		} else {
			d.tightGradCur = d.tightGradCur[:need]
			clear(d.tightGradCur)
		}
		prevRow := d.tightGradPrev
		curRow := d.tightGradCur
		off := 0
		for row := range height {
			dst := framebuffer.Pix[(y+row)*framebuffer.Stride+x*4:]
			for col := range width {
				for c := range 3 {
					var left, up, upLeft int
					if col > 0 {
						left = curRow[(col-1)*3+c]
					}
					if row > 0 {
						up = prevRow[col*3+c]
					}
					if col > 0 && row > 0 {
						upLeft = prevRow[(col-1)*3+c]
					}
					pred := left + up - upLeft
					if pred < 0 {
						pred = 0
					} else if pred > 255 {
						pred = 255
					}
					val := (pred + int(data[off])) & 0xFF
					off++
					curRow[col*3+c] = val
				}
				dst[col*4+0] = byte(curRow[col*3+2]) // B
				dst[col*4+1] = byte(curRow[col*3+1]) // G
				dst[col*4+2] = byte(curRow[col*3+0]) // R
				dst[col*4+3] = 0xFF
			}
			prevRow, curRow = curRow, prevRow
		}
		return nil

	default:
		return E.New("rfb: unsupported tight filter ", filter)
	}
}

// readTightData reads rawLen bytes either directly (when rawLen < 12) or
// inflated from the specified Tight zlib stream (0..3).
func (d *decoders) readTightData(input *stream, streamID, rawLen int) ([]byte, error) {
	if rawLen < 12 {
		if cap(d.tile) < rawLen {
			d.tile = make([]byte, rawLen)
		}
		buf := d.tile[:rawLen]
		return buf, input.readFull(buf)
	}
	compLen, err := readTightCompactLength(input)
	if err != nil {
		return nil, err
	}
	if cap(d.payload) < compLen {
		d.payload = make([]byte, compLen)
	}
	comp := d.payload[:compLen]
	if err := input.readFull(comp); err != nil {
		return nil, err
	}
	out, err := d.tight[streamID].inflate(comp, rawLen)
	if err != nil {
		return nil, E.Cause(err, "rfb: inflate tight stream ", streamID)
	}
	if len(out) < rawLen {
		return nil, E.New("rfb: tight stream produced ", len(out), " bytes, expected ", rawLen)
	}
	return out[:rawLen], nil
}

// readTightCompactLength reads a TightVNC 1-to-3-byte variable-length integer.
func readTightCompactLength(input *stream) (int, error) {
	b0, err := input.u8()
	if err != nil {
		return 0, err
	}
	n := int(b0 & 0x7F)
	if b0&0x80 != 0 {
		b1, err := input.u8()
		if err != nil {
			return 0, err
		}
		n |= int(b1&0x7F) << 7
		if b1&0x80 != 0 {
			b2, err := input.u8()
			if err != nil {
				return 0, err
			}
			n |= int(b2) << 14
		}
	}
	if n > tightMaxCompactLen {
		return 0, E.New("rfb: tight compact length ", n, " exceeds limit")
	}
	return n, nil
}

// fillTightRect fills a rectangle in framebuffer with an opaque BGRA color.
func fillTightRect(framebuffer *bgra.Image, x, y, width, height int, b, g, r byte) {
	pixel := uint32(b) | uint32(g)<<8 | uint32(r)<<16 | 0xFF000000
	for row := range height {
		dst := framebuffer.Pix[(y+row)*framebuffer.Stride+x*4:]
		for col := range width {
			binary.LittleEndian.PutUint32(dst[col*4:], pixel)
		}
	}
}

// copyImageToBGRA copies a decoded JPEG image into framebuffer at (x, y).
func copyImageToBGRA(framebuffer *bgra.Image, x, y, width, height int, src image.Image) {
	bounds := src.Bounds()
	w := min(width, bounds.Dx())
	h := min(height, bounds.Dy())
	switch img := src.(type) {
	case *image.YCbCr:
		for row := range h {
			dst := framebuffer.Pix[(y+row)*framebuffer.Stride+x*4:]
			sy := bounds.Min.Y + row
			for col := range w {
				sx := bounds.Min.X + col
				yi := img.YOffset(sx, sy)
				ci := img.COffset(sx, sy)
				r, g, b := colorYCbCrToRGB(img.Y[yi], img.Cb[ci], img.Cr[ci])
				dst[col*4+0] = b
				dst[col*4+1] = g
				dst[col*4+2] = r
				dst[col*4+3] = 0xFF
			}
		}
	default:
		for row := range h {
			dst := framebuffer.Pix[(y+row)*framebuffer.Stride+x*4:]
			sy := bounds.Min.Y + row
			for col := range w {
				r, g, b, _ := src.At(bounds.Min.X+col, sy).RGBA()
				dst[col*4+0] = byte(b >> 8)
				dst[col*4+1] = byte(g >> 8)
				dst[col*4+2] = byte(r >> 8)
				dst[col*4+3] = 0xFF
			}
		}
	}
}

// colorYCbCrToRGB converts a full-range JPEG YCbCr sample to RGB.
func colorYCbCrToRGB(y, cb, cr byte) (byte, byte, byte) {
	yy := int32(y) * 0x10101
	cb1 := int32(cb) - 128
	cr1 := int32(cr) - 128
	r := (yy + 91881*cr1) >> 16
	g := (yy - 22554*cb1 - 46802*cr1) >> 16
	b := (yy + 116130*cb1) >> 16
	clamp := func(v int32) byte {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return byte(v)
	}
	return clamp(r), clamp(g), clamp(b)
}
