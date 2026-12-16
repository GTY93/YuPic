package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
	_ "golang.org/x/image/webp"
)

var (
	errUnsupported = errors.New("不支持或无法安全处理的图片格式")
	errTooLarge    = errors.New("图片像素超过限制")
	errCorrupt     = errors.New("图片文件损坏或格式无效")
)

type ProcessOptions struct {
	MaxPixels    int64
	Allowed      map[string]bool
	HEICConvert  bool
	AutoCompress bool
	Quality      int
	AutoWebP     bool
	MaxWidth     int
	Mode         string // "upload" or "cleanup"
	TmpDir       string
	// Ctx cancels in-flight image work (including libvips/cwebp/jpegtran
	// subprocesses) when the HTTP client disconnects or the handler times out.
	Ctx context.Context
}

func (o ProcessOptions) context() context.Context {
	if o.Ctx != nil {
		return o.Ctx
	}
	return context.Background()
}

func subprocessContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, timeout)
}

type Processed struct {
	Data   []byte
	Format string
	Width  int
	Height int
}

func detectFormat(b []byte) string {
	if len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF {
		return "jpeg"
	}
	if len(b) >= 8 && bytes.Equal(b[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}) {
		return "png"
	}
	if len(b) >= 6 && (bytes.Equal(b[:6], []byte("GIF87a")) || bytes.Equal(b[:6], []byte("GIF89a"))) {
		return "gif"
	}
	if len(b) >= 12 && bytes.Equal(b[:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")) {
		return "webp"
	}
	if len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
		brand := string(b[8:12])
		if brand == "avif" || brand == "avis" {
			return "avif"
		}
		switch brand {
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs", "mif1", "msf1":
			return "heic"
		}
		// Check compatible brands for mif1/avif.
		if len(b) >= 16 {
			for off := 16; off+4 <= len(b) && off < 64; off += 4 {
				br := string(b[off : off+4])
				if br == "avif" || br == "avis" {
					return "avif"
				}
				if br == "heic" || br == "heix" || br == "mif1" {
					return "heic"
				}
			}
		}
	}
	if len(b) >= 4 && (bytes.Contains(b[:minInt(len(b), 512)], []byte("<svg")) || bytes.Contains(bytes.ToLower(b[:minInt(len(b), 512)]), []byte("<svg"))) {
		return "svg"
	}
	return ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (o ProcessOptions) formatAllowed(f string) bool {
	if o.Allowed == nil {
		return true
	}
	switch f {
	case "jpeg":
		return o.Allowed["jpg"] || o.Allowed["jpeg"]
	case "heic":
		return o.Allowed["heic"] || o.Allowed["heif"]
	case "avif":
		return o.Allowed["avif"]
	default:
		return o.Allowed[f]
	}
}

func ProcessImage(data []byte, opts ProcessOptions) (*Processed, error) {
	ctx := opts.context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.MaxPixels <= 0 {
		opts.MaxPixels = 24_000_000
	}
	if opts.Quality <= 0 {
		opts.Quality = 85
	}
	format := detectFormat(data)
	if format == "" {
		return nil, errUnsupported
	}
	if format == "svg" {
		return nil, errors.New("SVG 默认禁止上传")
	}
	if !opts.formatAllowed(format) {
		return nil, errors.New("该图片格式未在后台启用或暂不支持")
	}
	var out []byte
	var w, h int
	var err error
	origFormat := format
	switch format {
	case "jpeg":
		out, w, h, err = sanitizeJPEG(data, opts.TmpDir, opts.MaxPixels, ctx)
	case "png":
		out, w, h, err = sanitizePNG(data, opts.MaxPixels)
	case "gif":
		out, w, h, err = sanitizeGIF(data, opts.MaxPixels)
	case "webp":
		out, w, h, err = sanitizeWebP(data, opts.MaxPixels, opts.TmpDir, ctx)
	case "heic", "avif":
		if !opts.HEICConvert {
			return nil, errors.New("HEIC/HEIF/AVIF 转换已在后台关闭")
		}
		conv, err := convertWithVips(data, opts.TmpDir, opts.MaxPixels, ctx)
		if err != nil {
			return nil, err
		}
		// Sanitize the converted output again so no metadata from conversion can leak.
		switch detectFormat(conv) {
		case "jpeg":
			out, w, h, err = sanitizeJPEG(conv, opts.TmpDir, opts.MaxPixels, ctx)
			format = "jpeg"
		case "png":
			out, w, h, err = sanitizePNG(conv, opts.MaxPixels)
			format = "png"
		default:
			err = errors.New("HEIC/AVIF 转换结果格式异常")
		}
	default:
		return nil, errUnsupported
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w <= 0 || h <= 0 || int64(w)*int64(h) > opts.MaxPixels {
		return nil, errTooLarge
	}
	if opts.Mode == "cleanup" {
		return &Processed{Data: out, Format: format, Width: w, Height: h}, nil
	}
	// Optional resize / compression / WebP conversion, independent of privacy stripping.
	if opts.MaxWidth > 0 && w > opts.MaxWidth && format != "gif" {
		if resized, nw, nh, ok := resizeStatic(out, format, opts.MaxWidth, opts.TmpDir, ctx); ok {
			out, w, h = resized, nw, nh
		}
	}
	if opts.AutoWebP && (format == "jpeg" || format == "png") && !(format == "png" && isAnimatedPNG(out)) {
		if webpData, ok := encodeWebP(out, format, opts.Quality, opts.TmpDir, ctx); ok && len(webpData) > 0 && len(webpData) < len(out) {
			if _, nw, nh, err := sanitizeWebP(webpData, opts.MaxPixels, opts.TmpDir, ctx); err == nil {
				out, format, w, h = webpData, "webp", nw, nh
			}
		}
	}
	if opts.AutoCompress {
		if compressed, ok := compressImage(out, format, opts.Quality, opts.TmpDir, ctx); ok && len(compressed) > 0 && len(compressed) < len(out) {
			out = compressed
		}
	}
	_ = origFormat
	return &Processed{Data: out, Format: format, Width: w, Height: h}, nil
}

// ---------------- JPEG ----------------

func sanitizeJPEG(b []byte, tmpDir string, maxPixels int64, ctx context.Context) ([]byte, int, int, error) {
	stripped, orient, w, h, err := stripJPEG(b)
	if err != nil {
		return nil, 0, 0, err
	}
	if w <= 0 || h <= 0 || int64(w)*int64(h) > maxPixels {
		return nil, 0, 0, errTooLarge
	}
	// Full decode validation.
	img, err := jpeg.Decode(bytes.NewReader(stripped))
	if err != nil {
		return nil, 0, 0, errCorrupt
	}
	bw, bh := img.Bounds().Dx(), img.Bounds().Dy()
	if bw != w || bh != h {
		w, h = bw, bh
	}
	if orient >= 2 && orient <= 8 {
		transformed, err := transformJPEG(stripped, orient, tmpDir, ctx)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("修正图片方向失败：%w", err)
		}
		ns, _, nw, nh, e := stripJPEG(transformed)
		if e != nil {
			return nil, 0, 0, fmt.Errorf("修正图片方向后校验失败：%w", e)
		}
		stripped, w, h = ns, nw, nh
		if _, err := jpeg.Decode(bytes.NewReader(stripped)); err != nil {
			return nil, 0, 0, errCorrupt
		}
	}
	if int64(w)*int64(h) > maxPixels {
		return nil, 0, 0, errTooLarge
	}
	return stripped, w, h, nil
}

func readExifOrientation(payload []byte) int {
	if len(payload) < 14 || !bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
		return 0
	}
	t := payload[6:]
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(t[2:4]) != 42 {
		return 0
	}
	off := int(bo.Uint32(t[4:8]))
	if off < 8 || off+2 > len(t) {
		return 0
	}
	n := int(bo.Uint16(t[off : off+2]))
	off += 2
	for i := 0; i < n; i++ {
		if off+12 > len(t) {
			break
		}
		tag := bo.Uint16(t[off : off+2])
		typ := bo.Uint16(t[off+2 : off+4])
		cnt := bo.Uint32(t[off+4 : off+8])
		if tag == 0x0112 && typ == 3 && cnt >= 1 {
			v := int(bo.Uint16(t[off+8 : off+10]))
			if v >= 1 && v <= 8 {
				return v
			}
		}
		off += 12
	}
	return 0
}

