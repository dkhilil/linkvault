// Package preview makes the small JPEG shown on link cards from an uploaded
// image, as packages/lib/generatePreview.ts does (the worker still uses that
// one for the pages it preserves).
package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"log/slog"
	"math"
	"time"

	_ "golang.org/x/image/bmp"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

const (
	// Width of every preview; the height keeps the aspect ratio (Jimp.AUTO).
	Width = 1000
	// Quality is the JPEG quality Jimp was given.
	Quality = 20
	// maxPixels is jpeg-js's default maxResolutionInMP, the largest image
	// Jimp decoded; it also keeps a small file from taking gigabytes once
	// decoded.
	maxPixels = 100_000_000
)

var errTooLarge = errors.New("image too large")

// Encode turns an image file (JPEG, PNG, GIF, BMP or TIFF, the formats Jimp
// read) into the preview: Width pixels wide, scaled up or down, turned
// upright by its EXIF orientation, JPEG at Quality.
//
// The bytes differ from Jimp's (another scaler and JPEG encoder); the
// dimensions and the handling of transparency are the same.
func Encode(data []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, fmt.Errorf("image of %dx%d pixels", cfg.Width, cfg.Height)
	}
	if cfg.Width*cfg.Height > maxPixels {
		return nil, errTooLarge
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	img := opaque(src)
	img = orient(img, exifOrientation(data))

	b := img.Bounds()
	// Jimp's arithmetic: height * (w / width), then Math.round(h) || 1.
	height := int(math.Floor(float64(b.Dy())*(float64(Width)/float64(b.Dx())) + 0.5))
	if height < 1 {
		height = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, Width, height))
	xdraw.BiLinear.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: Quality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// opaque drops the alpha channel the way Jimp's JPEG output did: pixels
// keep their colour whatever their opacity, fully transparent ones turn
// black (Jimp composited the image onto transparent black).
func opaque(src image.Image) *image.RGBA {
	b := src.Bounds()
	n := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(n, n.Bounds(), src, b.Min, draw.Src)
	for i := 0; i < len(n.Pix); i += 4 {
		if n.Pix[i+3] == 0 {
			n.Pix[i], n.Pix[i+1], n.Pix[i+2] = 0, 0, 0
		}
		n.Pix[i+3] = 0xff
	}
	// Opaque, so the straight colours are also the premultiplied ones.
	return &image.RGBA{Pix: n.Pix, Stride: n.Stride, Rect: n.Rect}
}

// Generator writes previews and records them on links.
type Generator struct {
	DB      api.Querier
	Storage storage.Storage
	// MaxMB is Number(PREVIEW_MAX_BUFFER || 10): a larger preview isn't kept.
	MaxMB float64
	Now   func() time.Time
}

// Generate is generatePreview: it writes the preview of data to
// archives/preview/<collectionID>/<linkID>.jpeg and sets the link's preview
// to that path, or to "unavailable" when the preview is over MaxMB. It
// reports whether a preview was written. An image that can't be read
// leaves the link alone; like generatePreview, failures are only logged.
func (g Generator) Generate(ctx context.Context, data []byte, collectionID, linkID int) bool {
	if len(data) == 0 || collectionID == 0 || linkID == 0 {
		return false
	}
	preview, err := Encode(data)
	if err != nil {
		slog.Error("could not generate a preview", "linkId", linkID, "error", err)
		return false
	}

	if float64(len(preview)) > 1024*1024*g.MaxMB {
		slog.Error("could not generate a preview: buffer size exceeded", "linkId", linkID)
		if err := g.setPreview(ctx, linkID, "unavailable"); err != nil {
			slog.Error("could not update the link's preview", "linkId", linkID, "error", err)
		}
		return false
	}

	path := fmt.Sprintf("archives/preview/%d/%d.jpeg", collectionID, linkID)
	// createFile reported a failed write without throwing, and the link
	// was pointed at the path all the same.
	if err := g.Storage.Write(ctx, path, preview); err != nil {
		slog.Error("could not write a preview", "path", path, "error", err)
	}
	if err := g.setPreview(ctx, linkID, path); err != nil {
		slog.Error("could not update the link's preview", "linkId", linkID, "error", err)
		return false
	}
	return true
}

func (g Generator) setPreview(ctx context.Context, linkID int, preview string) error {
	_, err := g.DB.Exec(ctx, `UPDATE "Link" SET preview = $2, "updatedAt" = $3 WHERE id = $1`,
		linkID, preview, g.Now().UTC().Truncate(time.Millisecond))
	return err
}
