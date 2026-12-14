package cityphoto

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"math/rand"
	"regexp"
	"testing"
)

func noiseImage(w, h int, seed int64) *image.RGBA {
	r := rand.New(rand.NewSource(seed)) //nolint:gosec // deterministic test data
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(r.Intn(256))
		img.Pix[i+1] = uint8(r.Intn(256))
		img.Pix[i+2] = uint8(r.Intn(256))
		img.Pix[i+3] = 255
	}
	return img
}

func solidImage(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func luminanceStdDev(img image.Image) float64 {
	b := img.Bounds()
	var sum, sumSq, n float64
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			l := float64(color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y)
			sum += l
			sumSq += l * l
			n++
		}
	}
	mean := sum / n
	return math.Sqrt(sumSq/n - mean*mean)
}

func TestBakeSize(t *testing.T) {
	got, err := Bake(noiseImage(1600, 1200, 1))
	if err != nil {
		t.Fatalf("Bake: %v", err)
	}
	if got.Width != 640 || got.Height != 480 {
		t.Fatalf("size = %dx%d, want 640x480", got.Width, got.Height)
	}
	if len(got.JPEG) > 15*1024 {
		t.Fatalf("jpeg is %d bytes, want <= %d", len(got.JPEG), 15*1024)
	}
	dec, err := jpeg.Decode(bytes.NewReader(got.JPEG))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	if dec.Bounds().Dx() != 640 || dec.Bounds().Dy() != 480 {
		t.Fatalf("decoded size = %v", dec.Bounds())
	}
	t.Logf("noise 1600x1200 -> %d bytes", len(got.JPEG))
}

func TestBakePortraitBecomesFourByThree(t *testing.T) {
	got, err := Bake(noiseImage(1000, 2000, 2))
	if err != nil {
		t.Fatalf("Bake: %v", err)
	}
	if got.Width != 640 || got.Height != 480 {
		t.Fatalf("size = %dx%d, want 640x480", got.Width, got.Height)
	}
}

// A source between 4:3 and 16:9 keeps its own aspect.
func TestBakeWideKeepsItsAspect(t *testing.T) {
	got, err := Bake(solidImage(1600, 1000, color.RGBA{A: 255}))
	if err != nil {
		t.Fatalf("Bake: %v", err)
	}
	if got.Width != 640 || got.Height != 400 {
		t.Fatalf("size = %dx%d, want 640x400", got.Width, got.Height)
	}
}

// M8: a source wider than 16:9 is centre-cropped to 16:9 first, so a
// panorama bakes to 640x360 rather than a thin strip.
func TestBakePanoramaIsCroppedToSixteenByNine(t *testing.T) {
	for _, size := range [][2]int{{2000, 200}, {2000, 1000}, {1600, 900}, {1601, 900}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			got, err := Bake(solidImage(size[0], size[1], color.RGBA{A: 255}))
			if err != nil {
				t.Fatalf("Bake: %v", err)
			}
			if got.Width != 640 || got.Height != 360 {
				t.Fatalf("size = %dx%d, want 640x360", got.Width, got.Height)
			}
		})
	}
}