func stripJPEG(b []byte) ([]byte, int, int, int, error) {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return nil, 0, 0, 0, errCorrupt
	}
	out := make([]byte, 0, len(b))
	out = append(out, 0xFF, 0xD8)
	orient := 0
	w, h := 0, 0
	i := 2
	sawSOS := false
	for i < len(b) {
		if b[i] != 0xFF {
			return nil, 0, 0, 0, errCorrupt
		}
		for i < len(b) && b[i] == 0xFF {
			i++
		}
		if i >= len(b) {
			return nil, 0, 0, 0, errCorrupt
		}
		m := b[i]
		i++
		if m == 0xD9 {
			if !sawSOS || w == 0 || h == 0 {
				return nil, 0, 0, 0, errCorrupt
			}
			out = append(out, 0xFF, 0xD9)
			if orient == 0 {
				orient = 1
			}
			return out, orient, w, h, nil
		}
		if m == 0x01 || (m >= 0xD0 && m <= 0xD7) {
			return nil, 0, 0, 0, errCorrupt
		}
		if i+2 > len(b) {
			return nil, 0, 0, 0, errCorrupt
		}
		segLen := int(binary.BigEndian.Uint16(b[i : i+2]))
		if segLen < 2 || i+segLen > len(b) {
			return nil, 0, 0, 0, errCorrupt
		}
		payload := b[i+2 : i+segLen]
		segBytes := b[i-2 : i+segLen]
		i += segLen
		switch {
		case m == 0xE0:
			if bytes.HasPrefix(payload, []byte("JFIF\x00")) {
				out = append(out, segBytes...)
			}
		case m == 0xE1:
			if o := readExifOrientation(payload); o != 0 && orient == 0 {
				orient = o
			}
			// Drop EXIF and XMP (both live in APP1).
		case m == 0xE2:
			if bytes.HasPrefix(payload, []byte("ICC_PROFILE\x00")) {
				out = append(out, segBytes...)
			}
		case m == 0xEE:
			if bytes.HasPrefix(payload, []byte("Adobe")) {
				out = append(out, segBytes...)
			}
		case m == 0xED, m == 0xFE, (m >= 0xE3 && m <= 0xEF):
			// IPTC/Photoshop APP13, comments, unknown APPn: drop.
		case m == 0xDA:
			sawSOS = true
			out = append(out, segBytes...)
			// Entropy-coded data until next real marker.
			for i < len(b) {
				if b[i] != 0xFF {
					out = append(out, b[i])
					i++
					continue
				}
				if i+1 >= len(b) {
					return nil, 0, 0, 0, errCorrupt
				}
				nxt := b[i+1]
				if nxt == 0x00 || (nxt >= 0xD0 && nxt <= 0xD7) {
					out = append(out, 0xFF, nxt)
					i += 2
					continue
				}
				if nxt == 0xFF {
					out = append(out, 0xFF)
					i++
					continue
				}
				break
			}
		default:
			// SOF and other structural segments.
			if m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC {
				if len(payload) < 5 {
					return nil, 0, 0, 0, errCorrupt
				}
				h = int(binary.BigEndian.Uint16(payload[1:3]))
				w = int(binary.BigEndian.Uint16(payload[3:5]))
			}
			out = append(out, segBytes...)
		}
	}
	return nil, 0, 0, 0, errCorrupt
}

