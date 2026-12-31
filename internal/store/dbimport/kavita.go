package dbimport

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/Cameron356/librarry/internal/store"
)

// KavitaSeries mirrors one row of Kavita's Series table.
type KavitaSeries struct {
	Id               int64  `json:"id"`
	Name             string `json:"name"`
	FolderPath       string `json:"folder_path"`
	LibraryID        int64  `json:"library_id"`
	Pages            *int64 `json:"pages"`
	CoverImageFileID *int64 `json:"cover_image_file_id"`
}

// KavitaVolume mirrors one row of Kavita's Volume table.
type KavitaVolume struct {
	Id       int64  `json:"id"`
	SeriesID int64  `json:"series_id"`
	Name     string `json:"name"`
	Number   any    `json:"number"`
	Pages    *int64 `json:"pages"`
}

// KavitaFile mirrors one MangaFile row joined with its Chapter/Volume.
type KavitaFile struct {
	Id       int64  `json:"id"`
	FilePath string `json:"file_path"`
	Format   any    `json:"format"`
	Pages    *int64 `json:"pages"`
	VolumeID int64  `json:"volume_id"`
}

// KavitaData is the read-only snapshot fetched from Kavita's sqlite DB.
type KavitaData struct {
	Series  []KavitaSeries `json:"series"`
	Volumes []KavitaVolume `json:"volumes"`
	Files   []KavitaFile   `json:"files"`
}

func nullableInt64(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func anyToStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return fmt.Sprintf("%v", t)
	}
}

func readKavitaLocal(path string, libraryID int64) (*KavitaData, error) {
	d, err := store.OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer d.CloseReadOnly()
	out := &KavitaData{}
	rows, err := d.Query(`SELECT Id, Name, FolderPath, LibraryId, Pages, CoverImageFileId FROM Series WHERE LibraryId = ?`, libraryID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var s KavitaSeries
		var name, folder sql.NullString
		var pages, cover sql.NullInt64
		if err := rows.Scan(&s.Id, &name, &folder, &s.LibraryID, &pages, &cover); err != nil {
			rows.Close()
			return nil, err
		}
		s.Name = name.String
		s.FolderPath = folder.String
		s.Pages = nullableInt64(pages)
		s.CoverImageFileID = nullableInt64(cover)
		out.Series = append(out.Series, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	vrows, err := d.Query(`SELECT Id, SeriesId, Name, Number, Pages FROM Volume`)
	if err != nil {
		return nil, err
	}
	for vrows.Next() {
		var v KavitaVolume
		var name sql.NullString
		var number any
		var pages sql.NullInt64
		if err := vrows.Scan(&v.Id, &v.SeriesID, &name, &number, &pages); err != nil {
			vrows.Close()
			return nil, err
		}
		v.Name = name.String
		v.Number = number
		v.Pages = nullableInt64(pages)
		out.Volumes = append(out.Volumes, v)
	}
	if err := vrows.Err(); err != nil {
		vrows.Close()
		return nil, err
	}
	vrows.Close()

	frows, err := d.Query(`SELECT MF.Id, MF.FilePath, MF.Format, MF.Pages, C.VolumeId
		FROM MangaFile MF JOIN Chapter C ON C.Id = MF.ChapterId`)
	if err != nil {
		return nil, err
	}
	for frows.Next() {
		var f KavitaFile
		var filePath sql.NullString
		var format any
		var pages sql.NullInt64
		if err := frows.Scan(&f.Id, &filePath, &format, &pages, &f.VolumeID); err != nil {
			frows.Close()
			return nil, err
		}
		f.FilePath = filePath.String
		f.Format = format
		f.Pages = nullableInt64(pages)
		out.Files = append(out.Files, f)
	}
	if err := frows.Err(); err != nil {
		frows.Close()
		return nil, err
	}
	frows.Close()
	return out, nil
}

const kavitaRemoteScript = `import base64, json, sqlite3
a = json.loads(base64.b64decode("%s").decode("utf-8"))
c = sqlite3.connect("file:%s?mode=ro" %% a["db"], uri=True)
series = []
for r in c.execute("SELECT Id, Name, FolderPath, LibraryId, Pages, CoverImageFileId FROM Series WHERE LibraryId = ?", (a["library_id"],)):
    series.append({"id": r[0], "name": r[1], "folder_path": r[2], "library_id": r[3], "pages": r[4], "cover_image_file_id": r[5]})
volumes = []
for r in c.execute("SELECT Id, SeriesId, Name, Number, Pages FROM Volume"):
    volumes.append({"id": r[0], "series_id": r[1], "name": r[2], "number": r[3], "pages": r[4]})
files = []
for r in c.execute("SELECT MF.Id, MF.FilePath, MF.Format, MF.Pages, C.VolumeId FROM MangaFile MF JOIN Chapter C ON C.Id = MF.ChapterId"):
    files.append({"id": r[0], "file_path": r[1], "format": r[2], "pages": r[3], "volume_id": r[4]})
print(json.dumps({"series": series, "volumes": volumes, "files": files}))
`

func readKavitaSSH(ctx context.Context, host, dbPath string, libraryID int64) (*KavitaData, error) {
	// The remote host may lack a sqlite3 CLI; use python3 sqlite3 with a read-only URI.
	args, _ := json.Marshal(map[string]any{"db": dbPath, "library_id": libraryID})
	b64 := base64.StdEncoding.EncodeToString(args)
	script := fmt.Sprintf(kavitaRemoteScript, b64, "%s")
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", host, "python3 -")
	cmd.Stdin = strings.NewReader(script)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("%s", msg)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) == 0 {
		return nil, fmt.Errorf("empty response")
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	var data KavitaData
	if err := json.Unmarshal([]byte(last), &data); err != nil {
		return nil, fmt.Errorf("non-JSON response from Kavita read: %v", err)
	}
	return &data, nil
}

func parseHostPath(spec string) (host, path string, err error) {
	i := strings.Index(spec, ":")
	if i <= 0 || i == len(spec)-1 {
		return "", "", fmt.Errorf("expected HOST:PATH, got %q", spec)
	}
	return spec[:i], spec[i+1:], nil
}

func runSSHCat(ctx context.Context, host, remotePath string) ([]byte, error) {
	q := "'" + strings.ReplaceAll(remotePath, "'", `'"'"'`) + "'"
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", host, "cat "+q)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return out.Bytes(), nil
}
