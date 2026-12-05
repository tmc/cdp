package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"

	"github.com/chromedp/cdproto/page"
)

// screenshotFormat returns the CDP format and MIME type for the given input.
func screenshotFormat(format string, quality int) (page.CaptureScreenshotFormat, string) {
	switch format {
	case "jpeg", "jpg":
		return page.CaptureScreenshotFormatJpeg, "image/jpeg"
	case "webp":
		return page.CaptureScreenshotFormatWebp, "image/webp"
	case "png", "":
		if quality > 0 {
			return page.CaptureScreenshotFormatJpeg, "image/jpeg"
		}
		return page.CaptureScreenshotFormatPng, "image/png"
	default:
		return page.CaptureScreenshotFormatPng, "image/png"
	}
}

// downsizeImage decodes an image, scales it so width <= maxWidth (preserving
// aspect ratio), and re-encodes it. If the image is already small enough it
// is returned unchanged.
func downsizeImage(data []byte, maxWidth int, mimeType string) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}

	bounds := src.Bounds()
	origW := bounds.Dx()
	if origW <= maxWidth {
		return data, nil
	}

	scale := float64(maxWidth) / float64(origW)
	newW := maxWidth
	newH := max(1, int(math.Round(float64(bounds.Dy())*scale)))

	dst := scaleBilinear(src, newW, newH)

	var buf bytes.Buffer
	switch mimeType {
	case "image/jpeg":
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
	default:
		if err := png.Encode(&buf, dst); err != nil {
			return nil, fmt.Errorf("encode png: %w", err)
		}
	}
	return buf.Bytes(), nil
}

// scaleBilinear scales src to (newW, newH) using bilinear interpolation.
func scaleBilinear(src image.Image, newW, newH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))

	xRatio := float64(sw) / float64(newW)
	yRatio := float64(sh) / float64(newH)

	for y := 0; y < newH; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		y0 := max(0, int(math.Floor(sy)))
		y1 := min(sh-1, y0+1)
		fy := math.Max(0, sy-float64(y0))

		for x := 0; x < newW; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			x0 := max(0, int(math.Floor(sx)))
			x1 := min(sw-1, x0+1)
			fx := math.Max(0, sx-float64(x0))

			c00 := color.NRGBAModel.Convert(src.At(sb.Min.X+x0, sb.Min.Y+y0)).(color.NRGBA)
			c10 := color.NRGBAModel.Convert(src.At(sb.Min.X+x1, sb.Min.Y+y0)).(color.NRGBA)
			c01 := color.NRGBAModel.Convert(src.At(sb.Min.X+x0, sb.Min.Y+y1)).(color.NRGBA)
			c11 := color.NRGBAModel.Convert(src.At(sb.Min.X+x1, sb.Min.Y+y1)).(color.NRGBA)

			dst.Set(x, y, color.NRGBA{
				R: bilerp(c00.R, c10.R, c01.R, c11.R, fx, fy),
				G: bilerp(c00.G, c10.G, c01.G, c11.G, fx, fy),
				B: bilerp(c00.B, c10.B, c01.B, c11.B, fx, fy),
				A: bilerp(c00.A, c10.A, c01.A, c11.A, fx, fy),
			})
		}
	}
	return dst
}

func bilerp(v00, v10, v01, v11 uint8, fx, fy float64) uint8 {
	top := float64(v00)*(1-fx) + float64(v10)*fx
	bot := float64(v01)*(1-fx) + float64(v11)*fx
	return uint8(math.Round(top*(1-fy) + bot*fy))
}