func transformJPEG(data []byte, orientation int, tmpDir string, ctx context.Context) ([]byte, error) {
	args := []string{"-copy", "all"}
	switch orientation {
	case 2:
		args = append(args, "-flip", "horizontal")
	case 3:
		args = append(args, "-rotate", "180")
	case 4:
		args = append(args, "-flip", "vertical")
	case 5:
		args = append(args, "-transpose")
	case 6:
		args = append(args, "-rotate", "90")
	case 7:
		args = append(args, "-transverse")
	case 8:
		args = append(args, "-rotate", "270")
	default:
		return data, nil
	}
	if dir, err := os.MkdirTemp(tmpDir, "jp-"); err == nil {
		defer os.RemoveAll(dir)
		in := filepath.Join(dir, "in.jpg")
		outp := filepath.Join(dir, "out.jpg")
		if err := os.WriteFile(in, data, 0600); err == nil {
			runCtx, cancel := subprocessContext(ctx, 25*time.Second)
			defer cancel()
			args = append(args, "-outfile", outp, in)
			cmd := exec.CommandContext(runCtx, "jpegtran", args...)
			if out, err := cmd.CombinedOutput(); err == nil {
				if b, err := os.ReadFile(outp); err == nil && len(b) > 0 {
					return b, nil
				}
			} else {
				_ = out
			}
		}
	}
	// Fallback: decode, transform, re-encode at high quality.
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	t := orientImage(img, orientation)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, t, &jpeg.Options{Quality: 95}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func orientImage(src image.Image, orientation int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw, dh := sw, sh
	if orientation >= 5 && orientation <= 8 {
		dw, dh = sh, sw
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var sx, sy int
			switch orientation {
			case 1:
				sx, sy = x, y
			case 2:
				sx, sy = sw-1-x, y
			case 3:
				sx, sy = sw-1-x, sh-1-y
			case 4:
				sx, sy = x, sh-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, sh-1-x
			case 7:
				sx, sy = sw-1-y, sh-1-x
			case 8:
				sx, sy = sw-1-y, x
			default:
				sx, sy = x, y
			}
			dst.Set(x, y, src.At(b.Min.X+sx, b.Min.Y+sy))
		}
	}
	return dst
}

