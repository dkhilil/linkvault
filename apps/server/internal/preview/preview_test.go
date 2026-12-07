package preview

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/image/bmp"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

// halves is a w×h image, red on the left half and blue on the right.
func halves(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.NRGBA{R: 255, A: 255}
			if x >= w/2 {
				c = color.NRGBA{B: 255, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func decode(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil || format != "jpeg" {
		t.Fatalf("preview is %q: %v", format, err)
	}
	return img
}

// near tells whether c is close to want, JPEG at quality 20 being lossy.
func near(c color.Color, want color.NRGBA) bool {
	r, g, b, _ := c.RGBA()
	diff := func(a uint32, b uint8) bool { d := int(a>>8) - int(b); return d > -60 && d < 60 }
	return diff(r, want.R) && diff(g, want.G) && diff(b, want.B)
}

var (
	red  = color.NRGBA{R: 255, A: 255}
	blue = color.NRGBA{B: 255, A: 255}
)

// Like image.resize(1000, Jimp.AUTO): always 1000 wide, the height from
// the aspect ratio with Math.round, at least 1.
func TestEncodeSize(t *testing.T) {
	for _, c := range []struct{ w, h, wantH int }{
		{2000, 1000, 500}, // scaled down
		{10, 20, 2000},    // scaled up
		{3, 2, 667},       // 666.67 rounds up
		{8, 3, 375},
		{2000, 1, 1}, // 0.5 rounds to 1
		{5000, 1, 1}, // 0.2 rounds to 0, then || 1
	} {
		out, err := Encode(encodePNG(t, halves(c.w, c.h)))
		if err != nil {
			t.Fatalf("%dx%d: %v", c.w, c.h, err)
		}
		if b := decode(t, out).Bounds(); b.Dx() != Width || b.Dy() != c.wantH {
			t.Errorf("%dx%d: preview %dx%d, want %dx%d", c.w, c.h, b.Dx(), b.Dy(), Width, c.wantH)
		}
	}
}

func TestEncodeKeepsTheImage(t *testing.T) {
	img := decode(t, must(Encode(encodePNG(t, halves(200, 100)))))
	if !near(img.At(100, 250), red) || !near(img.At(900, 250), blue) {
		t.Errorf("colours %v %v", img.At(100, 250), img.At(900, 250))
	}
}

// Jimp composited the image onto transparent black for JPEG: transparent
// pixels turn black, translucent ones keep their colour.
func TestEncodeDropsAlpha(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 20, 10))
	for y := range 10 {
		for x := range 20 {
			c := color.NRGBA{R: 255, G: 255, B: 255, A: 0}
			if x >= 10 {
				c = color.NRGBA{G: 255, A: 40}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	out := decode(t, must(Encode(encodePNG(t, img))))
	if !near(out.At(100, 250), color.NRGBA{}) || !near(out.At(900, 250), color.NRGBA{G: 255}) {
		t.Errorf("colours %v %v", out.At(100, 250), out.At(900, 250))
	}
}

// Jimp read GIF and BMP too, whatever type the upload claimed.
func TestEncodeOtherFormats(t *testing.T) {
	var g, b bytes.Buffer
	if err := gif.Encode(&g, halves(40, 20), nil); err != nil {
		t.Fatal(err)
	}
	if err := bmp.Encode(&b, halves(40, 20)); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"gif": g.Bytes(), "bmp": b.Bytes()} {
		out, err := Encode(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if bounds := decode(t, out).Bounds(); bounds.Dy() != 500 {
			t.Errorf("%s: %v", name, bounds)
		}
	}
}

func TestEncodeRefusesWhatIsntAnImage(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("%PDF-1.4"), []byte("<html></html>")} {
		if _, err := Encode(data); err == nil {
			t.Errorf("%q: no error", data)
		}
	}
}

// withOrientation adds an EXIF APP1 segment with an Orientation tag after
// the start of a JPEG.
func withOrientation(t *testing.T, img image.Image, orientation uint16, order binary.ByteOrder) []byte {
	t.Helper()
	var j bytes.Buffer
	if err := jpeg.Encode(&j, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	tiff := make([]byte, 8+2+12+4)
	if order == binary.LittleEndian {
		copy(tiff, "II")
	} else {
		copy(tiff, "MM")
	}
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], 8)
	order.PutUint16(tiff[8:], 1)
	order.PutUint16(tiff[10:], 0x0112)
	order.PutUint16(tiff[12:], 3)
	order.PutUint32(tiff[14:], 1)
	order.PutUint16(tiff[18:], orientation)
	segment := append([]byte("Exif\x00\x00"), tiff...)
	app1 := []byte{0xff, 0xe1, 0, 0}
	binary.BigEndian.PutUint16(app1[2:], uint16(len(segment)+2))
	data := append([]byte{0xff, 0xd8}, app1...)
	data = append(data, segment...)
	return append(data, j.Bytes()[2:]...)
}

// Jimp turned images upright by their EXIF orientation first.
func TestEncodeOrientation(t *testing.T) {
	src := halves(200, 100) // red left, blue right
	cases := []struct {
		orientation    uint16
		order          binary.ByteOrder
		height         int
		first, second  color.NRGBA // top-left and bottom-right of the preview
		firstX, firstY int
	}{
		{1, binary.BigEndian, 500, red, blue, 100, 250},
		{2, binary.LittleEndian, 500, blue, red, 100, 250}, // mirrored
		{3, binary.BigEndian, 500, blue, red, 100, 250},    // 180°
		{6, binary.BigEndian, 2000, red, blue, 500, 200},   // 90° clockwise: the left side on top
		{8, binary.LittleEndian, 2000, blue, red, 500, 200},
	}
	for _, c := range cases {
		out := decode(t, must(Encode(withOrientation(t, src, c.orientation, c.order))))
		b := out.Bounds()
		if b.Dx() != Width || b.Dy() != c.height {
			t.Errorf("orientation %d: %v", c.orientation, b)
			continue
		}
		top, bottom := out.At(c.firstX, c.firstY), out.At(Width-c.firstX, c.height-c.firstY)
		if !near(top, c.first) || !near(bottom, c.second) {
			t.Errorf("orientation %d: %v then %v", c.orientation, top, bottom)
		}
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

func newLink(t *testing.T, e *apitest.Env) (collection, link int) {
	t.Helper()
	u := e.User("preview")
	ctx := context.Background()
	if err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt") VALUES ('c', $1, $1, now()) RETURNING id`, u.ID).Scan(&collection); err != nil {
		t.Fatal(err)
	}
	if err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Link" (name, "collectionId", "createdById", "collectionOrder", "updatedAt") VALUES ('l', $1, $2, 1, '2020-01-01') RETURNING id`, collection, u.ID).Scan(&link); err != nil {
		t.Fatal(err)
	}
	return collection, link
}

func preview(t *testing.T, e *apitest.Env, link int) (*string, time.Time) {
	t.Helper()
	var p *string
	var updated time.Time
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT preview, "updatedAt" FROM "Link" WHERE id = $1`, link).Scan(&p, &updated); err != nil {
		t.Fatal(err)
	}
	return p, updated
}

func TestGenerate(t *testing.T) {
	e := apitest.New(t)
	dir := t.TempDir()
	g := Generator{DB: e.Deps.Pool, Storage: storage.Local{Root: dir}, MaxMB: 10, Now: time.Now}
	ctx := context.Background()

	collection, link := newLink(t, e)
	if !g.Generate(ctx, encodePNG(t, halves(30, 10)), collection, link) {
		t.Fatal("no preview")
	}
	p, updated := preview(t, e, link)
	want := "archives/preview/" + strconv.Itoa(collection) + "/" + strconv.Itoa(link) + ".jpeg"
	if p == nil || *p != want || updated.Year() == 2020 {
		t.Fatalf("preview %v, updated %v", p, updated)
	}
	written, err := os.ReadFile(filepath.Join(dir, want))
	if err != nil {
		t.Fatal(err)
	}
	if b := decode(t, written).Bounds(); b.Dx() != 1000 || b.Dy() != 333 {
		t.Errorf("written preview %v", b)
	}

	// Too large a preview marks the link instead.
	collection, link = newLink(t, e)
	g.MaxMB = 0.000001
	if g.Generate(ctx, encodePNG(t, halves(30, 10)), collection, link) {
		t.Fatal("preview over the limit kept")
	}
	if p, _ := preview(t, e, link); p == nil || *p != "unavailable" {
		t.Errorf("preview %v", p)
	}
	if _, err := os.Stat(filepath.Join(dir, "archives/preview", strconv.Itoa(collection))); !os.IsNotExist(err) {
		t.Errorf("folder written: %v", err)
	}

	// What isn't an image leaves the link alone.
	collection, link = newLink(t, e)
	if g.Generate(ctx, []byte("%PDF-1.4"), collection, link) {
		t.Fatal("preview of a PDF")
	}
	if p, _ := preview(t, e, link); p != nil {
		t.Errorf("preview %v", *p)
	}
}
