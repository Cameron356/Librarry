package dbimport

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
)

// FileNotFoundError signals a bad explicit source path (CLI exit 2).
type FileNotFoundError struct{ Path string }

func (e *FileNotFoundError) Error() string { return "file not found: " + e.Path }

// Options controls one db-import run.
type Options struct {
	Home          string
	Config        *config.Settings
	QueuePath     string
	StatePath     string
	WatchlistPath string
	SeriesMapPath string
	FromSSH       string
	KavitaDB      string
	KavitaSSH     string
	SkipKavita    bool
	DryRun        bool
	LibraryRoot   string
	LibraryID     int
}

type imp struct {
	ctx          context.Context
	conn         *sql.Conn
	now          string
	rep          *Report
	libraryRoot  string
	freshQueue   map[string]bool
	stateCreated map[string]bool
}

// Run imports queue/state/watchlist/series-map/kavita data into the opened DB.
func Run(ctx context.Context, db *store.DB, opts Options) (*Report, error) {
	cfg := opts.Config
	if cfg == nil {
		cfg = config.GetSettings()
	}
	home := opts.Home
	if home == "" {
		home = cfg.Home
	}
	rep := &Report{DBPath: db.Path, DryRun: opts.DryRun}
	if v, err := db.UserVersion(ctx); err == nil {
		rep.SchemaVersion = v
	}
	notes := []string{}
	addNote := func(format string, args ...any) {
		notes = append(notes, fmt.Sprintf(format, args...))
	}

	readLocal := func(explicit, defPath, label string) ([]byte, bool, error) {
		if explicit != "" {
			b, err := os.ReadFile(explicit)
			if err != nil {
				if os.IsNotExist(err) {
					return nil, false, &FileNotFoundError{explicit}
				}
				return nil, false, err
			}
			return b, true, nil
		}
		if defPath == "" {
			addNote("%s: not found, skipped", label)
			return nil, false, nil
		}
		b, err := os.ReadFile(defPath)
		if err != nil {
			if os.IsNotExist(err) {
				addNote("%s: not found (%s), skipped", label, defPath)
				return nil, false, nil
			}
			return nil, false, err
		}
		return b, true, nil
	}

	queueDefault := cfg.Queue
	if queueDefault == "" {
		queueDefault = path.Join(home, "queue.json")
	}
	stateDefault := cfg.State
	if stateDefault == "" {
		stateDefault = path.Join(home, "state.json")
	}
	watchDefault := path.Join(home, "watchlist.json")

	queueBytes, _, err := readLocal(opts.QueuePath, queueDefault, "queue.json")
	if err != nil {
		return nil, err
	}
	stateBytes, _, err := readLocal(opts.StatePath, stateDefault, "state.json")
	if err != nil {
		return nil, err
	}
	watchBytes, _, err := readLocal(opts.WatchlistPath, watchDefault, "watchlist.json")
	if err != nil {
		return nil, err
	}

	// series-map resolution
	var smBytes []byte
	if opts.SeriesMapPath != "" {
		p := opts.SeriesMapPath
		if strings.HasPrefix(p, "ssh:") {
			host, rpath, perr := parseHostPath(strings.TrimPrefix(p, "ssh:"))
			if perr != nil {
				return nil, &FileNotFoundError{Path: p}
			}
			b, rerr := runSSHCat(ctx, host, rpath)
			if rerr != nil {
				addNote("series-map: remote read failed (%v), skipped", rerr)
			} else {
				smBytes = b
			}
		} else {
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				if os.IsNotExist(rerr) {
					return nil, &FileNotFoundError{Path: p}
				}
				return nil, rerr
			}
			smBytes = b
		}
	} else if cfg.SeriesMap != "" {
		useSSH := cfg.Backend == "ssh" || opts.FromSSH != ""
		if useSSH {
			host := cfg.SSHHost
			if opts.FromSSH != "" {
				host = opts.FromSSH
			}
			if host == "" {
				addNote("series-map: ssh host not configured, skipped")
			} else {
				b, rerr := runSSHCat(ctx, host, cfg.SeriesMap)
				if rerr != nil {
					addNote("series-map: remote read failed (%v), skipped", rerr)
				} else {
					smBytes = b
				}
			}
		} else if b, rerr := os.ReadFile(cfg.SeriesMap); rerr == nil {
			smBytes = b
		} else {
			addNote("series-map: not found (%s), skipped", cfg.SeriesMap)
		}
	} else {
		addNote("series-map: not configured, skipped")
	}

	// library root
	libraryRoot := opts.LibraryRoot
	if libraryRoot == "" {
		if cfg.Backend == "ssh" && cfg.Library != "" {
			libraryRoot = cfg.Library
		} else {
			libraryRoot = cfg.LibraryDir
		}
	}
	if libraryRoot == "" {
		libraryRoot = path.Join(home, "library")
	}

	libID := opts.LibraryID
	if libID == 0 {
		if cfg.LibraryID != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(cfg.LibraryID)); err == nil {
				libID = n
			}
		}
	}
	if libID == 0 {
		libID = 1
	}

	// kavita resolution
	var kavitaData *KavitaData
	if opts.SkipKavita {
		// explicit skip; no note needed
	} else if opts.KavitaDB != "" {
		if _, serr := os.Stat(opts.KavitaDB); serr != nil {
			addNote("kavita import skipped (file not found: %s)", opts.KavitaDB)
		} else if kd, kerr := readKavitaLocal(opts.KavitaDB, int64(libID)); kerr != nil {
			addNote("kavita import skipped (%v)", kerr)
		} else {
			kavitaData = kd
		}
	} else if opts.KavitaSSH != "" {
		host, rpath, perr := parseHostPath(opts.KavitaSSH)
		if perr != nil {
			addNote("kavita import skipped (%v)", perr)
		} else if kd, kerr := readKavitaSSH(ctx, host, rpath, int64(libID)); kerr != nil {
			addNote("kavita import skipped (%v)", kerr)
		} else {
			kavitaData = kd
		}
	} else {
		addNote("kavita import skipped (no --kavita-db or --kavita-ssh)")
	}

	conn, err := db.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, err
	}
	finished := false
	defer func() {
		if !finished {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	im := &imp{
		ctx:          ctx,
		conn:         conn,
		now:          store.Now(),
		rep:          rep,
		libraryRoot:  strings.TrimRight(strings.ReplaceAll(libraryRoot, "\\", "/"), "/"),
		freshQueue:   map[string]bool{},
		stateCreated: map[string]bool{},
	}

	// a. watchlist
	if len(watchBytes) > 0 {
		if err := im.importWatchlist(watchBytes); err != nil {
			return nil, err
		}
	}
	// b. series-map
	if len(smBytes) > 0 {
		if err := im.importSeriesMap(smBytes); err != nil {
			return nil, err
		}
	}
	// c. queue.json
	if len(queueBytes) > 0 {
		if err := im.importQueue(queueBytes); err != nil {
			return nil, err
		}
	}
	// d. state.json
	if len(stateBytes) > 0 {
		if err := im.importState(stateBytes); err != nil {
			return nil, err
		}
	}
	// e. kavita
	if kavitaData != nil {
		if err := im.importKavita(kavitaData); err != nil {
			return nil, err
		}
	}

	if err := im.computeTotals(); err != nil {
		return nil, err
	}
	rep.Notes = append(notes, rep.Notes...)

	if opts.DryRun {
		if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
			return nil, err
		}
		finished = true
		return rep, nil
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return nil, err
	}
	finished = true
	return rep, nil
}