// ---------------- PNG ----------------

func sanitizePNG(b []byte, maxPixels int64) ([]byte, int, int, error) {
	sig := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	if len(b) < 8+12 || !bytes.Equal(b[:8], sig) {
		return nil, 0, 0, errCorrupt
	}
	out := make([]byte, 0, len(b))
	out = append(out, sig...)
	i := 8
	seenIHDR, seenIDAT, seenIEND := false, false, false
	var w, h int
	keep := map[string]bool{
		"IHDR": true, "PLTE": true, "IDAT": true, "IEND": true,
		"tRNS": true, "cHRM": true, "gAMA": true, "iCCP": true, "sRGB": true,
		"sBIT": true, "bKGD": true, "pHYs": true,
		// APNG animation chunks are structural, not metadata.
		"acTL": true, "fcTL": true, "fdAT": true,
	}
	for i < len(b) {
		if i+12 > len(b) {
			return nil, 0, 0, errCorrupt
		}
		length := int(binary.BigEndian.Uint32(b[i : i+4]))
		if length < 0 || length > len(b)-i-12 {
			return nil, 0, 0, errCorrupt
		}
		typ := string(b[i+4 : i+8])
		data := b[i+8 : i+8+length]
		crc := binary.BigEndian.Uint32(b[i+8+length : i+12+length])
		if crc32.ChecksumIEEE(b[i+4:i+8+length]) != crc {
			return nil, 0, 0, errCorrupt
		}
		chunk := b[i : i+12+length]
		i += 12 + length
		if !seenIHDR && typ != "IHDR" {
			return nil, 0, 0, errCorrupt
		}
		switch typ {
		case "IHDR":
			if seenIHDR || len(data) != 13 {
				return nil, 0, 0, errCorrupt
			}
			w = int(binary.BigEndian.Uint32(data[0:4]))
			h = int(binary.BigEndian.Uint32(data[4:8]))
			if w <= 0 || h <= 0 || w > 1<<20 || h > 1<<20 {
				return nil, 0, 0, errCorrupt
			}
			if int64(w)*int64(h) > maxPixels {
				return nil, 0, 0, errTooLarge
			}
			seenIHDR = true
		case "IDAT":
			seenIDAT = true
		case "IEND":
			seenIEND = true
		}
		if keep[typ] {
			out = append(out, chunk...)
		}
		if seenIEND {
			break
		}
	}
	if !seenIHDR || !seenIDAT || !seenIEND {
		return nil, 0, 0, errCorrupt
	}
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		return nil, 0, 0, errCorrupt
	}
	return out, w, h, nil
}

func isAnimatedPNG(b []byte) bool {
	return bytes.Contains(b, []byte("acTL"))
}

// ---------------- GIF ----------------

func skipSubBlocks(b []byte, i int) (int, bool) {
	for {
		if i >= len(b) {
			return 0, false
		}
		n := int(b[i])
		i++
		if n == 0 {
			return i, true
		}
		if i+n > len(b) {
			return 0, false
		}
		i += n
	}
}

