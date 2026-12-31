package ingest

import (
	"archive/zip"
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/seriesmap"
)

// minimalEpub builds a valid English epub > 5 KB for watcher/ingest tests.
func minimalEpub(title, creator string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name, data string) {
		w, err := zw.Create(name)
		if err != nil {
			panic(err)
		}
		_, _ = w.Write([]byte(data))
	}
	write("mimetype", "application/epub+zip")
	write("META-INF/container.xml", `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`)
	write("OEBPS/content.opf", `<?xml version="1.0" encoding="UTF-8"?><package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="id"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>`+title+`</dc:title><dc:creator>`+creator+`</dc:creator><dc:language>en</dc:language></metadata><manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="c1"/></spine></package>`)
	rng := rand.New(rand.NewSource(1))
	var pad []byte
	for len(pad) < 60000 {
		pad = append(pad, byte('a'+rng.Intn(26)))
	}
	write("OEBPS/c1.xhtml", `<html><body>`+string(pad)+`</body></html>`)
	_ = zw.Close()
	return buf.Bytes()
}

func writeFakeSSH(t *testing.T, dir string) {
	t.Helper()
	script := `#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    -o) shift 2 ;;
    -*) shift ;;
    *) break ;;
  esac
done
shift
if [ "$1" = "python3" ]; then
  exec "$@"
fi
exec sh -c "$1"
`
	p := filepath.Join(dir, "ssh")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestIngestOnInboxNoUploadAndOrder(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFakeSSH(t, binDir)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	inbox := filepath.Join(home, "inbox")
	ingestDir := filepath.Join(home, "ingest")
	library := filepath.Join(home, "library")
	for _, d := range []string{inbox, ingestDir, library} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	orderFile := filepath.Join(home, "order.txt")
	cfg := &config.Settings{
		Home: home, Work: filepath.Join(home, "work"), Logs: filepath.Join(home, "logs"),
		Backend: "ssh", SSHHost: "fakehost",
		Inbox: inbox, Ingest: ingestDir, Library: library,
		SeriesMap:  filepath.Join(home, "series-map.json"),
		WatcherCmd: "echo watcher >> '" + orderFile + "'; cp '" + filepath.Join(inbox, "Levon Cade Run.epub") + "' '" + filepath.Join(ingestDir, "Levon Cade Run.epub") + "'",
		SweepCmd:   "echo sweep >> '" + orderFile + "'; mkdir -p '" + filepath.Join(library, "Chuck Dixon", "Levon Cade") + "' && cp '" + filepath.Join(ingestDir, "Levon Cade Run.epub") + "' '" + filepath.Join(library, "Chuck Dixon", "Levon Cade", "Levon Cade 01 - Levon Cade Run - Chuck Dixon.epub") + "'",
	}
	if err := cfg.Ensure(); err != nil {
		t.Fatal(err)
	}
	config.SetActive(cfg)
	if err := os.WriteFile(cfg.SeriesMap, []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Already-present inbox file (like SAB/qB completing into [ssh] inbox).
	if err := os.WriteFile(filepath.Join(inbox, "Levon Cade Run.epub"), minimalEpub("Levon Cade Run", "Chuck Dixon"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := map[string]any{"series": "Levon Cade", "num": "1", "title": "Levon Cade Run", "author": "Chuck Dixon"}
	expectedRel := seriesmap.ExpectedLibraryRelpath(item, "epub")
	res, err := IngestOnInbox(item, map[string]any{"ext": "epub"}, func(string) {})
	if err != nil {
		t.Fatalf("IngestOnInbox: %v", err)
	}
	if res["stage"] != "ingested" {
		t.Fatalf("result=%v", res)
	}
	libPath, _ := res["library_path"].(string)
	if libPath == "" || !strings.HasSuffix(libPath, expectedRel) {
		t.Fatalf("library_path=%q want suffix %q", libPath, expectedRel)
	}
	if st, err := os.Stat(libPath); err != nil || st.Size() <= 5000 {
		t.Fatalf("library file missing/small: %v %v", st, err)
	}
	orderRaw, err := os.ReadFile(orderFile)
	if err != nil {
		t.Fatalf("order file: %v", err)
	}
	lines := strings.Fields(string(orderRaw))
	if len(lines) != 2 || lines[0] != "watcher" || lines[1] != "sweep" {
		t.Fatalf("watcher/sweep order=%v", lines)
	}
}