func (im *imp) computeTotals() error {
	count := func(table string) (int64, error) {
		var n int64
		err := im.conn.QueryRowContext(im.ctx, fmt.Sprintf(`SELECT COUNT(*) FROM "%s"`, table)).Scan(&n)
		return n, err
	}
	var err error
	if im.rep.Totals.Series, err = count("series"); err != nil {
		return err
	}
	if im.rep.Totals.Authors, err = count("authors"); err != nil {
		return err
	}
	if im.rep.Totals.Books, err = count("books"); err != nil {
		return err
	}
	if im.rep.Totals.Files, err = count("files"); err != nil {
		return err
	}
	if im.rep.Totals.Queue, err = count("queue"); err != nil {
		return err
	}
	if im.rep.Totals.History, err = count("history"); err != nil {
		return err
	}
	return nil
}

// ---- shared helpers ----

func unionSources(cur, add string) (string, bool) {
	list := []string{}
	if strings.TrimSpace(cur) != "" {
		_ = json.Unmarshal([]byte(cur), &list)
	}
	if add == "" {
		return cur, false
	}
	for _, s := range list {
		if s == add {
			return cur, false
		}
	}
	list = append(list, add)
	sort.Strings(list)
	dedup := list[:0]
	for i, s := range list {
		if i == 0 || s != list[i-1] {
			dedup = append(dedup, s)
		}
	}
	b, _ := json.Marshal(dedup)
	return string(b), true
}

func strAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func toIntPtr(v any) *int64 {
	switch t := v.(type) {
	case nil:
		return nil
	case int:
		n := int64(t)
		return &n
	case int64:
		n := t
		return &n
	case float64:
		n := int64(t)
		return &n
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return &n
		}
		if f, err := t.Float64(); err == nil {
			n := int64(f)
			return &n
		}
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return nil
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return &n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			n := int64(f)
			return &n
		}
	}
	return nil
}

func parseIndex(num string) *float64 {
	s := strings.TrimSpace(num)
	if s == "" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &f
}

func marshalJSONField(v any, def string) string {
	if v == nil {
		return def
	}
	b, err := json.Marshal(v)
	if err != nil {
		return def
	}
	return string(b)
}

func validateFormat(f string) string {
	f = strings.ToLower(strings.TrimSpace(f))
	if allowedFormats[f] {
		return f
	}
	return "other"
}

// ---- authors ----

func (im *imp) ensureAuthor(raw string) (int64, string, error) {
	name := store.NormalizeAuthor(raw)
	nn := store.NormName(name)
	var id int64
	err := im.conn.QueryRowContext(im.ctx, `SELECT id FROM authors WHERE name_norm = ?`, nn).Scan(&id)
	if err == nil {
		return id, name, nil
	}
	if err != sql.ErrNoRows {
		return 0, "", err
	}
	now := im.now
	res, err := im.conn.ExecContext(im.ctx,
		`INSERT INTO authors(name, name_norm, created_at, updated_at) VALUES(?,?,?,?)`,
		name, nn, now, now)
	if err != nil {
		return 0, "", err
	}
	id, err = res.LastInsertId()
	return id, name, err
}

// ---- series ----

type seriesRec struct {
	ID                int64
	Name              string
	NameNorm          string
	AuthorID          sql.NullInt64
	Author            string
	Monitored         int
	LastNum           sql.NullInt64
	MatchTokens       string
	Query             string
	Status            string
	MetaRef           string
	LibraryRelpath    string
	KavitaSeriesID    sql.NullInt64
	KavitaLibraryID   sql.NullInt64
	KavitaVolumeCount int
	Sources           string
	AddedAt           string
}

const seriesCols = `id, name, name_norm, author_id, author, monitored, last_num, match_tokens, query,
	status, meta_ref, library_relpath, kavita_series_id, kavita_library_id, kavita_volume_count, sources, added_at`