func sanitizeGIF(b []byte, maxPixels int64) ([]byte, int, int, error) {
	if len(b) < 13 {
		return nil, 0, 0, errCorrupt
	}
	if !(bytes.Equal(b[:6], []byte("GIF87a")) || bytes.Equal(b[:6], []byte("GIF89a"))) {
		return nil, 0, 0, errCorrupt
	}
	w := int(binary.LittleEndian.Uint16(b[6:8]))
	h := int(binary.LittleEndian.Uint16(b[8:10]))
	if w <= 0 || h <= 0 || int64(w)*int64(h) > maxPixels {
		return nil, 0, 0, errTooLarge
	}
	packed := b[10]
	i := 13
	out := make([]byte, 0, len(b))
	out = append(out, b[:13]...)
	if packed&0x80 != 0 {
		n := 3 * (1 << ((packed & 0x07) + 1))
		if i+n > len(b) {
			return nil, 0, 0, errCorrupt
		}
		out = append(out, b[i:i+n]...)
		i += n
	}
	frames := 0
	var totalPixels int64
	for {
		if i >= len(b) {
			return nil, 0, 0, errCorrupt
		}
		block := b[i]
		switch block {
		case 0x3B:
			out = append(out, 0x3B)
			if frames == 0 {
				return nil, 0, 0, errCorrupt
			}
			// Validate first frame decode and (when small enough) all frames.
			if _, err := gif.Decode(bytes.NewReader(out)); err != nil {
				return nil, 0, 0, errCorrupt
			}
			if totalPixels <= maxPixels {
				if _, err := gif.DecodeAll(bytes.NewReader(out)); err != nil {
					return nil, 0, 0, errCorrupt
				}
			}
			return out, w, h, nil
		case 0x21:
			if i+2 >= len(b) {
				return nil, 0, 0, errCorrupt
			}
			label := b[i+1]
			start := i
			i += 2
			if label == 0xFF {
				// Application extension: keep only loop extensions.
				if i >= len(b) {
					return nil, 0, 0, errCorrupt
				}
				firstLen := int(b[i])
				if firstLen != 11 || i+1+firstLen > len(b) {
					return nil, 0, 0, errCorrupt
				}
				ident := string(b[i+1 : i+1+11])
				end, ok := skipSubBlocks(b, i)
				if !ok {
					return nil, 0, 0, errCorrupt
				}
				if ident == "NETSCAPE2.0" || ident == "ANIMEXTS1.0" {
					out = append(out, b[start:end]...)
				}
				i = end
			} else {
				end, ok := skipSubBlocks(b, i)
				if !ok {
					return nil, 0, 0, errCorrupt
				}
				if label == 0xF9 { // Graphic Control Extension
					out = append(out, b[start:end]...)
				}
				// Comments (0xFE), plain text (0x01) and others are dropped.
				i = end
			}
		case 0x2C:
			if i+10 > len(b) {
				return nil, 0, 0, errCorrupt
			}
			fw := int(binary.LittleEndian.Uint16(b[i+5 : i+7]))
			fh := int(binary.LittleEndian.Uint16(b[i+7 : i+9]))
			if fw <= 0 || fh <= 0 || int64(fw)*int64(fh) > maxPixels {
				return nil, 0, 0, errTooLarge
			}
			frames++
			if frames > 500 {
				return nil, 0, 0, errors.New("GIF 帧数过多")
			}
			totalPixels += int64(fw) * int64(fh)
			if totalPixels > maxPixels*12 {
				return nil, 0, 0, errors.New("GIF 动画总像素超过限制")
			}
			start := i
			i += 10
			p := b[start+9]
			if p&0x80 != 0 {
				n := 3 * (1 << ((p & 0x07) + 1))
				if i+n > len(b) {
					return nil, 0, 0, errCorrupt
				}
				i += n
			}
			if i >= len(b) {
				return nil, 0, 0, errCorrupt
			}
			i++ // LZW minimum code size
			end, ok := skipSubBlocks(b, i)
			if !ok {
				return nil, 0, 0, errCorrupt
			}
			out = append(out, b[start:end]...)
			i = end
		default:
			return nil, 0, 0, errCorrupt
		}
	}
}

// ---------------- WebP ----------------

