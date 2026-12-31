package verify_test

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/verify"
)

func makeEpub(t *testing.T, p string, title, creator, lang string) {
	t.Helper()
	container := `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`
	opf := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="id"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>%s</dc:title><dc:creator>%s</dc:creator><dc:language>%s</dc:language></metadata><manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="c1"/></spine></package>`, title, creator, lang)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	write := func(name, data string) {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	write("mimetype", "application/epub+zip")
	write("META-INF/container.xml", container)
	write("OEBPS/content.opf", opf)
	write("OEBPS/c1.xhtml", "<html><body>"+strings.Repeat("Hello ", 1500)+"</body></html>")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEpubRoundtripAndMetadata(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "book.epub")
	makeEpub(t, p, "Test Book", "Doe, Jane", "en")
	ok, reason, meta := verify.VerifyEpub(p, queue.Item{"title": "Test Book", "author": "Jane Doe"}, true)
	if !ok {
		t.Fatalf("verify failed: %s", reason)
	}
	if meta.Creator != "Doe, Jane" {
		t.Fatalf("creator=%q", meta.Creator)
	}
	if _, err := verify.NormalizeEpubMetadata(p, "Test Book", "Doe, Jane", "My Series", "3"); err != nil {
		t.Fatal(err)
	}
	meta2 := verify.ReadEpubMeta(p)
	if meta2.Creator != "Jane Doe" || meta2.Language != "en" {
		t.Fatalf("meta2=%+v", meta2)
	}
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == meta2.OpfPath {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			opf := string(b)
			if !strings.Contains(opf, `name="calibre:series" content="My Series"`) {
				t.Fatalf("series meta missing: %s", opf)
			}
			if !strings.Contains(opf, `name="calibre:series_index" content="3"`) {
				t.Fatalf("series index missing: %s", opf)
			}
		}
	}
}

func TestRejectNonEnglishAndWrongTitle(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "es.epub")
	makeEpub(t, p, "Test Book", "Doe, Jane", "es")
	ok, reason, _ := verify.VerifyEpub(p, queue.Item{"title": "Test Book", "author": "Jane Doe"}, true)
	if ok || !strings.Contains(reason, "non-English") {
		t.Fatalf("expected non-English rejection, got ok=%v reason=%q", ok, reason)
	}
	p2 := filepath.Join(td, "wrong.epub")
	makeEpub(t, p2, "Completely Different", "Doe, Jane", "en")
	ok, reason, _ = verify.VerifyEpub(p2, queue.Item{"title": "Test Book", "author": "Jane Doe"}, true)
	if ok || !strings.Contains(reason, "title mismatch") {
		t.Fatalf("expected title mismatch, got ok=%v reason=%q", ok, reason)
	}
}