func scanSeries(row interface{ Scan(...any) error }) (*seriesRec, error) {
	s := &seriesRec{}
	err := row.Scan(&s.ID, &s.Name, &s.NameNorm, &s.AuthorID, &s.Author, &s.Monitored, &s.LastNum,
		&s.MatchTokens, &s.Query, &s.Status, &s.MetaRef, &s.LibraryRelpath,
		&s.KavitaSeriesID, &s.KavitaLibraryID, &s.KavitaVolumeCount, &s.Sources, &s.AddedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (im *imp) getSeriesByNorm(nn string) (*seriesRec, error) {
	row := im.conn.QueryRowContext(im.ctx, `SELECT `+seriesCols+` FROM series WHERE name_norm = ?`, nn)
	return scanSeries(row)
}

func (im *imp) getSeriesByID(id int64) (*seriesRec, error) {
	row := im.conn.QueryRowContext(im.ctx, `SELECT `+seriesCols+` FROM series WHERE id = ?`, id)
	return scanSeries(row)
}

func (im *imp) putSeries(s *seriesRec, created bool) error {
	if created {
		res, err := im.conn.ExecContext(im.ctx,
			`INSERT INTO series(name, name_norm, author_id, author, monitored, last_num, match_tokens, query,
			 status, meta_ref, library_relpath, kavita_series_id, kavita_library_id, kavita_volume_count,
			 sources, added_at, updated_at)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			s.Name, s.NameNorm, nullInt(s.AuthorID), s.Author, s.Monitored, nullInt(s.LastNum),
			s.MatchTokens, s.Query, s.Status, s.MetaRef, s.LibraryRelpath,
			nullInt(s.KavitaSeriesID), nullInt(s.KavitaLibraryID), s.KavitaVolumeCount,
			s.Sources, im.now, im.now)
		if err != nil {
			return err
		}
		s.ID, _ = res.LastInsertId()
		return nil
	}
	_, err := im.conn.ExecContext(im.ctx,
		`UPDATE series SET name=?, name_norm=?, author_id=?, author=?, monitored=?, last_num=?,
		 match_tokens=?, query=?, status=?, meta_ref=?, library_relpath=?, kavita_series_id=?,
		 kavita_library_id=?, kavita_volume_count=?, sources=?, updated_at=? WHERE id=?`,
		s.Name, s.NameNorm, nullInt(s.AuthorID), s.Author, s.Monitored, nullInt(s.LastNum),
		s.MatchTokens, s.Query, s.Status, s.MetaRef, s.LibraryRelpath,
		nullInt(s.KavitaSeriesID), nullInt(s.KavitaLibraryID), s.KavitaVolumeCount,
		s.Sources, im.now, s.ID)
	return err
}

func nullInt(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

// upsertSeries loads or creates the series and applies fn, persisting when changed.
func (im *imp) upsertSeries(name string, apply func(*seriesRec) bool) (int64, bool, bool, error) {
	name = strings.TrimSpace(name)
	nn := store.NormName(name)
	rec, err := im.getSeriesByNorm(nn)
	if err != nil {
		return 0, false, false, err
	}
	created := false
	if rec == nil {
		rec = &seriesRec{
			Name: name, NameNorm: nn, Monitored: 0, MatchTokens: "[]",
			Status: "continuing", Sources: "[]",
		}
		created = true
	}
	before := *rec
	changed := apply(rec)
	if created {
		if err := im.putSeries(rec, true); err != nil {
			return 0, false, false, err
		}
		return rec.ID, true, false, nil
	}
	// detect change even if apply returned false but fields differ
	changed = changed || seriesDiff(&before, rec)
	if changed {
		if err := im.putSeries(rec, false); err != nil {
			return 0, false, false, err
		}
	}
	return rec.ID, false, changed, nil
}

func seriesDiff(a, b *seriesRec) bool {
	return a.Name != b.Name || a.AuthorID != b.AuthorID || a.Author != b.Author ||
		a.Monitored != b.Monitored || a.LastNum != b.LastNum || a.MatchTokens != b.MatchTokens ||
		a.Query != b.Query || a.Status != b.Status || a.MetaRef != b.MetaRef ||
		a.LibraryRelpath != b.LibraryRelpath || a.KavitaSeriesID != b.KavitaSeriesID ||
		a.KavitaLibraryID != b.KavitaLibraryID || a.KavitaVolumeCount != b.KavitaVolumeCount ||
		a.Sources != b.Sources
}

// markBookImported flips a wanted/missing book to imported when a verified
// file is known to exist. Books already in another status are left alone.
func (im *imp) markBookImported(bookID int64) error {
	if bookID == 0 {
		return nil
	}
	_, err := im.conn.ExecContext(im.ctx,
		`UPDATE books SET status='imported', updated_at=? WHERE id=? AND status IN ('wanted','missing')`,
		im.now, bookID)
	return err
}

// ---- books ----

type bookRec struct {
	ID             int64
	SeriesID       sql.NullInt64
	SeriesIndex    sql.NullFloat64
	SeriesIndexRaw string
	Title          string
	TitleNorm      string
	AuthorID       sql.NullInt64
	Author         string
	Status         string
	Sources        string
}

func (im *imp) getBook(seriesID *int64, titleNorm string) (*bookRec, error) {
	var sid any
	if seriesID != nil {
		sid = *seriesID
	}
	row := im.conn.QueryRowContext(im.ctx,
		`SELECT id, series_id, series_index, series_index_raw, title, title_norm, author_id, author, status, sources
		 FROM books WHERE COALESCE(series_id,0) = COALESCE(?,0) AND title_norm = ?`, sid, titleNorm)
	b := &bookRec{}
	err := row.Scan(&b.ID, &b.SeriesID, &b.SeriesIndex, &b.SeriesIndexRaw, &b.Title, &b.TitleNorm,
		&b.AuthorID, &b.Author, &b.Status, &b.Sources)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (im *imp) upsertBook(seriesID *int64, title, authorRaw, numRaw string, index *float64, flag string) (int64, bool, bool, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return 0, false, false, nil
	}
	tn := store.TitleNorm(title)
	if tn == "" {
		tn = store.NormName(title)
	}
	rec, err := im.getBook(seriesID, tn)
	if err != nil {
		return 0, false, false, err
	}
	authorName := store.NormalizeAuthor(authorRaw)
	authorID, authorName, err := im.ensureAuthor(authorRaw)
	if err != nil {
		return 0, false, false, err
	}
	src, _ := unionSources("[]", flag)
	if rec == nil {
		res, err := im.conn.ExecContext(im.ctx,
			`INSERT INTO books(series_id, series_index, series_index_raw, title, title_norm, author_id, author,
			 status, monitored, sources, added_at, updated_at)
			 VALUES(?,?,?,?,?,?,?, 'wanted', 1, ?,?,?)`,
			nullIntPtr(seriesID), nullFloat(index), numRaw, title, tn, authorID, authorName, src, im.now, im.now)
		if err != nil {
			return 0, false, false, err
		}
		id, _ := res.LastInsertId()
		return id, true, false, nil
	}
	changed := false
	if numRaw != "" && rec.SeriesIndexRaw == "" {
		rec.SeriesIndexRaw = numRaw
		changed = true
	}
	if index != nil && !rec.SeriesIndex.Valid {
		rec.SeriesIndex = sql.NullFloat64{Float64: *index, Valid: true}
		changed = true
	}
	if rec.Title == "" && title != "" {
		rec.Title = title
		changed = true
	}
	if strings.TrimSpace(authorRaw) != "" && (rec.Author == "" || rec.Author == "Unknown Author") {
		if rec.Author != authorName {
			rec.Author = authorName
			changed = true
		}
		if !rec.AuthorID.Valid || rec.AuthorID.Int64 != authorID {
			rec.AuthorID = sql.NullInt64{Int64: authorID, Valid: true}
			changed = true
		}
	}
	if ns, ch := unionSources(rec.Sources, flag); ch {
		rec.Sources = ns
		changed = true
	}
	if changed {
		_, err := im.conn.ExecContext(im.ctx,
			`UPDATE books SET series_index=?, series_index_raw=?, title=?, title_norm=?, author_id=?, author=?,
			 sources=?, updated_at=? WHERE id=?`,
			nullFloatVal(rec.SeriesIndex), rec.SeriesIndexRaw, rec.Title, rec.TitleNorm,
			nullInt(rec.AuthorID), rec.Author, rec.Sources, im.now, rec.ID)
		if err != nil {
			return 0, false, false, err
		}
	}
	return rec.ID, false, changed, nil
}

func nullIntPtr(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullFloatVal(n sql.NullFloat64) any {
	if !n.Valid {
		return nil
	}
	return n.Float64
}

// ---- files ----

type fileRec struct {
	ID                int64
	BookID            int64
	Path              string
	Relpath           string
	Format            string
	Size              sql.NullInt64
	PageCount         sql.NullInt64
	MD5               string
	Source            string
	ExistsFlag        int
	Verified          int
	KavitaMediafileID sql.NullInt64
	KavitaPages       sql.NullInt64
}

func (im *imp) getFileByPath(p string) (*fileRec, error) {
	row := im.conn.QueryRowContext(im.ctx,
		`SELECT id, book_id, path, relpath, format, size, page_count, md5, source, exists_flag, verified,
		 kavita_mediafile_id, kavita_pages FROM files WHERE path = ?`, p)
	f := &fileRec{}
	err := row.Scan(&f.ID, &f.BookID, &f.Path, &f.Relpath, &f.Format, &f.Size, &f.PageCount,
		&f.MD5, &f.Source, &f.ExistsFlag, &f.Verified, &f.KavitaMediafileID, &f.KavitaPages)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (im *imp) upsertFile(bookID int64, p, relpath, format, source string, existsFlag, verified int,
	size, pageCount *int64, md5 string) (int64, bool, bool, error) {
	if strings.TrimSpace(p) == "" {
		return 0, false, false, nil
	}
	format = validateFormat(format)
	rec, err := im.getFileByPath(p)
	if err != nil {
		return 0, false, false, err
	}
	if rec == nil {
		res, err := im.conn.ExecContext(im.ctx,
			`INSERT INTO files(book_id, path, relpath, format, size, page_count, md5, source,
			 exists_flag, verified, added_at, updated_at)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			bookID, p, relpath, format, intPtrAny(size), intPtrAny(pageCount), md5, source,
			existsFlag, verified, im.now, im.now)
		if err != nil {
			return 0, false, false, err
		}
		id, _ := res.LastInsertId()
		return id, true, false, nil
	}
	changed := false
	if rec.BookID != bookID {
		rec.BookID = bookID
		changed = true
	}
	if relpath != "" && rec.Relpath != relpath {
		rec.Relpath = relpath
		changed = true
	}
	if rec.Format != format {
		rec.Format = format
		changed = true
	}
	if size != nil && (!rec.Size.Valid || rec.Size.Int64 != *size) {
		rec.Size = sql.NullInt64{Int64: *size, Valid: true}
		changed = true
	}
	if pageCount != nil && (!rec.PageCount.Valid || rec.PageCount.Int64 != *pageCount) {
		rec.PageCount = sql.NullInt64{Int64: *pageCount, Valid: true}
		changed = true
	}
	if md5 != "" && rec.MD5 != md5 {
		rec.MD5 = md5
		changed = true
	}
	if source != "" {
		if rec.Source == "" || (source == "queue" && rec.Source == "seriesmap") {
			if rec.Source != source {
				rec.Source = source
				changed = true
			}
		}
	}
	if existsFlag == 1 && rec.ExistsFlag == 0 {
		rec.ExistsFlag = 1
		changed = true
	}
	if verified == 1 && rec.Verified == 0 {
		rec.Verified = 1
		changed = true
	}
	if changed {
		_, err := im.conn.ExecContext(im.ctx,
			`UPDATE files SET book_id=?, relpath=?, format=?, size=?, page_count=?, md5=?, source=?,
			 exists_flag=?, verified=?, updated_at=? WHERE id=?`,
			rec.BookID, rec.Relpath, rec.Format, nullInt(rec.Size), nullInt(rec.PageCount),
			rec.MD5, rec.Source, rec.ExistsFlag, rec.Verified, im.now, rec.ID)
		if err != nil {
			return 0, false, false, err
		}
	}
	return rec.ID, false, changed, nil
}

func intPtrAny(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// ---- queue ----

type queueRec struct {
	ID                 int64
	BookID             sql.NullInt64
	SeriesID           sql.NullInt64
	Series             string
	Num                string
	Title              string
	Author             string
	Query              string
	ItemKey            string
	Status             string
	Stage              string
	FailedStage        string
	Verified           int
	Reason             string
	Source             string
	File               string
	Ext                string
	Size               sql.NullInt64
	Pages              sql.NullInt64
	MediaErrors        sql.NullInt64
	LocalPath          string
	LibraryPath        string
	KavitaSeriesID     sql.NullInt64
	KavitaVolumeID     sql.NullInt64
	Pick               string
	Queries            string
	Candidates         string
	MetadataEnrichment string
	UpdatedAt          string
}

const queueCols = `id, book_id, series_id, series, num, title, author, query, item_key, status, stage,
	failed_stage, verified, reason, source, file, ext, size, pages, mediaerrors, local_path, library_path,
	kavita_series_id, kavita_volume_id, pick, queries, candidates, metadata_enrichment, updated_at`

func scanQueue(row interface{ Scan(...any) error }) (*queueRec, error) {
	q := &queueRec{}
	err := row.Scan(&q.ID, &q.BookID, &q.SeriesID, &q.Series, &q.Num, &q.Title, &q.Author, &q.Query,
		&q.ItemKey, &q.Status, &q.Stage, &q.FailedStage, &q.Verified, &q.Reason, &q.Source, &q.File,
		&q.Ext, &q.Size, &q.Pages, &q.MediaErrors, &q.LocalPath, &q.LibraryPath,
		&q.KavitaSeriesID, &q.KavitaVolumeID, &q.Pick, &q.Queries, &q.Candidates, &q.MetadataEnrichment, &q.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return q, nil
}

func (im *imp) getQueueByKey(key string) (*queueRec, error) {
	row := im.conn.QueryRowContext(im.ctx, `SELECT `+queueCols+` FROM queue WHERE item_key = ?`, key)
	return scanQueue(row)
}

// ---- source importers ----

func decodeJSONArray(raw []byte) ([]map[string]any, error) {
	var list []map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&list); err != nil {
		return nil, err
	}
	return list, nil
}

func (im *imp) importWatchlist(raw []byte) error {
	entries, err := decodeJSONArray(raw)
	if err != nil {
		return fmt.Errorf("watchlist.json: %w", err)
	}
	b := &im.rep.Watchlist
	b.Read = len(entries)
	for _, m := range entries {
		seriesName := strings.TrimSpace(strAny(m["series"]))
		if seriesName == "" {
			continue
		}
		authorRaw := strAny(m["author"])
		authorID, authorName, err := im.ensureAuthor(authorRaw)
		if err != nil {
			return err
		}
		_, hasLast := m["last_num"]
		lastNum := toIntPtr(m["last_num"])
		_, hasMatch := m["match"]
		matchJSON := "[]"
		if hasMatch {
			mm := []string{}
			if arr, ok := m["match"].([]any); ok {
				for _, v := range arr {
					mm = append(mm, strAny(v))
				}
			}
			sort.Strings(mm)
			matchJSON = marshalJSONField(mm, "[]")
		}
		_, hasQuery := m["query"]
		query := strAny(m["query"])

		_, created, updated, err := im.upsertSeries(seriesName, func(s *seriesRec) bool {
			ch := false
			if s.Author != authorName || !s.AuthorID.Valid || s.AuthorID.Int64 != authorID {
				s.Author = authorName
				s.AuthorID = sql.NullInt64{Int64: authorID, Valid: true}
				ch = true
			}
			if s.Monitored != 1 {
				s.Monitored = 1
				ch = true
			}
			if hasLast && lastNum != nil {
				if !s.LastNum.Valid || *lastNum > s.LastNum.Int64 {
					s.LastNum = sql.NullInt64{Int64: *lastNum, Valid: true}
					ch = true
				}
			}
			if hasMatch && s.MatchTokens != matchJSON {
				s.MatchTokens = matchJSON
				ch = true
			}
			if hasQuery && s.Query != query {
				s.Query = query
				ch = true
			}
			if ns, c := unionSources(s.Sources, "watchlist"); c {
				s.Sources = ns
				ch = true
			}
			return ch
		})
		if err != nil {
			return err
		}
		if created {
			b.SeriesCreated++
		} else if updated {
			b.SeriesUpdated++
		}
	}
	return nil
}

func (im *imp) importSeriesMap(raw []byte) error {
	var entries []SeriesMapEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return fmt.Errorf("series-map.json: %w", err)
	}
	parsed := parseSeriesMap(entries, im.libraryRoot)
	b := &im.rep.SeriesMap
	b.Read = len(entries)
	mismatch := 0
	for _, p := range parsed {
		if p.Mismatch {
			mismatch++
		}
		authorID, authorName, err := im.ensureAuthor(p.Author)
		if err != nil {
			return err
		}
		seriesID, sCreated, sUpdated, err := im.upsertSeries(p.SeriesName, func(s *seriesRec) bool {
			ch := false
			if s.Author == "" {
				if s.Author != authorName || !s.AuthorID.Valid || s.AuthorID.Int64 != authorID {
					s.Author = authorName
					s.AuthorID = sql.NullInt64{Int64: authorID, Valid: true}
					ch = true
				}
			}
			if s.LibraryRelpath != p.Dst {
				s.LibraryRelpath = p.Dst
				ch = true
			}
			if ns, c := unionSources(s.Sources, "series-map"); c {
				s.Sources = ns
				ch = true
			}
			return ch
		})
		if err != nil {
			return err
		}
		if sCreated {
			b.SeriesCreated++
		} else if sUpdated {
			b.SeriesUpdated++
		}
		sid := seriesID
		bookID, bkCreated, bkUpdated, err := im.upsertBook(&sid, p.BookTitle, p.Author, p.NumRaw, p.SeriesIndex, "series-map")
		if err != nil {
			return err
		}
		if bkCreated {
			b.BooksCreated++
		} else if bkUpdated {
			b.BooksUpdated++
		}
		if bookID != 0 {
			// Series-map entries are files that already went through
			// verify+sweep: they are owned, verified files (exists_flag is
			// still set later by the Kavita match pass).
			_, fCreated, fUpdated, err := im.upsertFile(bookID, p.Path, p.Relpath, p.Format, "seriesmap", 0, 1, nil, nil, "")
			if err != nil {
				return err
			}
			if fCreated {
				b.FilesCreated++
			} else if fUpdated {
				b.FilesUpdated++
			}
			if err := im.markBookImported(bookID); err != nil {
				return err
			}
		}
	}
	if mismatch > 0 {
		im.rep.Notes = append(im.rep.Notes, fmt.Sprintf("series-map: %d entries have title_tokens/author_last mismatches", mismatch))
	}
	return nil
}

func (im *imp) importQueue(raw []byte) error {
	items, err := decodeJSONArray(raw)
	if err != nil {
		return fmt.Errorf("queue.json: %w", err)
	}
	b := &im.rep.Queue
	b.Read = len(items)
	for _, m := range items {
		series := strAny(m["series"])
		title := strAny(m["title"])
		if strings.TrimSpace(title) == "" {
			continue
		}
		num := strAny(m["num"])
		authorRaw := strAny(m["author"])
		query := strAny(m["query"])
		key := series + "|" + title

		var seriesID *int64
		if strings.TrimSpace(series) != "" {
			id, sCreated, sUpdated, err := im.upsertSeries(series, func(s *seriesRec) bool {
				ch := false
				if ns, c := unionSources(s.Sources, "queue"); c {
					s.Sources = ns
					ch = true
				}
				return ch
			})
			if err != nil {
				return err
			}
			_ = sCreated
			_ = sUpdated
			seriesID = &id
		}
		bookID, bkCreated, bkUpdated, err := im.upsertBook(seriesID, title, authorRaw, num, parseIndex(num), "queue")
		if err != nil {
			return err
		}
		if bkCreated {
			b.BooksCreated++
		} else if bkUpdated {
			b.BooksUpdated++
		}
		if bookID == 0 {
			continue
		}
		authorName := store.NormalizeAuthor(authorRaw)
		rec, err := im.getQueueByKey(key)
		if err != nil {
			return err
		}
		if rec == nil {
			_, err := im.conn.ExecContext(im.ctx,
				`INSERT INTO queue(book_id, series_id, series, num, title, author, query, item_key,
				 status, stage, verified, added_at, updated_at)
				 VALUES(?,?,?,?,?,?,?,?, 'pending', '', 0, ?, ?)`,
				bookID, nullIntPtr(seriesID), series, num, title, authorName, query, key, im.now, im.now)
			if err != nil {
				return err
			}
			b.QueueCreated++
			im.freshQueue[key] = true
			continue
		}
		changed := false
		if !rec.BookID.Valid || rec.BookID.Int64 != bookID {
			rec.BookID = sql.NullInt64{Int64: bookID, Valid: true}
			changed = true
		}
		if seriesID != nil && (!rec.SeriesID.Valid || rec.SeriesID.Int64 != *seriesID) {
			rec.SeriesID = sql.NullInt64{Int64: *seriesID, Valid: true}
			changed = true
		}
		if rec.Series != series {
			rec.Series = series
			changed = true
		}
		if rec.Num != num {
			rec.Num = num
			changed = true
		}
		if rec.Title != title {
			rec.Title = title
			changed = true
		}
		if rec.Author != authorName {
			rec.Author = authorName
			changed = true
		}
		if rec.Query != query {
			rec.Query = query
			changed = true
		}
		if changed {
			_, err := im.conn.ExecContext(im.ctx,
				`UPDATE queue SET book_id=?, series_id=?, series=?, num=?, title=?, author=?, query=? WHERE id=?`,
				nullInt(rec.BookID), nullInt(rec.SeriesID), rec.Series, rec.Num, rec.Title, rec.Author, rec.Query, rec.ID)
			if err != nil {
				return err
			}
			b.QueueUpdated++
		}
	}
	return nil
}

func parseStateTime(updated string, fallback string) (string, time.Time) {
	s := strings.TrimSpace(updated)
	if s != "" {
		if tt, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
			tt = tt.UTC()
			return tt.Format(store.TimeFormat), tt
		}
		if tt, err := time.Parse(time.RFC3339, s); err == nil {
			tt = tt.UTC()
			return tt.Format(store.TimeFormat), tt
		}
		if tt, err := time.Parse(store.TimeFormat, s); err == nil {
			tt = tt.UTC()
			return tt.Format(store.TimeFormat), tt
		}
	}
	tt, _ := time.Parse(store.TimeFormat, fallback)
	return fallback, tt.UTC()
}

func parseStoredTime(s string) time.Time {
	if tt, err := time.Parse(store.TimeFormat, s); err == nil {
		return tt.UTC()
	}
	if tt, err := time.Parse(time.RFC3339, s); err == nil {
		return tt.UTC()
	}
	return time.Time{}
}

func statusMap(stStatus, stage string) (qStatus, bStatus string, verified bool) {
	switch stStatus {
	case "downloaded":
		if stage == "verified" || stage == "imported" {
			return "completed", "imported", true
		}
		return "importing", "grabbed", false
	case "completed", "imported":
		return "completed", "imported", true
	case "failed":
		return "failed", "failed", false
	case "nopick":
		return "nopick", "missing", false
	case "missing":
		return "missing", "missing", false
	default:
		return "pending", "wanted", false
	}
}

func (im *imp) importState(raw []byte) error {
	var state map[string]map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&state); err != nil {
		return fmt.Errorf("state.json: %w", err)
	}
	b := &im.rep.State
	b.Read = len(state)
	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		val := state[key]
		if val == nil {
			val = map[string]any{}
		}
		rec, err := im.getQueueByKey(key)
		if err != nil {
			return err
		}
		seriesRaw, titleRaw := key, ""
		if i := strings.Index(key, "|"); i >= 0 {
			seriesRaw = key[:i]
			titleRaw = key[i+1:]
		}
		if rec == nil {
			// create series/book/queue row from the state key (state wins)
			var seriesID *int64
			if strings.TrimSpace(seriesRaw) != "" {
				id, _, _, err := im.upsertSeries(seriesRaw, func(s *seriesRec) bool {
					ch := false
					if ns, c := unionSources(s.Sources, "queue"); c {
						s.Sources = ns
						ch = true
					}
					return ch
				})
				if err != nil {
					return err
				}
				seriesID = &id
			}
			bookID, _, _, err := im.upsertBook(seriesID, titleRaw, "", "", nil, "queue")
			if err != nil {
				return err
			}
			updatedStr, _ := parseStateTime(strAny(val["updated"]), im.now)
			_, err = im.conn.ExecContext(im.ctx,
				`INSERT INTO queue(book_id, series_id, series, num, title, author, query, item_key,
				 status, stage, verified, added_at, updated_at)
				 VALUES(?,?,?,?,?,?,?,?, 'pending', '', 0, ?, ?)`,
				bookID, nullIntPtr(seriesID), seriesRaw, "", titleRaw, store.NormalizeAuthor(""), "", key, im.now, updatedStr)
			if err != nil {
				return err
			}
			b.QueueCreated++
			im.freshQueue[key] = true
			im.stateCreated[key] = true
			rec, err = im.getQueueByKey(key)
			if err != nil {
				return err
			}
			if rec == nil {
				continue
			}
		}
		updatedStr, updatedTime := parseStateTime(strAny(val["updated"]), im.now)
		apply := im.freshQueue[key]
		if !apply {
			rowTime := parseStoredTime(rec.UpdatedAt)
			apply = updatedTime.After(rowTime)
		}
		if !apply {
			continue
		}

		stStatus := strAny(val["status"])
		if stStatus == "" {
			stStatus = "pending"
		}
		stage := strAny(val["stage"])
		qStatus, bStatus, verified := statusMap(stStatus, stage)

		newReason := strAny(val["reason"])
		newSource := strAny(val["source"])
		newFile := strAny(val["file"])
		newExt := strAny(val["ext"])
		newLocal := strAny(val["local_path"])
		newLibrary := strAny(val["library_path"])
		newFailedStage := strAny(val["failed_stage"])
		newSize := toIntPtr(val["size"])
		newPages := toIntPtr(val["pages"])
		newMediaErrors := toIntPtr(val["mediaerrors"])
		newKSID := toIntPtr(val["kavita_series_id"])
		newKVID := toIntPtr(val["kavita_volume_id"])

		newPick := ""
		if pv, ok := val["pick"]; ok && pv != nil {
			newPick = marshalJSONField(pv, "")
		}
		newQueries := "[]"
		if qv, ok := val["queries"]; ok && qv != nil {
			newQueries = marshalJSONField(qv, "[]")
		}
		newCandidates := "[]"
		if cv, ok := val["candidates"]; ok && cv != nil {
			if arr, ok := cv.([]any); ok && len(arr) > 50 {
				cv = arr[:50]
			}
			newCandidates = marshalJSONField(cv, "[]")
		}
		newMetadata := ""
		if mv, ok := val["metadata_enrichment"]; ok && mv != nil {
			newMetadata = marshalJSONField(mv, "")
		}

		changed := false
		setStr := func(dst *string, v string) {
			if *dst != v {
				*dst = v
				changed = true
			}
		}
		setNullable := func(dst *sql.NullInt64, v *int64) {
			if v == nil {
				if dst.Valid {
					*dst = sql.NullInt64{}
					changed = true
				}
				return
			}
			if !dst.Valid || dst.Int64 != *v {
				*dst = sql.NullInt64{Int64: *v, Valid: true}
				changed = true
			}
		}
		oldVerified := rec.Verified
		setStr(&rec.Status, qStatus)
		setStr(&rec.Stage, stage)
		setStr(&rec.FailedStage, newFailedStage)
		setStr(&rec.Reason, newReason)
		setStr(&rec.Source, newSource)
		setStr(&rec.File, newFile)
		setStr(&rec.Ext, newExt)
		setStr(&rec.LocalPath, newLocal)
		setStr(&rec.LibraryPath, newLibrary)
		setStr(&rec.Pick, newPick)
		setStr(&rec.Queries, newQueries)
		setStr(&rec.Candidates, newCandidates)
		setStr(&rec.MetadataEnrichment, newMetadata)
		setNullable(&rec.Size, newSize)
		setNullable(&rec.Pages, newPages)
		setNullable(&rec.MediaErrors, newMediaErrors)
		setNullable(&rec.KavitaSeriesID, newKSID)
		setNullable(&rec.KavitaVolumeID, newKVID)
		if verified && rec.Verified == 0 {
			rec.Verified = 1
			changed = true
		}
		if rec.UpdatedAt != updatedStr {
			rec.UpdatedAt = updatedStr
			changed = true
		}
		_ = oldVerified
		if changed {
			_, err := im.conn.ExecContext(im.ctx,
				`UPDATE queue SET status=?, stage=?, failed_stage=?, verified=?, reason=?, source=?, file=?,
				 ext=?, size=?, pages=?, mediaerrors=?, local_path=?, library_path=?, kavita_series_id=?,
				 kavita_volume_id=?, pick=?, queries=?, candidates=?, metadata_enrichment=?, updated_at=?
				 WHERE id=?`,
				rec.Status, rec.Stage, rec.FailedStage, rec.Verified, rec.Reason, rec.Source, rec.File,
				rec.Ext, nullInt(rec.Size), nullInt(rec.Pages), nullInt(rec.MediaErrors), rec.LocalPath,
				rec.LibraryPath, nullInt(rec.KavitaSeriesID), nullInt(rec.KavitaVolumeID), rec.Pick,
				rec.Queries, rec.Candidates, rec.MetadataEnrichment, rec.UpdatedAt, rec.ID)
			if err != nil {
				return err
			}
			if !im.stateCreated[key] {
				b.QueueUpdated++
			}
		}

		// update book status (sticky imported when a verified file exists)
		if rec.BookID.Valid {
			if err := im.applyBookStatus(rec, bStatus); err != nil {
				return err
			}
			if verified {
				filePath := firstNonEmpty(newLibrary, newLocal, newFile)
				if filePath != "" {
					format := newExt
					if format == "" {
						format = "epub"
					}
					fid, created, updated, err := im.upsertFile(rec.BookID.Int64, filePath, "", format, "queue",
						1, 1, newSize, newPages, pickMD5(val["pick"]))
					if err != nil {
						return err
					}
					_ = fid
					if created {
						b.FilesCreated++
					} else if updated {
						b.FilesUpdated++
					}
					seeded, err := im.seedImportedHistory(rec, filePath, val["pick"], updatedStr)
					if err != nil {
						return err
					}
					if seeded {
						b.HistorySeeded++
					}
				}
			}
		}
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func pickMD5(v any) string {
	if m, ok := v.(map[string]any); ok {
		if s := strAny(m["md5"]); s != "" {
			return s
		}
	}
	return ""
}

func (im *imp) applyBookStatus(q *queueRec, target string) error {
	var hasVerified int
	err := im.conn.QueryRowContext(im.ctx,
		`SELECT COUNT(*) FROM files WHERE book_id = ? AND verified = 1`, q.BookID.Int64).Scan(&hasVerified)
	if err != nil {
		return err
	}
	if hasVerified > 0 {
		target = "imported"
	}
	var cur string
	err = im.conn.QueryRowContext(im.ctx, `SELECT status FROM books WHERE id = ?`, q.BookID.Int64).Scan(&cur)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if cur == "imported" && target != "imported" {
		// imported is sticky when a verified file exists
		return nil
	}
	if cur != target {
		_, err = im.conn.ExecContext(im.ctx, `UPDATE books SET status=?, updated_at=? WHERE id=?`,
			target, im.now, q.BookID.Int64)
		return err
	}
	return nil
}

func (im *imp) seedImportedHistory(q *queueRec, filePath string, pickAny any, occurredAt string) (bool, error) {
	var existing int64
	err := im.conn.QueryRowContext(im.ctx,
		`SELECT id FROM history WHERE book_id = ? AND event_type = 'imported'
		 AND COALESCE(json_extract(data, '$.origin'), '') = 'db-import'
		 AND json_extract(data, '$.path') = ? LIMIT 1`, q.BookID.Int64, filePath).Scan(&existing)
	if err == nil {
		return false, nil
	}
	if err != sql.ErrNoRows {
		return false, err
	}
	data := map[string]any{
		"seed":   "import",
		"origin": "db-import",
		"path":   filePath,
	}
	if md5 := pickMD5(pickAny); md5 != "" {
		data["md5"] = md5
	}
	dataJSON, _ := json.Marshal(data)
	_, err = im.conn.ExecContext(im.ctx,
		`INSERT INTO history(book_id, series_id, series, title, num, event_type, source, data, occurred_at, created_at)
		 VALUES(?,?,?,?,?, 'imported', ?, ?, ?, ?)`,
		q.BookID.Int64, nullInt(q.SeriesID), q.Series, q.Title, q.Num, q.Source,
		string(dataJSON), occurredAt, im.now)
	if err != nil {
		return false, err
	}
	return true, nil
}

// ---- kavita ----

func volumeNumberString(v KavitaVolume) string {
	return strings.TrimSpace(anyToStr(v.Number))
}

func maxVolumeLastNum(vols []KavitaVolume) *int64 {
	var best float64
	found := false
	for _, v := range vols {
		for _, s := range []string{volumeNumberString(v), strings.TrimSpace(v.Name)} {
			if s == "" {
				continue
			}
			f, err := strconv.ParseFloat(s, 64)
			if err != nil || f <= 0 {
				continue
			}
			if !found || f > best {
				best = f
				found = true
			}
		}
	}
	if !found {
		return nil
	}
	n := int64(math.Floor(best))
	return &n
}

func (im *imp) findFileForKavita(filePath, folderPath string) (*fileRec, error) {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return nil, nil
	}
	fileName := path.Base(filePath)
	folderBase := path.Base(strings.TrimRight(folderPath, "/"))
	queries := []struct {
		sql  string
		args []any
	}{
		{`SELECT id FROM files WHERE path = ? LIMIT 1`, []any{filePath}},
		{`SELECT id FROM files WHERE relpath <> '' AND ? LIKE '%/' || relpath LIMIT 1`, []any{filePath}},
		{`SELECT id FROM files WHERE path <> '' AND ? LIKE '%' || path LIMIT 1`, []any{filePath}},
	}
	if folderBase != "" && folderBase != "." && folderBase != "/" {
		queries = append(queries, struct {
			sql  string
			args []any
		}{`SELECT id FROM files WHERE relpath = ? LIMIT 1`, []any{folderBase + "/" + fileName}})
	}
	queries = append(queries, struct {
		sql  string
		args []any
	}{`SELECT id FROM files WHERE path LIKE '%/' || ? LIMIT 1`, []any{fileName}})
	for _, q := range queries {
		var id int64
		err := im.conn.QueryRowContext(im.ctx, q.sql, q.args...).Scan(&id)
		if err == nil {
			row := im.conn.QueryRowContext(im.ctx,
				`SELECT id, book_id, path, relpath, format, size, page_count, md5, source, exists_flag, verified,
				 kavita_mediafile_id, kavita_pages FROM files WHERE id = ?`, id)
			f := &fileRec{}
			if err := row.Scan(&f.ID, &f.BookID, &f.Path, &f.Relpath, &f.Format, &f.Size, &f.PageCount,
				&f.MD5, &f.Source, &f.ExistsFlag, &f.Verified, &f.KavitaMediafileID, &f.KavitaPages); err != nil {
				return nil, err
			}
			return f, nil
		}
		if err != sql.ErrNoRows {
			return nil, err
		}
	}
	return nil, nil
}

