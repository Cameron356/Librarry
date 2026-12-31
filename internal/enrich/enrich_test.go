package enrich_test

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/enrich"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/verify"
)

func makeEpub(t *testing.T, p string, title, creator, lang string, withCover, withMetaCover bool) {
	t.Helper()
	container := `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`
	coverMeta := ""
	if withCover && withMetaCover {
		coverMeta = `<meta name="cover" content="cover-img"/>`
	}
	coverItem := ""
	if withCover {
		coverItem = `<item id="cover-img" href="cover.jpg" media-type="image/jpeg"/>`
	}
	opf := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="id"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>%s</dc:title><dc:creator>%s</dc:creator><dc:language>%s</dc:language>%s</metadata><manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>%s</manifest><spine><itemref idref="c1"/></spine></package>`,
		title, creator, lang, coverMeta, coverItem)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	write := func(name string, data []byte) {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	write("mimetype", []byte("application/epub+zip"))
	write("META-INF/container.xml", []byte(container))
	write("OEBPS/content.opf", []byte(opf))
	write("OEBPS/c1.xhtml", []byte("<html><body>"+strings.Repeat("x", 6000)+"</body></html>"))
	if withCover {
		write("OEBPS/cover.jpg", append([]byte{0xff, 0xd8, 0xff}, bytes.Repeat([]byte("J"), 800)...))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

var fakeJPG = append([]byte{0xff, 0xd8, 0xff}, bytes.Repeat([]byte("P"), 1200)...)

func lookup() *enrich.Candidate {
	y := "2001"
	d := "A real description"
	u := "https://covers.example/cover.jpg"
	k := "/works/OL1W"
	return &enrich.Candidate{
		Source: "openlibrary", Title: "Real Book", Author: "Jane Doe",
		Language: "en", Year: &y, Description: &d, CoverURL: &u, Key: &k,
	}
}

func readZipFile(t *testing.T, p, name string) []byte {
	t.Helper()
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == name {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			return b
		}
	}
	return nil
}

func TestCoverInjectionAndMetadataFill(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "poor.epub")
	makeEpub(t, p, "Unknown", "", "", false, false)
	item := queue.Item{"series": "Test Series", "num": "2", "title": "Real Book", "author": "Jane Doe"}
	ok, reason, _ := verify.VerifyEpub(p, item, true)
	if !ok {
		t.Fatalf("verify failed: %s", reason)
	}
	if enrich.HasValidCover(p) {
		t.Fatal("should not have valid cover yet")
	}
	info := enrich.EnrichEpub(p, item, enrich.EnrichOptions{
		SourceMeta: &verify.EpubMeta{Title: "Unknown", Creator: "", Language: ""},
		Log:        func(string) {},
		LookupFn:   func(tm, a string) *enrich.Candidate { return lookup() },
		DownloadFn: func(u string) ([]byte, string, string, bool) {
			return fakeJPG, "jpg", "image/jpeg", true
		},
	})
	if !info.CoverEmbedded {
		t.Fatalf("cover not embedded: %+v", info)
	}
	if info.Lookup == nil || info.Lookup.Year == nil || *info.Lookup.Year != "2001" {
		t.Fatalf("lookup=%+v", info.Lookup)
	}
	if !enrich.HasValidCover(p) {
		t.Fatal("expected valid cover after enrichment")
	}
	meta2 := verify.ReadEpubMeta(p)
	if meta2.Title != "Real Book" || meta2.Creator != "Jane Doe" || meta2.Language != "en" {
		t.Fatalf("meta2=%+v", meta2)
	}
	opf := string(readZipFile(t, p, "OEBPS/content.opf"))
	for _, want := range []string{
		`name="calibre:series" content="Test Series"`,
		`name="calibre:series_index" content="2"`,
		`properties="cover-image"`,
		`name="cover" content="ba-cover-image"`,
		"<dc:date>2001</dc:date>",
		"<dc:description>A real description</dc:description>",
	} {
		if !strings.Contains(opf, want) {
			t.Errorf("opf missing %q:\n%s", want, opf)
		}
	}
	cover := readZipFile(t, p, "OEBPS/ba-cover.jpg")
	if !bytes.Equal(cover, fakeJPG) {
		t.Fatal("embedded cover bytes mismatch")
	}
}

func TestNeverReplacesGoodCover(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "good.epub")
	makeEpub(t, p, "Real Book", "Jane Doe", "en", true, true)
	beforeRaw, _ := os.ReadFile(p)
	before := md5.Sum(beforeRaw)
	item := queue.Item{"series": "S", "num": "1", "title": "Real Book", "author": "Jane Doe"}
	if !enrich.HasValidCover(p) {
		t.Fatal("expected valid cover")
	}
	info := enrich.EnrichEpub(p, item, enrich.EnrichOptions{
		Log: func(string) {},
		LookupFn: func(tm, a string) *enrich.Candidate {
			t.Error("lookup must not run for a complete book")
			return nil
		},
		DownloadFn: func(u string) ([]byte, string, string, bool) {
			t.Error("cover download must not run")
			return nil, "", "", false
		},
	})
	if info.Performed || info.CoverEmbedded {
		t.Fatalf("unexpected info: %+v", info)
	}
	afterRaw, _ := os.ReadFile(p)
	after := md5.Sum(afterRaw)
	if before != after {
		t.Fatal("epub bytes changed")
	}
}

func TestLookupFailureKeepsQueueMetadataAndContinues(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "poor.epub")
	makeEpub(t, p, "Real Book", "Jane Doe", "en", false, false)
	item := queue.Item{"series": "S", "num": "1", "title": "Real Book", "author": "Jane Doe"}
	info := enrich.EnrichEpub(p, item, enrich.EnrichOptions{
		Log:        func(string) {},
		LookupFn:   func(tm, a string) *enrich.Candidate { return nil },
		DownloadFn: func(u string) ([]byte, string, string, bool) { return nil, "", "", false },
	})
	if info.CoverEmbedded {
		t.Fatalf("unexpected cover embedded: %+v", info)
	}
	meta := verify.ReadEpubMeta(p)
	if meta.Title != "Real Book" || meta.Creator != "Jane Doe" || meta.Language != "en" {
		t.Fatalf("meta=%+v", meta)
	}
}

func TestMissingCoverMetaExistingImageWired(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "nometa.epub")
	makeEpub(t, p, "Real Book", "Jane Doe", "en", true, false)
	item := queue.Item{"series": "S", "num": "1", "title": "Real Book", "author": "Jane Doe"}
	if enrich.HasValidCover(p) {
		t.Fatal("should not have valid cover without meta")
	}
	info := enrich.EnrichEpub(p, item, enrich.EnrichOptions{
		Log:      func(string) {},
		LookupFn: func(tm, a string) *enrich.Candidate { return lookup() },
		DownloadFn: func(u string) ([]byte, string, string, bool) {
			t.Error("must not overwrite existing cover image")
			return nil, "", "", false
		},
	})
	if !info.UsedExistingCover {
		t.Fatalf("expected used existing cover: %+v", info)
	}
	if !enrich.HasValidCover(p) {
		t.Fatal("expected valid cover after wiring")
	}
	want := append([]byte{0xff, 0xd8, 0xff}, bytes.Repeat([]byte("J"), 800)...)
	if got := readZipFile(t, p, "OEBPS/cover.jpg"); !bytes.Equal(got, want) {
		t.Fatal("existing cover image was changed")
	}
}