func sanitizeWebP(b []byte, maxPixels int64, tmpDir string, ctx context.Context) ([]byte, int, int, error) {
	if len(b) < 16 || !bytes.Equal(b[:4], []byte("RIFF")) || !bytes.Equal(b[8:12], []byte("WEBP")) {
		return nil, 0, 0, errCorrupt
	}
	riffSize := int(binary.LittleEndian.Uint32(b[4:8]))
	end := 8 + riffSize
	if end > len(b) || end < 16 {
		return nil, 0, 0, errCorrupt
	}
	i := 12
	var outChunks [][]byte
	w, h := 0, 0
	hasAnim := false
	hasImage := false
	frames := 0
	var totalFramePixels int64
	for i < end {
		if i+8 > end {
			return nil, 0, 0, errCorrupt
		}
		fourcc := string(b[i : i+4])
		sz := int(binary.LittleEndian.Uint32(b[i+4 : i+8]))
		if sz < 0 || i+8+sz > end {
			return nil, 0, 0, errCorrupt
		}
		dataStart := i + 8
		dataEnd := dataStart + sz
		next := dataEnd
		if sz%2 == 1 {
			next++
		}
		if next > end {
			return nil, 0, 0, errCorrupt
		}
		raw := b[i:dataEnd]
		switch fourcc {
		case "VP8X":
			if sz < 10 {
				return nil, 0, 0, errCorrupt
			}
			cp := append([]byte(nil), raw...)
			// Clear EXIF (0x08) and XMP (0x04) flags.
			cp[8] = cp[8] &^ (0x08 | 0x04)
			outChunks = append(outChunks, cp)
			w = 1 + int(cp[12]) | int(cp[13])<<8 | int(cp[14])<<16
			h = 1 + int(cp[15]) | int(cp[16])<<8 | int(cp[17])<<16
		case "VP8 ":
			if sz < 10 {
				return nil, 0, 0, errCorrupt
			}
			d := raw[8:]
			if len(d) < 10 || !(d[3] == 0x9d && d[4] == 0x01 && d[5] == 0x2a) {
				return nil, 0, 0, errCorrupt
			}
			fw := int(binary.LittleEndian.Uint16(d[6:8]) & 0x3fff)
			fh := int(binary.LittleEndian.Uint16(d[8:10]) & 0x3fff)
			if w == 0 || h == 0 {
				w, h = fw, fh
			}
			hasImage = true
			outChunks = append(outChunks, append([]byte(nil), raw...))
		case "VP8L":
			if sz < 5 || raw[8] != 0x2f {
				return nil, 0, 0, errCorrupt
			}
			bits := binary.LittleEndian.Uint32(raw[9:13])
			fw := int(bits&0x3fff) + 1
			fh := int((bits>>14)&0x3fff) + 1
			if w == 0 || h == 0 {
				w, h = fw, fh
			}
			hasImage = true
			outChunks = append(outChunks, append([]byte(nil), raw...))
		case "ALPH", "ICCP":
			outChunks = append(outChunks, append([]byte(nil), raw...))
		case "ANIM":
			hasAnim = true
			outChunks = append(outChunks, append([]byte(nil), raw...))
		case "ANMF":
			if sz < 16 {
				return nil, 0, 0, errCorrupt
			}
			fw := 1 + (int(raw[14]) | int(raw[15])<<8 | int(raw[16])<<16)
			fh := 1 + (int(raw[17]) | int(raw[18])<<8 | int(raw[19])<<16)
			if fw <= 0 || fh <= 0 {
				return nil, 0, 0, errCorrupt
			}
			frames++
			totalFramePixels += int64(fw) * int64(fh)
			if frames > 500 || totalFramePixels > maxPixels*12 {
				return nil, 0, 0, errors.New("WebP 动画帧数或总像素超过限制")
			}
			hasAnim = true
			hasImage = true
			outChunks = append(outChunks, append([]byte(nil), raw...))
		case "EXIF", "XMP ":
			// Drop privacy metadata.
		default:
			// Unknown chunks are dropped rather than risk leaking metadata.
		}
		i = next
	}
	if w <= 0 || h <= 0 || !hasImage {
		return nil, 0, 0, errCorrupt
	}
	if int64(w)*int64(h) > maxPixels {
		return nil, 0, 0, errTooLarge
	}
	total := 4
	for _, c := range outChunks {
		// raw includes 8-byte chunk header; payload length = len(c)-8
		pl := len(c) - 8
		total += 8 + pl + pl%2
	}
	out := make([]byte, 0, 8+total)
	out = append(out, []byte("RIFF")...)
	var szbuf [4]byte
	binary.LittleEndian.PutUint32(szbuf[:], uint32(total))
	out = append(out, szbuf[:]...)
	out = append(out, []byte("WEBP")...)
	for _, c := range outChunks {
		out = append(out, c...)
		if (len(c)-8)%2 == 1 {
			out = append(out, 0)
		}
	}
	if !hasAnim {
		cfg, err := webp.DecodeConfig(bytes.NewReader(out))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return nil, 0, 0, errCorrupt
		}
		if _, err := webp.Decode(bytes.NewReader(out)); err != nil {
			return nil, 0, 0, errCorrupt
		}
	} else {
		// Validate animated WebP with libvips when available (first frame decode).
		if err := validateAnimatedWebP(out, tmpDir, ctx); err != nil {
			if strings.Contains(err.Error(), "libvips") {
				return nil, 0, 0, err
			}
			return nil, 0, 0, errCorrupt
		}
	}
	return out, w, h, nil
}

