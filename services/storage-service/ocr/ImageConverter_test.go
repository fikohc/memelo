package ocr

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/conf"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, 0, color.RGBA{R: 255, A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func readAll(t *testing.T, d temp.Data) []byte {
	t.Helper()
	b, err := d.ReadAll()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return b
}

func newTestConverter(t *testing.T, thumbSize int) ImageConveter {
	t.Helper()
	c, err := NewImageConverter(&conf.Config{ImageConverter: &conf.ImageConverterConfig{ThumbSize: thumbSize}})
	if err != nil {
		t.Fatalf("new converter: %v", err)
	}
	return c
}

func TestConvert2Jpeg_PngBecomesJpegOfSameSize(t *testing.T) {
	c := newTestConverter(t, 10)

	out, err := c.Convert2Jpeg(context.Background(), temp.DataBytes(pngBytes(t, 40, 20)))
	if err != nil {
		t.Fatalf("convert: %v", err)
	}

	cfg, err := jpeg.DecodeConfig(bytes.NewReader(readAll(t, out)))
	if err != nil || cfg.Width != 40 || cfg.Height != 20 {
		t.Fatalf("jpeg config = %+v, err = %v, want a 40x20 jpeg", cfg, err)
	}
}

func TestGetSize(t *testing.T) {
	c := newTestConverter(t, 10)

	w, h, err := c.GetSize(context.Background(), temp.DataBytes(pngBytes(t, 40, 20)))
	if err != nil || w != 40 || h != 20 {
		t.Fatalf("size = %dx%d, err = %v, want 40x20", w, h, err)
	}
}

func TestMakeThumbnail_KeepsAspectRatioAtThumbWidth(t *testing.T) {
	c := newTestConverter(t, 10)

	out, err := c.MakeThumbnail(context.Background(), temp.DataBytes(pngBytes(t, 40, 20)))
	if err != nil {
		t.Fatalf("thumbnail: %v", err)
	}

	cfg, err := jpeg.DecodeConfig(bytes.NewReader(readAll(t, out)))
	if err != nil || cfg.Width != 10 || cfg.Height != 5 {
		t.Fatalf("thumbnail config = %+v, err = %v, want a 10x5 jpeg", cfg, err)
	}
}

func TestConvert2Jpeg_InvalidInput_Fails(t *testing.T) {
	c := newTestConverter(t, 10)

	if _, err := c.Convert2Jpeg(context.Background(), temp.DataBytes([]byte("not an image"))); err == nil {
		t.Fatal("convert of garbage succeeded, want an error")
	}
}
