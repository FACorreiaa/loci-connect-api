package cityphoto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png" // register the PNG decoder for Decode
	"math"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register the WebP decoder for Decode
)

const (
	bakedWidth     = 640
	bakedMinHeight = bakedWidth * 3 / 4  // 480: the height of a 4:3 bake
	bakedMaxHeight = bakedWidth * 9 / 16 // 360: the height of a 16:9 bake
	blurRadius     = 10
	blurPasses     = 3
	// maxSourceSide caps either side of a source photo, and maxSourcePixels its
	// area, so a tiny file that declares a huge canvas cannot exhaust memory.
	// 24 MP is a 6000x4000 camera frame, and about 100 MB once decoded to
	// RGBA. It matters when a file has no thumbnail and the original is
	// fetched instead: the byte cap alone admits a compressed canvas far
	// larger than that.
	maxSourceSide   = 12000
	maxSourcePixels = 24_000_000
)

// maxBakedBytes is the size cap; a variable only so tests can lower it.
var maxBakedBytes = 15 * 1024

// backdrop is what transparent source pixels turn into, so they do not go black.
var backdrop = color.RGBA{R: 0x80, G: 0x80, B: 0x80, A: 0xFF}

// jpegQualities are tried in order until the result fits maxBakedBytes.
var jpegQualities = []int{60, 50, 40}

// ErrTooLarge means no quality setting got the baked photo under 15 KB.
var ErrTooLarge = errors.New("baked photo over 15 KB")

// ErrBadSource means the source photo is empty or declares an unsafe size.
var ErrBadSource = errors.New("city photo source has unusable dimensions")

// Baked is the small, pre-blurred picture the hero shows full-bleed.
type Baked struct {
	JPEG          []byte
	Width, Height int
	DominantColor string // "#RRGGBB", upper case
	SHA256        string // hex of JPEG
}

// Decode decodes a JPEG, PNG or WebP after reading only its header, so a
// source that declares an oversized canvas is refused before any pixels are
// allocated.
func Decode(data []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode city photo header: %w", err)
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode city photo: %w", err)
	}
	return img, nil
}

func checkDimensions(w, h int) error {
	if w <= 0 || h <= 0 || w > maxSourceSide || h > maxSourceSide || w*h > maxSourcePixels {
		return fmt.Errorf("%w: %dx%d", ErrBadSource, w, h)
	}
	return nil
}

// Bake crops src to between 4:3 and 16:9, resizes it to 640 px wide, blurs it
// with three box-blur passes and encodes a JPEG under 15 KB. It is pure: no
// I/O, no goroutines.
func Bake(src image.Image) (Baked, error) {
	sb := src.Bounds()
	if err := checkDimensions(sb.Dx(), sb.Dy()); err != nil {
		return Baked{}, err
	}

	crop, height := cropRect(sb)
	img := image.NewRGBA(image.Rect(0, 0, bakedWidth, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(backdrop), image.Point{}, draw.Src)
	xdraw.ApproxBiLinear.Scale(img, img.Bounds(), src, crop, draw.Over, nil)

	for range blurPasses {
		boxBlur(img, blurRadius)
	}

	data, err := encode(img)
	if err != nil {
		return Baked{}, err
	}
	sum := sha256.Sum256(data)
	return Baked{
		JPEG:          data,
		Width:         bakedWidth,
		Height:        height,
		DominantColor: meanColour(img),
		SHA256:        hex.EncodeToString(sum[:]),
	}, nil
}

// cropRect centre-crops b to an aspect between 4:3 and 16:9 and returns the
// crop with the baked height. A portrait or square source loses height to
// become 4:3 (480 px); a panorama loses width to become 16:9 (360 px), so it
// does not bake to a thin strip; anything between keeps its whole frame. The
// two cropped cases use the exact height rather than one rounded from the
// crop, which integer division can leave a pixel off.
func cropRect(b image.Rectangle) (image.Rectangle, int) {
	w, h := b.Dx(), b.Dy()
	switch {
	case w*3 < h*4:
		want := max(1, w*3/4)
		top := b.Min.Y + (h-want)/2
		return image.Rect(b.Min.X, top, b.Max.X, top+want), bakedMinHeight
	case w*9 > h*16:
		want := max(1, h*16/9)
		left := b.Min.X + (w-want)/2
		return image.Rect(left, b.Min.Y, left+want, b.Max.Y), bakedMaxHeight
	default:
		return b, max(1, int(math.Round(float64(bakedWidth)*float64(h)/float64(w))))
	}
}

func encode(img image.Image) ([]byte, error) {
	for _, q := range jpegQualities {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
		if buf.Len() <= maxBakedBytes {
			return buf.Bytes(), nil
		}
	}
	return nil, ErrTooLarge
}

// boxBlur blurs img in place with a separable box of the given radius, clamping
// at the edges.
func boxBlur(img *image.RGBA, radius int) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	tmp := make([]uint8, len(img.Pix))
	// Horizontal: img.Pix -> tmp.
	blurLines(img.Pix, tmp, h, w, img.Stride, 4, radius)
	// Vertical: tmp -> img.Pix.
	blurLines(tmp, img.Pix, w, h, 4, img.Stride, radius)
}

// blurLines blurs `lines` lines of `n` samples each. lineStep and step are the
// byte distances between lines and between samples along a line.
func blurLines(in, out []uint8, lines, n, lineStep, step, radius int) {
	span := 2*radius + 1
	for l := range lines {
		base := l * lineStep
		for c := range 3 {
			at := func(i int) int {
				if i < 0 {
					i = 0
				} else if i >= n {
					i = n - 1
				}
				return int(in[base+i*step+c])
			}
			sum := 0
			for i := -radius; i <= radius; i++ {
				sum += at(i)
			}
			for i := range n {
				out[base+i*step+c] = uint8((sum + span/2) / span)
				sum += at(i+radius+1) - at(i-radius)
			}
		}
		for i := range n {
			out[base+i*step+3] = in[base+i*step+3]
		}
	}
}

func meanColour(img *image.RGBA) string {
	var r, g, b, n uint64
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		row := img.Pix[(y-img.Rect.Min.Y)*img.Stride:]
		for x := 0; x < img.Rect.Dx(); x++ {
			r += uint64(row[x*4])
			g += uint64(row[x*4+1])
			b += uint64(row[x*4+2])
			n++
		}
	}
	return fmt.Sprintf("#%02X%02X%02X", (r+n/2)/n, (g+n/2)/n, (b+n/2)/n)
}