// ---------------- HEIC / AVIF via libvips ----------------

func convertWithVips(data []byte, tmpDir string, maxPixels int64, ctx context.Context) ([]byte, error) {
	dir, err := os.MkdirTemp(tmpDir, "vips-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(in, data, 0600); err != nil {
		return nil, err
	}
	runCtx, cancel := subprocessContext(ctx, 45*time.Second)
	defer cancel()
	// Check declared dimensions before decoding so a small HEIC/AVIF header
	// cannot trigger an expensive full decode (decompression bomb protection).
	hdrOut, err := exec.CommandContext(runCtx, "vipsheader", "-f", "width", in).Output()
	if err != nil {
		return nil, errors.New("当前环境无法解码该 HEIC/AVIF 图片（缺少图片处理组件）")
	}
	w, errW := strconv.Atoi(strings.TrimSpace(string(hdrOut)))
	hdrOut, err = exec.CommandContext(runCtx, "vipsheader", "-f", "height", in).Output()
	if err != nil {
		return nil, errors.New("当前环境无法解码该 HEIC/AVIF 图片（缺少图片处理组件）")
	}
	h, errH := strconv.Atoi(strings.TrimSpace(string(hdrOut)))
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return nil, errCorrupt
	}
	if int64(w)*int64(h) > maxPixels {
		return nil, errTooLarge
	}
	// Detect bands (alpha) before conversion.
	bandsOut, err := exec.CommandContext(runCtx, "vipsheader", "-f", "bands", in).Output()
	if err != nil {
		return nil, errors.New("当前环境无法解码该 HEIC/AVIF 图片（缺少图片处理组件）")
	}
	bands := strings.TrimSpace(string(bandsOut))
	outExt := ".jpg"
	outSpec := filepath.Join(dir, "out.jpg") + "[Q=92,strip]"
	if bands == "4" || bands == "2" {
		outExt = ".png"
		outSpec = filepath.Join(dir, "out.png") + "[strip]"
	}
	_ = outExt
	cmd := exec.CommandContext(runCtx, "vips", "copy", in, outSpec)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = out
		return nil, errors.New("HEIC/AVIF 转换失败，请确认图片未损坏且格式受支持")
	}
	outPath := filepath.Join(dir, "out"+outExt)
	b, err := os.ReadFile(outPath)
	if err != nil || len(b) == 0 {
		return nil, errors.New("HEIC/AVIF 转换输出为空")
	}
	return b, nil
}

func validateAnimatedWebP(data []byte, tmpDir string, ctx context.Context) error {
	dir, err := os.MkdirTemp(tmpDir, "wv-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in.webp")
	if err := os.WriteFile(in, data, 0600); err != nil {
		return err
	}
	runCtx, cancel := subprocessContext(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "vips", "thumbnail", in, filepath.Join(dir, "t.jpg"), "64")
	if out, err := cmd.CombinedOutput(); err != nil {
		var ee *exec.Error
		if errors.As(err, &ee) {
			return errors.New("当前环境缺少 libvips，无法验证动态 WebP")
		}
		_ = out
		return errors.New("animated webp validation failed")
	}
	return nil
}

// ---------------- Compression / resizing ----------------

