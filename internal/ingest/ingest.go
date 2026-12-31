// Package ingest implements remote ingest: upload -> watcher -> patch ->
// series-map -> sweep.
package ingest

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/remote"
	"github.com/Cameron356/librarry/internal/seriesmap"
)

const patchRemote = `
import json, os, re, shutil, zipfile, xml.etree.ElementTree as ET
item = args["item"]
ingest = args["ingest"]
before = set(args.get("before") or [])
title = item["title"]
author = args["author"]
series = item.get("series") or title
index = str(item.get("num") or "1")
STOP = {"the", "a", "an", "of", "and", "to", "in", "on", "for", "with", "star", "wars"}

def toks(s):
    s = re.sub(r"\(.*?\)", " ", s or "")
    s = re.sub(r"[^a-z0-9 ]+", " ", s.lower())
    return {t for t in s.split() if t not in STOP and len(t) > 1}

def meta(path):
    try:
        with zipfile.ZipFile(path) as z:
            c = z.read("META-INF/container.xml").decode("utf-8", "replace")
            m = re.search(r'full-path="([^"]+)"', c)
            if not m: return None
            raw = z.read(m.group(1)).decode("utf-8", "replace")
        def grab(tag):
            mm = re.search(r"<dc:%s[^>]*>(.*?)</dc:%s>" % (tag, tag), raw, re.S | re.I)
            return re.sub(r"<[^>]+>", "", mm.group(1)).strip() if mm else ""
        return {"title": grab("title"), "creator": grab("creator"), "opf": m.group(1)}
    except Exception:
        return None

def esc(s):
    return (s or "").replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;") \
        .replace('"', "&quot;").replace("'", "&apos;")

def patch_opf(opf):
    opf = re.sub(r"<dc:title\b[^>]*>.*?</dc:title>\s*", "", opf, flags=re.S | re.I)
    opf = re.sub(r"<dc:creator\b[^>]*>.*?</dc:creator>\s*", "", opf, flags=re.S | re.I)
    opf = re.sub(r"<dc:language\b[^>]*>.*?</dc:language>\s*", "", opf, flags=re.S | re.I)
    def strip_ser(m):
        tag = m.group(0)
        return "" if re.search(r'name=["\']calibre:series(?:_index)?["\']', tag) else tag
    opf = re.sub(r"<(?:opf:)?meta\b[^>]*?/?>", strip_ser, opf, flags=re.S | re.I)
    tags = ('<dc:title>%s</dc:title>\n    <dc:creator>%s</dc:creator>\n'
            '    <dc:language>en</dc:language>\n    ' % (esc(title), esc(author)))
    m = re.search(r"<(?:opf:)?metadata\b[^>]*>", opf, re.S | re.I)
    if not m: raise RuntimeError("OPF has no metadata element")
    opf = opf[:m.end()] + "\n    " + tags + opf[m.end():]
    inject = ('<meta name="calibre:series" content="%s"/>'
              '<meta name="calibre:series_index" content="%s"/>' %
              (esc(series), esc(index)))
    mc = re.search(r"</(?:opf:)?metadata>", opf)
    if not mc: raise RuntimeError("OPF has no metadata close tag")
    opf = opf[:mc.start()] + inject + opf[mc.start():]
    ET.fromstring(opf)
    return opf

def patch_file(path):
    tmp = path + ".ba-tmp"
    with zipfile.ZipFile(path) as zin:
        c = zin.read("META-INF/container.xml").decode("utf-8", "replace")
        m = re.search(r'full-path="([^"]+)"', c)
        if not m: raise RuntimeError("no rootfile")
        opfp = m.group(1)
        opf = patch_opf(zin.read(opfp).decode("utf-8", "replace"))
        with zipfile.ZipFile(tmp, "w", zipfile.ZIP_DEFLATED) as zout:
            for info in zin.infolist():
                data = zin.read(info.filename)
                if info.filename == opfp: data = opf.encode("utf-8")
                zout.writestr(info, data)
    os.replace(tmp, path)
    with zipfile.ZipFile(path) as z:
        if z.testzip() is not None: raise RuntimeError("zip invalid after patch")

want = toks(title)
last = author.split()[-1].lower() if author else ""
cands = []
for root, dirs, files in os.walk(ingest):
    dirs[:] = [d for d in dirs if d not in (".duplicates", ".staging", ".Trash")]
    for name in files:
        if not name.lower().endswith(".epub"):
            continue
        p = os.path.join(root, name)
        m = meta(p)
        if not m: continue
        rec_meta = len(want & toks(m["title"])) / max(1, len(want))
        rec_file = len(want & toks(os.path.splitext(name)[0])) / max(1, len(want))
        rec = max(rec_meta, rec_file)
        if rec < 0.75: continue
        auth_hay = (m["creator"] + " " + name).lower()
        auth_ok = (last in auth_hay) if last else True
        is_new = p not in before
        cands.append((is_new, auth_ok, rec, os.path.getmtime(p), p, m))
if args.get("require_new"):
    cands = [c for c in cands if c[0]]
if not cands:
    return {"ok": True, "found": False}
cands.sort(key=lambda x: (x[0], x[1], x[2], x[3]), reverse=True)
is_new, auth_ok, rec, mtime, p, m = cands[0]
patch_file(p)
m2 = meta(p) or {}
return {"ok": True, "found": True, "path": p, "before_meta": m,
        "meta": m2, "recall": rec, "new": is_new, "auth_ok": auth_ok}
`

func getStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	}
	return true
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func suffix(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func LibraryFileExists(item map[string]any) (map[string]any, error) {
	rel := seriesmap.ExpectedLibraryRelpath(item, "epub")
	code := `
import os
rel = args["rel"]
path = os.path.join(args["library"], rel)
if os.path.isfile(path):
    st = os.stat(path)
    return {"ok": True, "exists": True, "path": path, "size": st.st_size,
            "mtime": st.st_mtime}
return {"ok": True, "exists": False, "path": path}
`
	return remote.RemotePython(code, map[string]any{
		"rel":     rel,
		"library": config.GetSettings().Library,
	}, 45)
}

func ingestBeforeList() ([]string, error) {
	code := `
import os
ingest = args["ingest"]
out = []
for root, dirs, files in os.walk(ingest):
    dirs[:] = [d for d in dirs if d not in (".duplicates", ".staging", ".Trash")]
    for name in files:
        if name.lower().endswith(".epub"):
            out.append(os.path.join(root, name))
return {"ok": True, "files": out}
`
	res, err := remote.RemotePython(code, map[string]any{
		"ingest": config.GetSettings().Ingest,
	}, 45)
	if err != nil {
		return nil, err
	}
	out := []string{}
	if list, ok := res["files"].([]any); ok {
		for _, f := range list {
			if s, ok := f.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func uploadIfNeeded(localPath, remoteName string) (bool, error) {
	code := `
import os
name = args["name"]
inbox = args["inbox"]
for sub in ("", ".waiting"):
    p = os.path.join(inbox, sub, name)
    if os.path.exists(p):
        return {"ok": True, "already": True, "path": p}
return {"ok": True, "already": False}
`
	inbox := config.GetSettings().Inbox
	st, err := remote.RemotePython(code, map[string]any{
		"name": remoteName, "inbox": inbox,
	}, 45)
	if err != nil {
		return false, err
	}
	if truthy(st["already"]) {
		return false, nil
	}
	if err := remote.ScpTo(localPath, inbox, 180); err != nil {
		return false, err
	}
	return true, nil
}

func runWatcher() (map[string]any, error) {
	settings := config.GetSettings()
	if settings.WatcherCmd == "" {
		return nil, fmt.Errorf("ssh.watcher_cmd is not configured")
	}
	res, err := remote.SSHShell(settings.WatcherCmd, 900, false)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":     res.Returncode == 0,
		"rc":     res.Returncode,
		"stderr": suffix(res.Stderr, 300),
	}, nil
}

func patchIngestFile(item map[string]any, before []string, requireNew bool) (map[string]any, error) {
	args := map[string]any{
		"item":        item,
		"author":      config.NormalizeAuthor(getStr(item, "author")),
		"before":      before,
		"ingest":      config.GetSettings().Ingest,
		"require_new": requireNew,
	}
	return remote.RemotePython(patchRemote, args, 90)
}

func waitForIngestFile(item map[string]any, before []string, log func(string), timeout, poll int) (map[string]any, error) {
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for {
		res, err := patchIngestFile(item, before, true)
		if err != nil {
			return nil, err
		}
		if truthy(res["found"]) {
			return res, nil
		}
		if !time.Now().Before(deadline) {
			old, err := patchIngestFile(item, before, false)
			if err != nil {
				return nil, err
			}
			if truthy(old["found"]) {
				return old, nil
			}
			return nil, nil
		}
		title := getStr(item, "title")
		if r := []rune(title); len(r) > 40 {
			title = string(r[:40])
		}
		log(fmt.Sprintf("  waiting for watcher output in books-ingest (%s)", title))
		time.Sleep(time.Duration(poll) * time.Second)
	}
}

func runSweep() (map[string]any, error) {
	settings := config.GetSettings()
	if settings.SweepCmd == "" {
		return nil, fmt.Errorf("ssh.sweep_cmd is not configured")
	}
	res, err := remote.SSHShell(settings.SweepCmd, 180, false)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":     res.Returncode == 0,
		"rc":     res.Returncode,
		"stdout": suffix(res.Stdout, 500),
		"stderr": suffix(res.Stderr, 300),
	}, nil
}

func waitForLibraryFile(item map[string]any, log func(string), timeout, poll int) (map[string]any, error) {
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for {
		st, err := LibraryFileExists(item)
		if err != nil {
			return nil, err
		}
		if truthy(st["exists"]) {
			if sz, ok := st["size"].(float64); ok && sz > 5000 {
				return st, nil
			}
		}
		if !time.Now().Before(deadline) {
			return nil, nil
		}
		time.Sleep(time.Duration(poll) * time.Second)
	}
}

// IngestOnInbox registers an already-present remote inbox file: watcher ->
// patch -> series-map -> sweep -> library wait. No scp upload.
func IngestOnInbox(item map[string]any, state map[string]any, log func(string)) (map[string]any, error) {
	if log == nil {
		log = func(string) {}
	}
	lib, err := LibraryFileExists(item)
	if err != nil {
		return nil, err
	}
	if truthy(lib["exists"]) {
		log(fmt.Sprintf("  library file already present: %s", getStr(lib, "path")))
		return map[string]any{
			"stage":           "ingested",
			"library_path":    lib["path"],
			"size_in_library": lib["size"],
			"library_size":    lib["size"],
		}, nil
	}
	before, err := ingestBeforeList()
	if err != nil {
		return nil, err
	}
	w, err := runWatcher()
	if err != nil {
		return nil, err
	}
	if !truthy(w["ok"]) {
		return nil, fmt.Errorf("watcher failed: rc=%v %s", w["rc"], trunc(getStr(w, "stderr"), 150))
	}
	match, err := waitForIngestFile(item, before, log, 180, 5)
	if err != nil {
		return nil, err
	}
	if match == nil {
		return nil, fmt.Errorf("watcher did not produce an epub in books-ingest")
	}
	meta, _ := match["meta"].(map[string]any)
	metaTitle := getStr(meta, "title")
	metaCreator := getStr(meta, "creator")
	log(fmt.Sprintf("  books-ingest file: %s (meta '%s' / '%s')", getStr(match, "path"), metaTitle, metaCreator))
	ext := getStr(state, "ext")
	matchPath := strings.ToLower(getStr(match, "path"))
	converted := ext != "" && ext != "epub" && strings.HasSuffix(matchPath, ".epub")
	if converted {
		log("  non-epub source converted to epub by watcher (CONV path)")
	}
	mapres, err := seriesmap.EnsureEntry(item)
	if err != nil {
		return nil, err
	}
	backupStr := ""
	if b := getStr(mapres, "backup"); b != "" {
		backupStr = fmt.Sprintf(", backup %s", b)
	}
	log(fmt.Sprintf("  series-map %s (%v entries%s)", getStr(mapres, "action"), mapres["count"], backupStr))
	sw, err := runSweep()
	if err != nil {
		return nil, err
	}
	if !truthy(sw["ok"]) {
		return nil, fmt.Errorf("sweep failed: rc=%v %s", sw["rc"], trunc(getStr(sw, "stderr"), 150))
	}
	lib, err = waitForLibraryFile(item, log, 60, 3)
	if err != nil {
		return nil, err
	}
	if lib == nil {
		return nil, fmt.Errorf("library destination not found after sweep: %s", seriesmap.ExpectedLibraryRelpath(item, "epub"))
	}
	out := map[string]any{
		"stage":        "ingested",
		"library_path": lib["path"],
		"library_size": lib["size"],
		"map_backup":   mapres["backup"],
		"map_action":   mapres["action"],
	}
	if converted {
		out["watcher_converted"] = true
	}
	return out, nil
}

// IngestItem runs upload -> watcher -> patch -> map -> sweep for one item.
func IngestItem(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
	return IngestItemWait(item, localFile, state, log, 180)
}

// IngestItemWait is IngestItem with a parameterised watcher wait (the ACSM /
// lending watcher needs loans.ingest_wait_seconds, default 240).
func IngestItemWait(item map[string]any, localFile string, state map[string]any, log func(string), waitSeconds int) (map[string]any, error) {
	if log == nil {
		log = func(string) {}
	}
	if waitSeconds <= 0 {
		waitSeconds = 180
	}
	lib, err := LibraryFileExists(item)
	if err != nil {
		return nil, err
	}
	if truthy(lib["exists"]) {
		log(fmt.Sprintf("  library file already present: %s", getStr(lib, "path")))
		return map[string]any{
			"stage":           "ingested",
			"library_path":    lib["path"],
			"size_in_library": lib["size"],
		}, nil
	}
	before, err := ingestBeforeList()
	if err != nil {
		return nil, err
	}
	uploadName := filepath.Base(localFile)
	uploaded, err := uploadIfNeeded(localFile, uploadName)
	if err != nil {
		return nil, err
	}
	if uploaded {
		log(fmt.Sprintf("  upload sent: %s", uploadName))
	} else {
		log(fmt.Sprintf("  upload already queued: %s", uploadName))
	}
	w, err := runWatcher()
	if err != nil {
		return nil, err
	}
	if !truthy(w["ok"]) {
		return nil, fmt.Errorf("watcher failed: rc=%v %s", w["rc"], trunc(getStr(w, "stderr"), 150))
	}
	match, err := waitForIngestFile(item, before, log, waitSeconds, 5)
	if err != nil {
		return nil, err
	}
	if match == nil {
		return nil, fmt.Errorf("watcher did not produce an epub in books-ingest")
	}
	meta, _ := match["meta"].(map[string]any)
	metaTitle := getStr(meta, "title")
	metaCreator := getStr(meta, "creator")
	log(fmt.Sprintf("  books-ingest file: %s (meta '%s' / '%s')", getStr(match, "path"), metaTitle, metaCreator))
	ext := getStr(state, "ext")
	matchPath := strings.ToLower(getStr(match, "path"))
	converted := ext != "" && ext != "epub" && strings.HasSuffix(matchPath, ".epub")
	if converted {
		log("  non-epub source converted to epub by watcher (CONV path)")
	}
	mapres, err := seriesmap.EnsureEntry(item)
	if err != nil {
		return nil, err
	}
	backupStr := ""
	if b := getStr(mapres, "backup"); b != "" {
		backupStr = fmt.Sprintf(", backup %s", b)
	}
	log(fmt.Sprintf("  series-map %s (%v entries%s)", getStr(mapres, "action"), mapres["count"], backupStr))
	sw, err := runSweep()
	if err != nil {
		return nil, err
	}
	if !truthy(sw["ok"]) {
		return nil, fmt.Errorf("sweep failed: rc=%v %s", sw["rc"], trunc(getStr(sw, "stderr"), 150))
	}
	lib, err = waitForLibraryFile(item, log, 60, 3)
	if err != nil {
		return nil, err
	}
	if lib == nil {
		return nil, fmt.Errorf("library destination not found after sweep: %s", seriesmap.ExpectedLibraryRelpath(item, "epub"))
	}
	out := map[string]any{
		"stage":        "ingested",
		"library_path": lib["path"],
		"library_size": lib["size"],
		"map_backup":   mapres["backup"],
		"map_action":   mapres["action"],
	}
	if converted {
		out["watcher_converted"] = true
	}
	return out, nil
}
