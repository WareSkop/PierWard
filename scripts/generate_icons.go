package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "generate_icons failed: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	iconsDir := filepath.Join("public", "icons")
	faviconBase, err := loadPNG(filepath.Join(iconsDir, "favicon-base.png"))
	if err != nil {
		return err
	}
	appIcon, err := loadPNG(filepath.Join(iconsDir, "app-icon.png"))
	if err != nil {
		return err
	}

	faviconTargets := []struct {
		name string
		size int
	}{
		{"favicon-16x16.png", 16},
		{"favicon-32x32.png", 32},
		{"favicon-64x64.png", 64},
	}
	for _, t := range faviconTargets {
		dst := resizeRGBA(faviconBase, t.size, t.size)
		if err := savePNG(filepath.Join(iconsDir, t.name), dst); err != nil {
			return err
		}
		fmt.Printf("generated %s (%dx%d)\n", filepath.Join(iconsDir, t.name), t.size, t.size)
	}

	icoSizes := []int{16, 32, 48}
	icoFrames := make([][]byte, 0, len(icoSizes))
	for _, sz := range icoSizes {
		var buf bytes.Buffer
		if err := png.Encode(&buf, resizeRGBA(faviconBase, sz, sz)); err != nil {
			return fmt.Errorf("encode ico frame %d: %w", sz, err)
		}
		icoFrames = append(icoFrames, buf.Bytes())
	}
	icoPath := filepath.Join("public", "favicon.ico")
	if err := writeICO(icoPath, icoFrames, icoSizes); err != nil {
		return err
	}
	fmt.Printf("generated %s (16x16, 32x32, 48x48)\n", icoPath)

	appTargets := []struct {
		name string
		size int
	}{
		{"icon-128x128.png", 128},
		{"apple-touch-icon.png", 180},
		{"icon-192x192.png", 192},
		{"icon-512x512.png", 512},
	}
	for _, t := range appTargets {
		dst := resizeRGBA(appIcon, t.size, t.size)
		if err := savePNG(filepath.Join(iconsDir, t.name), dst); err != nil {
			return err
		}
		fmt.Printf("generated %s (%dx%d)\n", filepath.Join(iconsDir, t.name), t.size, t.size)
	}
	return nil
}

func loadPNG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	return img, nil
}

func savePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer f.Close()
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(f, img); err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	return nil
}

// resizeRGBA downscales src to dstW x dstH using premultiplied-alpha area averaging
// so transparent edges remain crisp without dark or white halos.
func resizeRGBA(src image.Image, dstW, dstH int) *image.NRGBA {
	b := src.Bounds()
	srcW := b.Dx()
	srcH := b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))

	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)

	for dy := 0; dy < dstH; dy++ {
		sy0 := int(float64(dy) * scaleY)
		sy1 := int(float64(dy+1) * scaleY)
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > srcH {
			sy1 = srcH
		}
		for dx := 0; dx < dstW; dx++ {
			sx0 := int(float64(dx) * scaleX)
			sx1 := int(float64(dx+1) * scaleX)
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > srcW {
				sx1 = srcW
			}

			var sumR, sumG, sumB, sumA float64
			var count float64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					// RGBA() returns 16-bit alpha-premultiplied values in [0, 65535].
					r, g, bl, a := src.At(b.Min.X+sx, b.Min.Y+sy).RGBA()
					sumR += float64(r)
					sumG += float64(g)
					sumB += float64(bl)
					sumA += float64(a)
					count++
				}
			}
			if count == 0 {
				continue
			}
			avgA := sumA / count
			if avgA <= 0.5 {
				dst.SetNRGBA(dx, dy, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
				continue
			}
			// Un-premultiply back to non-premultiplied 8-bit NRGBA.
			r8 := clampUint8((sumR / count) * 255.0 / avgA)
			g8 := clampUint8((sumG / count) * 255.0 / avgA)
			b8 := clampUint8((sumB / count) * 255.0 / avgA)
			a8 := clampUint8(avgA / 257.0)
			dst.SetNRGBA(dx, dy, color.NRGBA{R: r8, G: g8, B: b8, A: a8})
		}
	}
	return dst
}

func clampUint8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func writeICO(path string, pngFrames [][]byte, sizes []int) error {
	if len(pngFrames) != len(sizes) {
		return fmt.Errorf("frame/size mismatch")
	}
	var out bytes.Buffer
	// ICONDIR header: reserved=0, type=1 (ICO), count=len(pngFrames)
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(pngFrames)))

	offset := uint32(6 + 16*len(pngFrames))
	for i, frame := range pngFrames {
		sz := sizes[i]
		var wByte, hByte uint8
		if sz < 256 {
			wByte = uint8(sz)
			hByte = uint8(sz)
		}
		out.WriteByte(wByte)
		out.WriteByte(hByte)
		out.WriteByte(0) // color count
		out.WriteByte(0) // reserved
		_ = binary.Write(&out, binary.LittleEndian, uint16(1))
		_ = binary.Write(&out, binary.LittleEndian, uint16(32))
		_ = binary.Write(&out, binary.LittleEndian, uint32(len(frame)))
		_ = binary.Write(&out, binary.LittleEndian, offset)
		offset += uint32(len(frame))
	}
	for _, frame := range pngFrames {
		out.Write(frame)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
