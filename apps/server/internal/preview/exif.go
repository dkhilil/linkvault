package preview

import (
	"encoding/binary"
	"image"
)

// exifOrientation is the Orientation tag of a JPEG's EXIF data, 1 (upright)
// when there is none. Jimp read it with exif-parser, which only reads JPEG
// files, and turned the image upright before anything else.
func exifOrientation(data []byte) int {
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	// The segments before the scan, as exif-parser walks them.
	for i := 2; i+4 <= len(data); {
		if data[i] != 0xff {
			return 1
		}
		marker := data[i+1]
		if marker == 0xda || (marker >= 0xd0 && marker <= 0xd9) {
			return 1
		}
		size := int(binary.BigEndian.Uint16(data[i+2:]))
		end := i + 2 + size
		if size < 2 || end > len(data) {
			return 1
		}
		if segment := data[i+4 : end]; marker == 0xe1 && len(segment) >= 6 && string(segment[:6]) == "Exif\x00\x00" {
			return tiffOrientation(segment[6:])
		}
		i = end
	}
	return 1
}

// tiffOrientation reads tag 0x0112 from the first IFD of a TIFF header.
func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	ifd := int(order.Uint32(t[4:]))
	if ifd < 8 || ifd+2 > len(t) {
		return 1
	}
	entries := int(order.Uint16(t[ifd:]))
	for k := range entries {
		e := ifd + 2 + 12*k
		if e+12 > len(t) {
			return 1
		}
		if order.Uint16(t[e:]) == 0x0112 && order.Uint16(t[e+2:]) == 3 {
			return int(order.Uint16(t[e+8:]))
		}
	}
	return 1
}

// orient turns img upright for an EXIF orientation, with Jimp's pixel
// mapping (exifRotate): 2 mirrors, 3 turns 180°, 4 flips, 5 to 8 swap the
// sides.
func orient(img *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return img
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	nw, nh := w, h
	if orientation > 4 {
		nw, nh = h, w
	}
	// source returns the pixel of img that lands on (x, y).
	source := map[int]func(x, y int) (int, int){
		2: func(x, y int) (int, int) { return w - x - 1, y },
		3: func(x, y int) (int, int) { return w - x - 1, h - y - 1 },
		4: func(x, y int) (int, int) { return x, h - y - 1 },
		5: func(x, y int) (int, int) { return y, x },
		6: func(x, y int) (int, int) { return y, h - x - 1 },
		7: func(x, y int) (int, int) { return w - y - 1, h - x - 1 },
		8: func(x, y int) (int, int) { return w - y - 1, x },
	}[orientation]

	out := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := range nh {
		for x := range nw {
			sx, sy := source(x, y)
			copy(out.Pix[out.PixOffset(x, y):][:4], img.Pix[img.PixOffset(sx, sy):][:4])
		}
	}
	return out
}
