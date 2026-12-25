package app

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"igrec.net/igrec/internal/store"
)

func TestSaveUploadedImageRejectsUnsupportedType(t *testing.T) {
	a := &App{cfg: Config{UploadDir: t.TempDir()}}
	data := []byte("GIF89a")
	_, err := a.saveUploadedImage(bytes.NewReader(data), &multipart.FileHeader{Size: int64(len(data))})
	if err == nil || !strings.Contains(err.Error(), "only JPEG and PNG") {
		t.Fatalf("expected JPEG/PNG validation error, got %v", err)
	}
}

func TestSaveUploadedImageStoresJpeg(t *testing.T) {
	a := &App{cfg: Config{UploadDir: t.TempDir()}}
	src := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			src.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, src); err != nil {
		t.Fatal(err)
	}
	url, err := a.saveUploadedImage(bytes.NewReader(raw.Bytes()), &multipart.FileHeader{Size: int64(raw.Len())})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url, "/uploads/") || !strings.HasSuffix(url, ".jpg") {
		t.Fatalf("unexpected image URL %q", url)
	}
	path := filepath.Join(a.cfg.UploadDir, strings.TrimPrefix(url, "/uploads/"))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected stored image at %s: %v", path, err)
	}
}

// pngClaiming returns a tiny PNG whose header promises the given size.
func pngClaiming(width, height uint32) []byte {
	raw := []byte("\x89PNG\r\n\x1a\n")
	chunk := func(kind string, data []byte) {
		raw = binary.BigEndian.AppendUint32(raw, uint32(len(data)))
		body := append([]byte(kind), data...)
		raw = append(raw, body...)
		raw = binary.BigEndian.AppendUint32(raw, crc32.ChecksumIEEE(body))
	}
	header := binary.BigEndian.AppendUint32(nil, width)
	header = binary.BigEndian.AppendUint32(header, height)
	chunk("IHDR", append(header, 8, 6, 0, 0, 0))
	chunk("IDAT", []byte{0x78, 0x9c, 0, 0, 0, 0xff, 0xff})
	chunk("IEND", nil)
	return raw
}

func TestUploadRefusesHugeImagesWithoutDecoding(t *testing.T) {
	a := &App{cfg: Config{UploadDir: t.TempDir()}}
	for _, size := range [][2]uint32{{16000, 16000}, {1 << 30, 1 << 30}, {40, 1_100_000}} {
		raw := pngClaiming(size[0], size[1])
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := a.storeImageBytes(raw)
		runtime.ReadMemStats(&after)
		if err == nil {
			t.Errorf("%v: accepted", size)
		}
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
			t.Errorf("%v: %d bytes allocated for a %d-byte file", size, allocated, len(raw))
		}
	}
}

func TestUploadTurnsAndShrinksPhonePhotos(t *testing.T) {
	a := &App{cfg: Config{UploadDir: t.TempDir()}}
	src := image.NewRGBA(image.Rect(0, 0, 3000, 2000))
	draw.Draw(src, src.Bounds(), image.NewUniform(color.RGBA{B: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(src, image.Rect(0, 0, 1500, 2000), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, src, nil); err != nil {
		t.Fatal(err)
	}
	exif := []byte("Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	raw := append([]byte{0xff, 0xd8, 0xff, 0xe1}, binary.BigEndian.AppendUint16(nil, uint16(len(exif)+2))...)
	raw = append(append(raw, exif...), encoded.Bytes()[2:]...)

	url, err := a.storeImageBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(a.cfg.UploadDir, filepath.Base(url)))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	stored, err := jpeg.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored.Bounds().Size(); got != image.Pt(960, 1440) {
		t.Fatalf("stored size %v, want 960x1440", got)
	}
	top, _, _, _ := stored.At(480, 100).RGBA()
	bottom, _, _, _ := stored.At(480, 1340).RGBA()
	if top>>8 < 200 || bottom>>8 > 50 {
		t.Fatalf("expected the red left half on top, got red %d on top and %d below", top>>8, bottom>>8)
	}
}

func TestUploadsAreNotListed(t *testing.T) {
	a := testApp(t)
	a.cfg.UploadDir = t.TempDir()
	if err := os.Mkdir(filepath.Join(a.cfg.UploadDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"photo.jpg", ".hidden", "sub/inner.jpg"} {
		if err := os.WriteFile(filepath.Join(a.cfg.UploadDir, name), []byte("photo"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	handler := New(a.cfg, a.db)
	for path, want := range map[string]int{
		"/uploads/photo.jpg":             http.StatusOK,
		"/uploads/":                      http.StatusNotFound,
		"/uploads/sub":                   http.StatusNotFound,
		"/uploads/sub/":                  http.StatusNotFound,
		"/uploads/.hidden":               http.StatusNotFound,
		"/uploads/missing.jpg":           http.StatusNotFound,
		"/uploads/%2e%2e%2figrec.db":     http.StatusNotFound,
		"/uploads/..%2f..%2f..%2fpasswd": http.StatusNotFound,
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want || strings.Contains(w.Body.String(), "href") {
			t.Errorf("%s: status %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
	}
}

func TestDeletingAnAccountDeletesItsPhotos(t *testing.T) {
	a := testApp(t)
	a.cfg.UploadDir = t.TempDir()
	photos := map[string]string{"leaver": "/uploads/leaver.jpg", "stayer": "/uploads/stayer.jpg"}
	var leaver store.User
	for name, photo := range photos {
		user, err := a.db.CreateUser(name, name+"@example.com")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(a.cfg.UploadDir, filepath.Base(photo)), []byte("photo"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.CreatePost(user.ID, "sea", &photo); err != nil {
			t.Fatal(err)
		}
		if name == "leaver" {
			leaver = user
		}
	}
	missing := "/uploads/already-gone.jpg"
	if _, err := a.db.CreatePost(leaver.ID, "gone", &missing); err != nil {
		t.Fatal(err)
	}
	token, hash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.db.CreateSession(hash, leaver.ID, farFuture()); err != nil {
		t.Fatal(err)
	}
	form := url.Values{csrfField: {"t"}, "action": {"delete-account"}, "confirm_username": {"leaver"}}
	req := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "t"})
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	w := httptest.NewRecorder()
	a.settings(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(a.cfg.UploadDir, "leaver.jpg")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the photo of the deleted account is still there, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.UploadDir, "stayer.jpg")); err != nil {
		t.Errorf("another account lost its photo: %v", err)
	}
}

func TestImagePaletteIsDecodedOnce(t *testing.T) {
	a := testApp(t)
	var photo bytes.Buffer
	if err := png.Encode(&photo, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	a.cfg.UploadDir = t.TempDir()
	imageURL, err := a.storeImageBytes(photo.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	first, ok := a.imagePalette(imageURL)
	if !ok {
		t.Fatal("no palette")
	}
	path, _ := a.uploadPath(imageURL)
	if err := os.WriteFile(path, []byte("no longer an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	if again, ok := a.imagePalette(imageURL); !ok || again != first {
		t.Fatalf("palette read again: %v %v", again, ok)
	}
}