func (im *imp) importKavita(data *KavitaData) error {
	b := &im.rep.Kavita
	b.Read = len(data.Series)
	volsBySeries := map[int64][]KavitaVolume{}
	for _, v := range data.Volumes {
		volsBySeries[v.SeriesID] = append(volsBySeries[v.SeriesID], v)
	}
	volByID := map[int64]KavitaVolume{}
	for _, v := range data.Volumes {
		volByID[v.Id] = v
	}
	seriesByID := map[int64]KavitaSeries{}
	for _, s := range data.Series {
		seriesByID[s.Id] = s
	}

	// link/create series (iterate by Id so duplicate names resolve deterministically)
	sortedSeries := append([]KavitaSeries(nil), data.Series...)
	sort.Slice(sortedSeries, func(i, j int) bool { return sortedSeries[i].Id < sortedSeries[j].Id })
	seenNorm := map[string]bool{}
	processedSeriesIDs := map[int64]bool{}
	for _, ks := range sortedSeries {
		name := strings.TrimSpace(ks.Name)
		if name == "" {
			continue
		}
		norm := store.NormName(name)
		if seenNorm[norm] {
			continue
		}
		seenNorm[norm] = true
		processedSeriesIDs[ks.Id] = true
		vols := volsBySeries[ks.Id]
		volumeCount := len(vols)
		rec, err := im.getSeriesByNorm(norm)
		if err != nil {
			return err
		}
		if rec != nil {
			changed := false
			if !rec.KavitaSeriesID.Valid || rec.KavitaSeriesID.Int64 != ks.Id {
				rec.KavitaSeriesID = sql.NullInt64{Int64: ks.Id, Valid: true}
				changed = true
			}
			if !rec.KavitaLibraryID.Valid || rec.KavitaLibraryID.Int64 != ks.LibraryID {
				rec.KavitaLibraryID = sql.NullInt64{Int64: ks.LibraryID, Valid: true}
				changed = true
			}
			if rec.KavitaVolumeCount != volumeCount {
				rec.KavitaVolumeCount = volumeCount
				changed = true
			}
			if ns, c := unionSources(rec.Sources, "kavita"); c {
				rec.Sources = ns
				changed = true
			}
			if changed {
				if err := im.putSeries(rec, false); err != nil {
					return err
				}
				b.SeriesLinked++
			}
		} else {
			rec = &seriesRec{
				Name: name, NameNorm: norm, Monitored: 0,
				LastNum:     sql.NullInt64{Int64: 0, Valid: false},
				MatchTokens: "[]", Status: "continuing", Sources: `["kavita"]`,
				KavitaSeriesID:    sql.NullInt64{Int64: ks.Id, Valid: true},
				KavitaLibraryID:   sql.NullInt64{Int64: ks.LibraryID, Valid: true},
				KavitaVolumeCount: volumeCount,
			}
			if ln := maxVolumeLastNum(vols); ln != nil {
				rec.LastNum = sql.NullInt64{Int64: *ln, Valid: true}
			}
			if err := im.putSeries(rec, true); err != nil {
				return err
			}
			b.SeriesCreated++
		}
	}

	// link files
	volumeMatched := map[int64]bool{}
	for _, f := range data.Files {
		vol, ok := volByID[f.VolumeID]
		if !ok {
			continue
		}
		if _, ok := seriesByID[vol.SeriesID]; !ok {
			continue
		}
		if !processedSeriesIDs[vol.SeriesID] {
			continue
		}
		ks := seriesByID[vol.SeriesID]
		fileRec, err := im.findFileForKavita(f.FilePath, ks.FolderPath)
		if err != nil {
			return err
		}
		if fileRec == nil {
			continue
		}
		volumeMatched[vol.Id] = true
		changed := false
		if !fileRec.KavitaMediafileID.Valid || fileRec.KavitaMediafileID.Int64 != f.Id {
			fileRec.KavitaMediafileID = sql.NullInt64{Int64: f.Id, Valid: true}
			changed = true
		}
		if f.Pages != nil && (!fileRec.KavitaPages.Valid || fileRec.KavitaPages.Int64 != *f.Pages) {
			fileRec.KavitaPages = sql.NullInt64{Int64: *f.Pages, Valid: true}
			changed = true
		}
		if im.libraryRoot == "" || strings.HasPrefix(fileRec.Path, im.libraryRoot+"/") || fileRec.Path == im.libraryRoot {
			if fileRec.ExistsFlag == 0 {
				fileRec.ExistsFlag = 1
				changed = true
			}
		}
		// A Kavita-matched media file is proof the file exists on disk: mark
		// it verified and its book imported.
		if fileRec.Verified == 0 {
			fileRec.Verified = 1
			changed = true
		}
		if changed {
			_, err := im.conn.ExecContext(im.ctx,
				`UPDATE files SET kavita_mediafile_id=?, kavita_pages=?, exists_flag=?, verified=?, updated_at=? WHERE id=?`,
				nullInt(fileRec.KavitaMediafileID), nullInt(fileRec.KavitaPages), fileRec.ExistsFlag, fileRec.Verified, im.now, fileRec.ID)
			if err != nil {
				return err
			}
			b.FilesMatched++
		}
		if err := im.markBookImported(fileRec.BookID); err != nil {
			return err
		}
	}

	// unmatched volumes among selected series
	unmatched := 0
	for _, ks := range data.Series {
		for _, v := range volsBySeries[ks.Id] {
			if !volumeMatched[v.Id] {
				unmatched++
			}
		}
	}
	b.UnmatchedVolumes = unmatched
	return nil
}
