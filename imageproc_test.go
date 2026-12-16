package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/image/webp"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("tests", "fixtures", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func testOpts(t *testing.T, mode string) ProcessOptions {
	t.Helper()
	tmp := t.TempDir()
	return ProcessOptions{
		MaxPixels:   24_000_000,
		Allowed:     map[string]bool{"jpg": true, "jpeg": true, "png": true, "gif": true, "webp": true, "heic": true, "heif": true, "avif": true},
		HEICConvert: true,
		Mode:        mode,
		TmpDir:      tmp,
		Quality:     85,
	}
}

func TestStripJPEGMetadataAndGPS(t *testing.T) {
	in := fixture(t, "privacy.jpg")
	for _, needle := range []string{"SecretPhoneMaker", "SecretModelX", "SecretLens", "SN-SECRET", "Alice Private", "Private Copyright", "Secret description", "SecretXMPAuthor", "SecretIPTC", "SecretAuthor", "SecretComment", "39,54.1512N", "2024:05:06"} {
		if !bytes.Contains(in, []byte(needle)) {
			t.Fatalf("fixture missing expected metadata %q", needle)
		}
	}
	out, err := ProcessImage(in, testOpts(t, "upload"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Format != "jpeg" || out.Width != 320 || out.Height != 200 {
		t.Fatalf("unexpected result %+v", out)
	}
	// "GPS" can occur by chance in entropy-coded data, so metadata strings are
	// checked against marker payloads only (see checkJPEGPayloads).
	for _, needle := range []string{"Exif", "Secret", "xmpmeta", "Photoshop", "8BIM", "2024:05:06", "Alice"} {
		if bytes.Contains(out.Data, []byte(needle)) {
			t.Fatalf("output still contains metadata %q", needle)
		}
	}
	if err := checkJPEGPayloads(out.Data); err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out.Data))
	if err != nil || img.Bounds().Dx() != 320 || img.Bounds().Dy() != 200 {
		t.Fatalf("output not a valid 320x200 JPEG: %v", err)
	}
	// Verify only safe APP markers remain (APP0 JFIF, APP2 ICC, APP14 Adobe).
	if err := checkJPEGMarkers(out.Data); err != nil {
		t.Fatal(err)
	}
	// Pixel content should be unchanged by lossless stripping (spot check).
	orig, _ := jpeg.Decode(bytes.NewReader(fixture(t, "privacy_base.jpg")))
	if orig.At(30, 30) != img.At(30, 30) {
		// Allow tiny rounding difference if any; compare channel distance.
		r1, g1, b1, _ := orig.At(30, 30).RGBA()
		r2, g2, b2, _ := img.At(30, 30).RGBA()
		diff := absDiff(int(r1>>8), int(r2>>8)) + absDiff(int(g1>>8), int(g2>>8)) + absDiff(int(b1>>8), int(b2>>8))
		if diff > 12 {
			t.Fatalf("pixel changed too much after lossless strip: %d", diff)
		}
	}
}

func absDiff(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}

// checkJPEGPayloads walks JPEG marker segments and scans only their payloads
// (never entropy-coded scan data) for metadata strings.
func checkJPEGPayloads(b []byte) error {
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xD8 {
		return errors.New("not a JPEG")
	}
	i := 2
	for i < len(b) {
		if b[i] != 0xFF {
			return errors.New("bad marker")
		}
		for i < len(b) && b[i] == 0xFF {
			i++
		}
		if i >= len(b) {
			return errors.New("truncated")
		}
		m := b[i]
		i++
		if m == 0xD9 {
			return nil
		}
		if i+2 > len(b) {
			return errors.New("truncated length")
		}
		l := int(binary.BigEndian.Uint16(b[i : i+2]))
		if l < 2 || i+l > len(b) {
			return errors.New("segment overruns")
		}
		payload := b[i+2 : i+l]
		// APP0 (JFIF) and APP2 (ICC) carry binary/branding data, not EXIF/XMP.
		if m != 0xE0 && m != 0xE2 {
			for _, needle := range []string{"GPS", "Secret", "Exif", "XMP", "xmpmeta", "IPTC", "Photoshop", "8BIM", "2024:05:06", "Alice"} {
				if bytes.Contains(payload, []byte(needle)) {
					return errors.New("metadata payload remains: " + needle)
				}
			}
		}
		i += l
		if m == 0xDA {
			// Skip entropy-coded data: 0xFF00 stuffing and RST markers are data.
			for i < len(b) {
				if b[i] != 0xFF {
					i++
					continue
				}
				if i+1 >= len(b) {
					return errors.New("truncated scan")
				}
				n := b[i+1]
				if n == 0x00 || (n >= 0xD0 && n <= 0xD7) {
					i += 2
					continue
				}
				break
			}
		}
	}
	return errors.New("no EOI")
}

