package ocr

import (
	"context"
	"fmt"
	"sync"

	"github.com/davidbyttow/govips/v2/vips"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/conf"
)

// jpegQuality matches the default quality of the bimg-based converter this replaces.
const jpegQuality = 75

type ImageConveter interface {
	Convert2Jpeg(ctx context.Context, rawImage temp.Data) (temp.Data, error)
	MakeThumbnail(ctx context.Context, rawImage temp.Data) (temp.Data, error)
	GetSize(ctx context.Context, rawImage temp.Data) (int, int, error)
}

type ImageConveterImpl struct {
	config *conf.ImageConverterConfig
}

func (i *ImageConveterImpl) GetSize(ctx context.Context, rawImage temp.Data) (int, int, error) {
	img, err := loadImage(rawImage)
	if err != nil {
		return 0, 0, err
	}
	defer img.Close()
	return img.Width(), img.Height(), nil
}

func (i *ImageConveterImpl) Convert2Jpeg(ctx context.Context, rawImage temp.Data) (temp.Data, error) {
	img, err := loadImage(rawImage)
	if err != nil {
		return nil, err
	}
	defer img.Close()

	// Bake the EXIF orientation into the pixels, as bimg did by default.
	if err := img.AutoRotate(); err != nil {
		return nil, fmt.Errorf("image auto-rotate failed: %w", err)
	}
	return exportJpeg(img)
}

func (i *ImageConveterImpl) MakeThumbnail(ctx context.Context, rawImage temp.Data) (temp.Data, error) {
	img, err := loadImage(rawImage)
	if err != nil {
		return nil, err
	}
	defer img.Close()

	if err := img.AutoRotate(); err != nil {
		return nil, fmt.Errorf("image auto-rotate failed: %w", err)
	}

	newWidth := i.config.ThumbSize
	newHeight := int(float64(i.config.ThumbSize) / float64(img.Width()) * float64(img.Height()))
	if err := img.Thumbnail(newWidth, newHeight, vips.InterestingNone); err != nil {
		return nil, fmt.Errorf("image thumbnail failed: %w", err)
	}
	return exportJpeg(img)
}

func loadImage(rawImage temp.Data) (*vips.ImageRef, error) {
	imgData, err := rawImage.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("error reading image bytes: %w", err)
	}
	img, err := vips.NewImageFromBuffer(imgData)
	if err != nil {
		return nil, fmt.Errorf("error decoding image: %w", err)
	}
	return img, nil
}

func exportJpeg(img *vips.ImageRef) (temp.Data, error) {
	params := vips.NewJpegExportParams()
	params.Quality = jpegQuality
	bytesData, _, err := img.ExportJpeg(params)
	if err != nil {
		return nil, fmt.Errorf("image export to JPEG failed: %w", err)
	}
	return temp.DataBytes(bytesData), nil
}

// vipsStartOnce guards libvips' process-wide initialization: vips.Startup
// must run once per process, also when several fx apps run in one test binary.
// libvips is never shut down: vips.Shutdown can't be undone, and the process
// exit releases it.
var (
	vipsStartOnce sync.Once
	errVipsStart  error
)

// StartVips initializes libvips; it is safe to call more than once. libvips
// logs every operation at info level, so only warnings and errors are kept.
func StartVips() error {
	vipsStartOnce.Do(func() {
		vips.LoggingSettings(nil, vips.LogLevelWarning)
		if err := vips.Startup(nil); err != nil {
			errVipsStart = fmt.Errorf("start libvips: %w", err)
		}
	})
	return errVipsStart
}

func NewImageConverter(cfg *conf.Config) (ImageConveter, error) {
	if err := StartVips(); err != nil {
		return nil, err
	}
	return &ImageConveterImpl{
		config: cfg.ImageConverter,
	}, nil
}