// The crop is centred: a panorama whose middle is red and whose sides are
// blue bakes red.
func TestBakePanoramaCropIsCentred(t *testing.T) {
	src := solidImage(3200, 360, color.RGBA{B: 255, A: 255})
	for y := range 360 {
		for x := 1280; x < 1920; x++ {
			src.SetRGBA(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	got, err := Bake(src)
	if err != nil {
		t.Fatalf("Bake: %v", err)
	}
	if got.DominantColor[1:3] < "C0" || got.DominantColor[5:7] > "40" {
		t.Errorf("dominant colour = %s, want the red centre", got.DominantColor)
	}
}

// M4: the area cap is 24 MP, side cap unchanged, so the original file that
// stands in for a missing thumbnail is still bounded.
func TestCheckDimensionsCapsTheArea(t *testing.T) {
	for _, tc := range []struct {
		w, h int
		ok   bool
	}{
		{6000, 4000, true},
		{4000, 6000, true},
		{5000, 5000, false},
		{6000, 4001, false},
		{maxSourceSide, 2000, true},
		{maxSourceSide + 1, 10, false},
	} {
		err := checkDimensions(tc.w, tc.h)
		if (err == nil) != tc.ok {
			t.Errorf("%dx%d: err = %v, want ok=%v", tc.w, tc.h, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrBadSource) {
			t.Errorf("%dx%d: err = %v, want ErrBadSource", tc.w, tc.h, err)
		}
	}
	// Bake refuses on bounds alone, before touching a pixel.
	if _, err := Bake(&image.Gray{Rect: image.Rect(0, 0, 5000, 5000)}); !errors.Is(err, ErrBadSource) {
		t.Errorf("Bake 25 MP: err = %v, want ErrBadSource", err)
	}
}

func TestBakeDominantColour(t *testing.T) {
	got, err := Bake(solidImage(800, 600, color.RGBA{R: 255, A: 255}))
	if err != nil {
		t.Fatalf("Bake: %v", err)
	}
	if !regexp.MustCompile(`^#[0-9A-F]{6}$`).MatchString(got.DominantColor) {
		t.Fatalf("colour %q is not upper-case #RRGGBB", got.DominantColor)
	}
	var r, g, b int
	if _, err := fmt.Sscanf(got.DominantColor, "#%02X%02X%02X", &r, &g, &b); err != nil {
		t.Fatalf("parse %q: %v", got.DominantColor, err)
	}
	if r < 0xF0 || g > 0x10 || b > 0x10 {
		t.Fatalf("colour %q is not red", got.DominantColor)
	}
}

func TestBakeBlursDetail(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 640, 480))
	for y := 0; y < 480; y++ {
		for x := 0; x < 640; x++ {
			v := uint8(0)
			if (x/2+y/2)%2 == 0 {
				v = 255
			}
			src.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	got, err := Bake(src)
	if err != nil {
		t.Fatalf("Bake: %v", err)
	}
	dec, err := jpeg.Decode(bytes.NewReader(got.JPEG))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	in, out := luminanceStdDev(src), luminanceStdDev(dec)
	if out >= 0.05*in {
		t.Fatalf("output std dev %.2f is not under 5%% of input %.2f", out, in)
	}
}

func TestBakeIsDeterministic(t *testing.T) {
	a, err := Bake(noiseImage(900, 700, 3))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Bake(noiseImage(900, 700, 3))
	if err != nil {
		t.Fatal(err)
	}
	if a.SHA256 == "" || a.SHA256 != b.SHA256 {
		t.Fatalf("sha256 differs: %q vs %q", a.SHA256, b.SHA256)
	}
}

func TestBakeRefusesOversizedSource(t *testing.T) {
	// A sparse image header is enough: Bake must refuse on bounds alone.
	huge := &image.Gray{Rect: image.Rect(0, 0, maxSourceSide+1, 10)}
	if _, err := Bake(huge); err == nil {
		t.Fatal("want an error for an oversized source")
	}
}

func TestBakeRefusesEmptySource(t *testing.T) {
	if _, err := Bake(image.NewRGBA(image.Rect(0, 0, 0, 0))); err == nil {
		t.Fatal("want an error for an empty source")
	}
}

func TestDecodeChecksDimensionsBeforeDecoding(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, maxSourceSide+1, 1))); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(buf.Bytes()); err == nil {
		t.Fatal("want an error for an oversized PNG")
	}
	buf.Reset()
	if err := png.Encode(&buf, solidImage(40, 30, color.RGBA{G: 255, A: 255})); err != nil {
		t.Fatal(err)
	}
	img, err := Decode(buf.Bytes())
	if err != nil || img.Bounds().Dx() != 40 {
		t.Fatalf("Decode small png: %v %v", img, err)
	}
}

func TestBakeBusyImagesStayUnderTheCap(t *testing.T) {
	for _, block := range []int{1, 4, 16, 32, 64, 128} {
		r := rand.New(rand.NewSource(int64(block))) //nolint:gosec // deterministic test data
		src := image.NewRGBA(image.Rect(0, 0, 1280, 960))
		for by := 0; by < 960; by += block {
			for bx := 0; bx < 1280; bx += block {
				c := color.RGBA{uint8(r.Intn(256)), uint8(r.Intn(256)), uint8(r.Intn(256)), 255}
				for y := by; y < by+block && y < 960; y++ {
					for x := bx; x < bx+block && x < 1280; x++ {
						src.SetRGBA(x, y, c)
					}
				}
			}
		}
		got, err := Bake(src)
		if err != nil {
			t.Fatalf("block %d: %v", block, err)
		}
		t.Logf("random %dpx blocks -> %d bytes", block, len(got.JPEG))
	}
}

// The next two tests lower package state and so must not run in parallel.
func TestBakeTooLargeWhenNothingFits(t *testing.T) {
	old := maxBakedBytes
	t.Cleanup(func() { maxBakedBytes = old })
	maxBakedBytes = 10
	if _, err := Bake(noiseImage(800, 600, 4)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

func TestBakeStepsQualityDownToFit(t *testing.T) {
	src := noiseImage(800, 600, 5)
	full, err := Bake(src)
	if err != nil {
		t.Fatal(err)
	}
	old := maxBakedBytes
	t.Cleanup(func() { maxBakedBytes = old })
	maxBakedBytes = len(full.JPEG) - 1 // q60 no longer fits
	got, err := Bake(src)
	if err != nil {
		t.Fatalf("Bake: %v", err)
	}
	if len(got.JPEG) >= len(full.JPEG) || len(got.JPEG) > maxBakedBytes {
		t.Fatalf("got %d bytes, q60 was %d, cap %d", len(got.JPEG), len(full.JPEG), maxBakedBytes)
	}
}

func TestBakeTransparentSourceIsNotBlack(t *testing.T) {
	got, err := Bake(image.NewNRGBA(image.Rect(0, 0, 800, 600)))
	if err != nil {
		t.Fatal(err)
	}
	if got.DominantColor == "#000000" {
		t.Fatalf("transparent source baked to %s", got.DominantColor)
	}
	t.Logf("transparent -> %s", got.DominantColor)
}

func TestBakeOddWidthPortraitIsExactly480(t *testing.T) {
	for _, w := range []int{1001, 1003, 999, 641} {
		got, err := Bake(solidImage(w, 1200, color.RGBA{B: 200, A: 255}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Width != 640 || got.Height != 480 {
			t.Fatalf("width %d: size = %dx%d, want 640x480", w, got.Width, got.Height)
		}
	}
}