func checkJPEGMarkers(b []byte) error {
	i := 2
	for i < len(b) {
		if b[i] != 0xFF {
			return errors.New("bad marker")
		}
		for i < len(b) && b[i] == 0xFF {
			i++
		}
		if i >= len(b) {
			return errors.New("truncated")
		}
		m := b[i]
		i++
		if m == 0xD9 {
			return nil
		}
		if i+2 > len(b) {
			return errors.New("truncated length")
		}
		l := int(binary.BigEndian.Uint16(b[i : i+2]))
		payload := b[i+2 : i+l]
		if m == 0xE1 || m == 0xED || m == 0xFE {
			return errors.New("metadata marker remains")
		}
		if m == 0xE0 && !bytes.HasPrefix(payload, []byte("JFIF\x00")) {
			return errors.New("unexpected APP0")
		}
		if m == 0xE2 && !bytes.HasPrefix(payload, []byte("ICC_PROFILE\x00")) {
			return errors.New("unexpected APP2")
		}
		i += l
		if m == 0xDA {
			// Skip entropy data until next marker.
			for i < len(b) {
				if b[i] != 0xFF {
					i++
					continue
				}
				if i+1 >= len(b) {
					return errors.New("truncated scan")
				}
				n := b[i+1]
				if n == 0x00 || (n >= 0xD0 && n <= 0xD7) {
					i += 2
					continue
				}
				break
			}
		}
	}
	return errors.New("no EOI")
}