func resizeStatic(data []byte, format string, maxWidth int, tmpDir string, ctx context.Context) ([]byte, int, int, bool) {
	var img image.Image
	var err error
	switch format {
	case "jpeg":
		img, err = jpeg.Decode(bytes.NewReader(data))
	case "png":
		img, err = png.Decode(bytes.NewReader(data))
	case "webp":
		img, err = webp.Decode(bytes.NewReader(data))
	default:
		return nil, 0, 0, false
	}
	if err != nil || img == nil {
		return nil, 0, 0, false
	}
	b := img.Bounds()
	if b.Dx() <= maxWidth {
		return data, b.Dx(), b.Dy(), false
	}
	nh := int(math.Round(float64(b.Dy()) * float64(maxWidth) / float64(b.Dx())))
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, maxWidth, nh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	switch format {
	case "jpeg":
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 92}); err != nil {
			return nil, 0, 0, false
		}
		return buf.Bytes(), maxWidth, nh, true
	case "png":
		var buf bytes.Buffer
		if err := png.Encode(&buf, dst); err != nil {
			return nil, 0, 0, false
		}
		return buf.Bytes(), maxWidth, nh, true
	case "webp":
		var buf bytes.Buffer
		if err := png.Encode(&buf, dst); err != nil {
			return nil, 0, 0, false
		}
		if w, ok := encodeWebP(buf.Bytes(), "png", 88, tmpDir, ctx); ok {
			return w, maxWidth, nh, true
		}
	}
	return nil, 0, 0, false
}

func compressImage(data []byte, format string, quality int, tmpDir string, ctx context.Context) ([]byte, bool) {
	switch format {
	case "jpeg":
		img, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, false
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, false
		}
		return buf.Bytes(), true
	case "png":
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, false
		}
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, false
		}
		return buf.Bytes(), true
	case "webp":
		return encodeWebP(data, "webp", quality, tmpDir, ctx)
	}
	return nil, false
}

func encodeWebP(data []byte, format string, quality int, tmpDir string, ctx context.Context) ([]byte, bool) {
	dir, err := os.MkdirTemp(tmpDir, "cwebp-")
	if err != nil {
		return nil, false
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in."+extForKind(format))
	outp := filepath.Join(dir, "out.webp")
	if err := os.WriteFile(in, data, 0600); err != nil {
		return nil, false
	}
	runCtx, cancel := subprocessContext(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "cwebp", "-quiet", "-q", fmt.Sprintf("%d", quality), "-metadata", "none", in, "-o", outp)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = out
		return nil, false
	}
	b, err := os.ReadFile(outp)
	if err != nil || len(b) == 0 {
		return nil, false
	}
	return b, true
}

// ---------------- Thumbnails ----------------

func makeThumb(data []byte, format string, tmpDir string, ctx context.Context) ([]byte, string, error) {
	var img image.Image
	var err error
	switch format {
	case "jpeg":
		img, err = jpeg.Decode(bytes.NewReader(data))
	case "png":
		img, err = png.Decode(bytes.NewReader(data))
	case "gif":
		img, err = gif.Decode(bytes.NewReader(data))
	case "webp":
		img, err = webp.Decode(bytes.NewReader(data))
		if err != nil {
			// Animated WebP is not supported by x/image/webp; use libvips first frame.
			return makeThumbWithVips(data, tmpDir, ctx)
		}
	default:
		return nil, "", errors.New("unsupported thumbnail format")
	}
	if err != nil || img == nil {
		return nil, "", errors.New("thumbnail decode failed")
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	const maxSide = 480
	dw, dh := sw, sh
	if sw > maxSide || sh > maxSide {
		scale := math.Min(float64(maxSide)/float64(sw), float64(maxSide)/float64(sh))
		dw = int(math.Round(float64(sw) * scale))
		dh = int(math.Round(float64(sh) * scale))
		if dw < 1 {
			dw = 1
		}
		if dh < 1 {
			dh = 1
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	opaque := true
	for y := 0; y < dh && opaque; y++ {
		for x := 0; x < dw; x++ {
			if dst.RGBAAt(x, y).A < 255 {
				opaque = false
				break
			}
		}
	}
	var buf bytes.Buffer
	if opaque {
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "jpg", nil
	}
	// Flatten transparent pixels onto white for JPEG? No: keep alpha with PNG.
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, dst); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "png", nil
}

func makeThumbWithVips(data []byte, tmpDir string, ctx context.Context) ([]byte, string, error) {
	dir, err := os.MkdirTemp(tmpDir, "thumb-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in.webp")
	if err := os.WriteFile(in, data, 0600); err != nil {
		return nil, "", err
	}
	outp := filepath.Join(dir, "thumb.png")
	runCtx, cancel := subprocessContext(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "vips", "thumbnail", in, outp, "480")
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = out
		return nil, "", errors.New("thumbnail failed")
	}
	b, err := os.ReadFile(outp)
	if err != nil || len(b) == 0 {
		return nil, "", errors.New("thumbnail failed")
	}
	return b, "png", nil
}
