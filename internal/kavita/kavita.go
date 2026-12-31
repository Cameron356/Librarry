// Package kavita implements Kavita DB/API operations on the configured remote host.
package kavita

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/remote"
)

const dbStatusRemote = `
import sqlite3
c = sqlite3.connect("file:%s?mode=ro" % args["db"], uri=True)
series = args.get("series")
num = args.get("num")
mediaerrors = c.execute("select count(*) from MediaError").fetchone()[0]
rows = []
if series:
    covers_dir = args.get("covers_dir") or ""
    def cover_info(file_id):
        if not file_id:
            return {"ok": False, "id": None}
        row = c.execute(
            "select Id, FileName, Width, Height, SourceWidth, SourceHeight "
            "from ImageFile where Id = ?", (file_id,)).fetchone()
        if not row:
            return {"ok": False, "id": file_id}
        path = covers_dir + "/" + row[1] if covers_dir else row[1]
        import os
        return {"ok": bool(row[2] and row[3] and os.path.isfile(path)),
                "id": file_id, "file": path, "width": row[2], "height": row[3],
                "source_width": row[4], "source_height": row[5]}
    q = ("select S.Id, S.Name, S.FolderPath, S.LibraryId, S.Pages, S.CoverImageFileId "
         "from Series S where S.Name = ? and S.LibraryId = ?")
    for sid, sname, folder, lib, spages, scover in c.execute(q, (series, args["library_id"])):
        vols = []
        for vid, vname, vnum, vpages, vcover in c.execute(
                "select Id, Name, Number, Pages, CoverImageFileId from Volume where SeriesId = ? order by Number", (sid,)):
            vp = c.execute(
                "select coalesce(sum(MF.Pages),0) from MangaFile MF "
                "join Chapter C on C.Id=MF.ChapterId join Volume V on V.Id=C.VolumeId "
                "where V.Id=?", (vid,)).fetchone()[0]
            files = [r[0] for r in c.execute(
                "select MF.FilePath from MangaFile MF join Chapter C on C.Id=MF.ChapterId "
                "join Volume V on V.Id=C.VolumeId where V.Id=?", (vid,))]
            vols.append({"id": vid, "name": vname, "number": vnum,
                         "pages": max(vpages or 0, vp or 0), "files": files,
                         "cover": cover_info(vcover)})
        rows.append({"id": sid, "name": sname, "folder": folder,
                     "library_id": lib, "pages": spages, "volumes": vols,
                     "cover": cover_info(scover)})
match = None
if series and num is not None:
    want_num = str(num).strip()
    for sr in rows:
        for v in sr["volumes"]:
            vname = str(v["name"]).strip()
            # Kavita stores the displayed book number in Volume.Name; Number is often 0.
            name_match = (vname == want_num)
            if not name_match:
                try:
                    name_match = float(vname) == float(want_num)
                except Exception:
                    name_match = False
            num_match = False
            try:
                num_match = (int(float(v["number"])) == int(float(want_num)) and v["number"] != 0)
            except Exception:
                pass
            if name_match or num_match:
                match = {"series": sr, "volume": v}
                break
        if match: break
return {"ok": True, "series": rows, "match": match,
        "mediaerrors": mediaerrors}
`

func parseLibraryID(s string) (int, error) {
	return strconv.Atoi(strings.TrimSpace(s))
}

func DBStatus(series, num *string) (map[string]any, error) {
	s := config.GetSettings()
	libID, err := parseLibraryID(s.LibraryID)
	if err != nil {
		return nil, err
	}
	args := map[string]any{
		"db":         s.KavitaDB,
		"library_id": libID,
		"covers_dir": s.KavitaCoversDir,
	}
	if series != nil {
		args["series"] = *series
	} else {
		args["series"] = nil
	}
	if num != nil {
		args["num"] = *num
	} else {
		args["num"] = nil
	}
	return remote.RemotePython(dbStatusRemote, args, 60)
}

const apiTriggerCode = `
import json, sqlite3, urllib.request
key = args.get("api_key") or ""
if not key:
    c = sqlite3.connect("file:%s?mode=ro" % args["db"], uri=True)
    row = c.execute("select Key from AppUserAuthKey where Name='opds' order by Id limit 1").fetchone()
    if not row:
        row = c.execute("select Key from AppUserAuthKey order by Id limit 1").fetchone()
    if not row:
        raise RuntimeError("no Kavita API key configured and no AppUserAuthKey row found")
    key = row[0]
req = urllib.request.Request(args["url"] + args["path"], data=b"",
                             headers={"x-api-key": key}, method="POST")
try:
    with urllib.request.urlopen(req, timeout=120) as resp:
        return {"ok": True, "status": resp.status}
except Exception as exc:
    if hasattr(exc, "code"):
        raise RuntimeError("Kavita API %s -> HTTP %s" % (args["path"], exc.code))
    raise
`

func apiTrigger(p string) (map[string]any, error) {
	st := config.GetSettings()
	return remote.RemotePython(apiTriggerCode, map[string]any{
		"db":      st.KavitaDB,
		"url":     st.KavitaURL,
		"path":    p,
		"api_key": st.KavitaAPIKey,
	}, 150)
}

func ScanAndRefresh(scanWait, refreshWait float64, log func(string)) (map[string]any, error) {
	if log == nil {
		log = func(string) {}
	}
	out := map[string]any{}
	st := config.GetSettings()
	scanRes, err := apiTrigger(fmt.Sprintf("/api/Library/scan?libraryId=%s&force=true", st.LibraryID))
	if err != nil {
		return out, err
	}
	out["scan"] = scanRes
	log(fmt.Sprintf("  Kavita scan triggered; waiting %gs", scanWait))
	time.Sleep(time.Duration(scanWait * float64(time.Second)))
	refRes, err := apiTrigger(fmt.Sprintf("/api/Library/refresh-metadata?libraryId=%s", st.LibraryID))
	if err != nil {
		return out, err
	}
	out["refresh"] = refRes
	log(fmt.Sprintf("  Kavita refresh-metadata triggered; waiting %gs", refreshWait))
	time.Sleep(time.Duration(refreshWait * float64(time.Second)))
	return out, nil
}

func VerifyItem(item map[string]any) (map[string]any, error) {
	series := ""
	if s, ok := item["series"].(string); ok {
		series = s
	}
	if series == "" {
		if t, ok := item["title"].(string); ok {
			series = t
		}
	}
	num := ""
	if v, ok := item["num"]; ok && v != nil {
		num = fmt.Sprintf("%v", v)
	}
	return DBStatus(&series, &num)
}

func VerifySeries(series string) (map[string]any, error) {
	return DBStatus(&series, nil)
}

var _ = strings.ToLower