func TestJPEGOrientation6(t *testing.T) {
	in := fixture(t, "orientation6.jpg")
	out, err := ProcessImage(in, testOpts(t, "upload"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Width != 80 || out.Height != 120 {
		t.Fatalf("expected rotated dimensions 80x120, got %dx%d", out.Width, out.Height)
	}
	if bytes.Contains(out.Data, []byte("Exif")) {
		t.Fatal("EXIF still present after orientation fix")
	}
	img, err := jpeg.Decode(bytes.NewReader(out.Data))
	if err != nil {
		t.Fatal(err)
	}
	// Original: left half red, right half blue. After 90° CW rotation: top half red, bottom half blue.
	r, g, b, _ := img.At(40, 20).RGBA()
	if !(r>>8 > 150 && g>>8 < 120 && b>>8 < 120) {
		t.Fatalf("top pixel should be red, got %d,%d,%d", r>>8, g>>8, b>>8)
	}
	r, g, b, _ = img.At(40, 100).RGBA()
	if !(b>>8 > 150 && r>>8 < 120 && g>>8 < 150) {
		t.Fatalf("bottom pixel should be blue, got %d,%d,%d", r>>8, g>>8, b>>8)
	}
}

func TestPNGMetadataAndAlpha(t *testing.T) {
	in := fixture(t, "alpha.png")
	if !bytes.Contains(in, []byte("SecretPNGText")) {
		t.Fatal("fixture missing text metadata")
	}
	out, err := ProcessImage(in, testOpts(t, "upload"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Format != "png" || out.Width != 64 || out.Height != 64 {
		t.Fatalf("unexpected result %+v", out)
	}
	for _, needle := range []string{"SecretPNGText", "SecretITXt", "SecretPrivateChunk", "tEXt", "iTXt", "eXIf", "tIME", "prVt"} {
		if bytes.Contains(out.Data, []byte(needle)) {
			t.Fatalf("PNG output still contains %q", needle)
		}
	}
	img, err := png.Decode(bytes.NewReader(out.Data))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
		t.Fatalf("transparent corner lost alpha: %d", a)
	}
	if r, g, b, a := img.At(12, 12).RGBA(); a>>8 != 255 || g>>8 < 150 || b>>8 < 140 || r>>8 > 120 {
		t.Fatalf("opaque teal pixel changed: %d,%d,%d,%d", r>>8, g>>8, b>>8, a>>8)
	}
	// Center hole should stay transparent.
	if _, _, _, a := img.At(31, 31).RGBA(); a != 0 {
		t.Fatalf("center should be transparent, alpha=%d", a)
	}
}

func TestGIFAnimationPreserved(t *testing.T) {
	in := fixture(t, "anim.gif")
	if !bytes.Contains(in, []byte("SecretGIFComment")) || !bytes.Contains(in, []byte("SecretGIFXMP")) {
		t.Fatal("fixture missing GIF metadata")
	}
	out, err := ProcessImage(in, testOpts(t, "upload"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Format != "gif" || out.Width != 40 || out.Height != 40 {
		t.Fatalf("unexpected result %+v", out)
	}
	for _, needle := range []string{"SecretGIFComment", "SecretGIFXMP", "XMP DataXMP"} {
		if bytes.Contains(out.Data, []byte(needle)) {
			t.Fatalf("GIF still contains %q", needle)
		}
	}
	g, err := gif.DecodeAll(bytes.NewReader(out.Data))
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Image) != 3 {
		t.Fatalf("expected 3 frames, got %d", len(g.Image))
	}
	wantDelays := []int{10, 20, 30}
	for i, d := range wantDelays {
		if g.Delay[i] != d {
			t.Fatalf("frame %d delay = %d, want %d", i, g.Delay[i], d)
		}
	}
	if g.LoopCount != 0 {
		t.Fatalf("loop count = %d, want 0", g.LoopCount)
	}
}

func TestWebPStaticAlphaAndMetadata(t *testing.T) {
	in := fixture(t, "alpha.webp")
	if !bytes.Contains(in, []byte("SecretWebPEXIF")) || !bytes.Contains(in, []byte("SecretWebPXMP")) {
		t.Fatal("fixture missing WebP metadata")
	}
	out, err := ProcessImage(in, testOpts(t, "upload"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Format != "webp" || out.Width != 64 || out.Height != 64 {
		t.Fatalf("unexpected result %+v", out)
	}
	for _, needle := range []string{"SecretWebPEXIF", "SecretWebPXMP", "EXIF", "XMP "} {
		if bytes.Contains(out.Data, []byte(needle)) {
			t.Fatalf("WebP still contains %q", needle)
		}
	}
	img, err := webp.Decode(bytes.NewReader(out.Data))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
		t.Fatalf("WebP transparent corner alpha=%d", a)
	}
	if r, g, b, a := img.At(12, 12).RGBA(); a>>8 != 255 || g>>8 < 140 || b>>8 < 140 || r>>8 > 140 {
		t.Fatalf("WebP opaque pixel changed: %d,%d,%d,%d", r>>8, g>>8, b>>8, a>>8)
	}
}

func TestWebPAnimationPreserved(t *testing.T) {
	in := fixture(t, "anim.webp")
	if !bytes.Contains(in, []byte("SecretWebPEXIF")) {
		t.Fatal("fixture missing WebP metadata")
	}
	out, err := ProcessImage(in, testOpts(t, "upload"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Format != "webp" || out.Width != 40 || out.Height != 40 {
		t.Fatalf("unexpected result %+v", out)
	}
	for _, needle := range []string{"SecretWebPEXIF", "SecretWebPXMP"} {
		if bytes.Contains(out.Data, []byte(needle)) {
			t.Fatalf("animated WebP still contains %q", needle)
		}
	}
	chunks := webpChunks(t, out.Data)
	if chunks["ANMF"] != 3 {
		t.Fatalf("expected 3 ANMF frames, got %d", chunks["ANMF"])
	}
	if chunks["ANIM"] != 1 {
		t.Fatalf("expected ANIM chunk, got %d", chunks["ANIM"])
	}
	if chunks["EXIF"] != 0 || chunks["XMP "] != 0 {
		t.Fatalf("metadata chunks remain: %v", chunks)
	}
	// Verify frame durations preserved.
	var delays []int
	for _, c := range webpChunkList(t, out.Data) {
		if c.typ == "ANMF" {
			d := int(c.data[12]) | int(c.data[13])<<8 | int(c.data[14])<<16
			delays = append(delays, d)
		}
	}
	want := []int{100, 200, 300}
	for i := range want {
		if i >= len(delays) || delays[i] != want[i] {
			t.Fatalf("delays = %v, want %v", delays, want)
		}
	}
	// Must be decodable by libvips (first frame).
	if err := validateAnimatedWebP(out.Data, t.TempDir(), context.Background()); err != nil {
		t.Fatalf("animated webp not decodable: %v", err)
	}
}

type webpChunk struct {
	typ  string
	data []byte
}

func webpChunkList(t *testing.T, b []byte) []webpChunk {
	t.Helper()
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		t.Fatal("not webp")
	}
	end := 8 + int(binary.LittleEndian.Uint32(b[4:8]))
	var out []webpChunk
	for i := 12; i+8 <= end; {
		typ := string(b[i : i+4])
		sz := int(binary.LittleEndian.Uint32(b[i+4 : i+8]))
		out = append(out, webpChunk{typ: typ, data: b[i+8 : i+8+sz]})
		i += 8 + sz + sz%2
	}
	return out
}

func webpChunks(t *testing.T, b []byte) map[string]int {
	m := map[string]int{}
	for _, c := range webpChunkList(t, b) {
		m[c.typ]++
	}
	return m
}

func TestHEICAndAVIFConversion(t *testing.T) {
	if _, err := os.Stat("tests/fixtures/sample.heic"); err == nil {
		in := fixture(t, "sample.heic")
		out, err := ProcessImage(in, testOpts(t, "upload"))
		if err != nil {
			t.Fatalf("HEIC conversion failed: %v", err)
		}
		if out.Format != "jpeg" || out.Width <= 0 || out.Height <= 0 {
			t.Fatalf("unexpected HEIC output %+v", out)
		}
		if bytes.Contains(out.Data, []byte("Exif")) || bytes.Contains(out.Data, []byte("heic")) {
			t.Fatal("HEIC output contains metadata")
		}
		if _, err := jpeg.Decode(bytes.NewReader(out.Data)); err != nil {
			t.Fatalf("HEIC output not valid jpeg: %v", err)
		}
	}
	if _, err := os.Stat("tests/fixtures/sample.avif"); err == nil {
		in := fixture(t, "sample.avif")
		out, err := ProcessImage(in, testOpts(t, "upload"))
		if err != nil {
			t.Fatalf("AVIF conversion failed: %v", err)
		}
		if out.Format != "jpeg" || out.Width != 320 || out.Height != 200 {
			t.Fatalf("unexpected AVIF output %+v", out)
		}
		if _, err := jpeg.Decode(bytes.NewReader(out.Data)); err != nil {
			t.Fatalf("AVIF output not valid jpeg: %v", err)
		}
	}
}

func TestRejectSVGAndFakeAndTooLarge(t *testing.T) {
	opts := testOpts(t, "upload")
	if _, err := ProcessImage([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), opts); err == nil {
		t.Fatal("SVG must be rejected")
	}
	if _, err := ProcessImage([]byte("hello not an image"), opts); err == nil {
		t.Fatal("fake image must be rejected")
	}
	opts.MaxPixels = 1000
	if _, err := ProcessImage(fixture(t, "privacy.jpg"), opts); !errors.Is(err, errTooLarge) {
		t.Fatalf("expected errTooLarge, got %v", err)
	}
}

func TestAutoWebPAndCompression(t *testing.T) {
	opts := testOpts(t, "upload")
	opts.AutoWebP = true
	out, err := ProcessImage(fixture(t, "privacy.jpg"), opts)
	if err != nil {
		t.Fatal(err)
	}
	if out.Format != "webp" {
		t.Fatalf("expected webp conversion for smaller output, got %s (%d bytes)", out.Format, len(out.Data))
	}
	if bytes.Contains(out.Data, []byte("Secret")) {
		t.Fatal("converted webp leaks metadata")
	}
	if _, err := webp.Decode(bytes.NewReader(out.Data)); err != nil {
		t.Fatalf("converted webp invalid: %v", err)
	}
	opts2 := testOpts(t, "upload")
	opts2.AutoCompress = true
	opts2.Quality = 60
	out2, err := ProcessImage(fixture(t, "privacy.jpg"), opts2)
	if err != nil {
		t.Fatal(err)
	}
	if out2.Format != "jpeg" || len(out2.Data) >= len(fixture(t, "privacy_base.jpg")) {
		t.Fatalf("compression did not reduce jpeg size: %d", len(out2.Data))
	}
	if bytes.Contains(out2.Data, []byte("Secret")) {
		t.Fatal("compressed jpeg leaks metadata")
	}
}

func TestThumbnailAllFormats(t *testing.T) {
	tmp := t.TempDir()
	for _, tc := range []struct{ file, format string }{
		{"privacy.jpg", "jpeg"}, {"alpha.png", "png"}, {"anim.gif", "gif"}, {"alpha.webp", "webp"}, {"anim.webp", "webp"},
	} {
		b, ext, err := makeThumb(fixture(t, tc.file), tc.format, tmp, context.Background())
		if err != nil {
			t.Fatalf("thumb %s: %v", tc.file, err)
		}
		if len(b) == 0 || (ext != "jpg" && ext != "png") {
			t.Fatalf("thumb %s invalid ext=%s", tc.file, ext)
		}
		var cfg image.Config
		if ext == "jpg" {
			cfg, _, err = image.DecodeConfig(bytes.NewReader(b))
			_ = jpeg.Decode
		} else {
			cfg, _, err = image.DecodeConfig(bytes.NewReader(b))
		}
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			t.Fatalf("thumb %s decode failed: %v", tc.file, err)
		}
	}
}

func pngChunk(typ string, data []byte) []byte {
	var buf bytes.Buffer
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(data)))
	buf.Write(n[:])
	buf.WriteString(typ)
	buf.Write(data)
	crc := crc32.ChecksumIEEE(append([]byte(typ), data...))
	binary.BigEndian.PutUint32(n[:], crc)
	buf.Write(n[:])
	return buf.Bytes()
}

func webpRIFFChunk(fourcc string, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString(fourcc)
	var n [4]byte
	binary.LittleEndian.PutUint32(n[:], uint32(len(payload)))
	buf.Write(n[:])
	buf.Write(payload)
	if len(payload)%2 == 1 {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func TestDecompressionBombRejected(t *testing.T) {
	opts := testOpts(t, "upload")
	// PNG: valid IHDR declaring 100000x100000 pixels, no pixel data needed.
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], 100000)
	binary.BigEndian.PutUint32(ihdr[4:8], 100000)
	ihdr[8], ihdr[9] = 8, 2
	pngBomb := append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, pngChunk("IHDR", ihdr)...)
	pngBomb = append(pngBomb, pngChunk("IDAT", []byte{0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01})...)
	pngBomb = append(pngBomb, pngChunk("IEND", nil)...)
	if _, err := ProcessImage(pngBomb, opts); !errors.Is(err, errTooLarge) {
		t.Fatalf("PNG bomb: expected errTooLarge, got %v", err)
	}
	// GIF: header declares 60000x60000 pixels.
	gifBomb := []byte("GIF89a")
	var dims [4]byte
	binary.LittleEndian.PutUint16(dims[0:2], 60000)
	binary.LittleEndian.PutUint16(dims[2:4], 60000)
	gifBomb = append(gifBomb, dims[:]...)
	gifBomb = append(gifBomb, 0, 0, 0, 0x3B)
	if _, err := ProcessImage(gifBomb, opts); !errors.Is(err, errTooLarge) {
		t.Fatalf("GIF bomb: expected errTooLarge, got %v", err)
	}
	// Animated WebP with more than 500 frames.
	vp8x := make([]byte, 10)
	vp8x[4], vp8x[5], vp8x[6] = 9, 0, 0 // canvas width-1
	vp8x[7], vp8x[8], vp8x[9] = 9, 0, 0
	body := webpRIFFChunk("VP8X", vp8x)
	anim := make([]byte, 6)
	binary.LittleEndian.PutUint32(anim[0:4], 0)
	body = append(body, webpRIFFChunk("ANIM", anim)...)
	anmf := make([]byte, 16)
	anmf[6], anmf[7], anmf[8] = 9, 0, 0 // frame width-1
	anmf[9], anmf[10], anmf[11] = 9, 0, 0
	for i := 0; i < 501; i++ {
		body = append(body, webpRIFFChunk("ANMF", anmf)...)
	}
	webpBomb := []byte("RIFF")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(4+len(body)))
	webpBomb = append(webpBomb, sz[:]...)
	webpBomb = append(webpBomb, []byte("WEBP")...)
	webpBomb = append(webpBomb, body...)
	if _, err := ProcessImage(webpBomb, opts); err == nil || !strings.Contains(err.Error(), "帧数") {
		t.Fatalf("WebP frame bomb: expected frame limit error, got %v", err)
	}
	// Malformed payloads never panic.
	for _, junk := range [][]byte{{}, []byte("GIF89a"), []byte("RIFF"), []byte{0xFF, 0xD8, 0xFF}} {
		if _, err := ProcessImage(junk, opts); err == nil {
			t.Fatalf("junk %q should be rejected", junk)
		}
	}
}

func TestAnimatedWebPMissingLibvips(t *testing.T) {
	t.Setenv("PATH", "/nonexistent")
	opts := testOpts(t, "upload")
	_, err := ProcessImage(fixture(t, "anim.webp"), opts)
	if err == nil || !strings.Contains(err.Error(), "libvips") {
		t.Fatalf("expected missing libvips error, got %v", err)
	}
}
