package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestRepairReconcilesLegacyImportData(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, filepath.Join(t.TempDir(), "librarry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Four books: owned w/ exists_flag=1 file, owned w/ kavita match,
	// wanted w/ unverified file that must stay unverified, and wanted w/ a
	// verified file already (to exercise the books step alone).
	for _, stmt := range []string{
		`INSERT INTO books(id,title,title_norm,status,monitored) VALUES(1,'A','a','wanted',1)`,
		`INSERT INTO books(id,title,title_norm,status,monitored) VALUES(2,'B','b','wanted',1)`,
		`INSERT INTO books(id,title,title_norm,status,monitored) VALUES(3,'C','c','wanted',1)`,
		`INSERT INTO books(id,title,title_norm,status,monitored) VALUES(4,'D','d','wanted',1)`,
		`INSERT INTO books(id,title,title_norm,status,monitored) VALUES(5,'E','e','missing',1)`,
		`INSERT INTO files(book_id,path,format,exists_flag,verified) VALUES(1,'/a.epub','epub',1,0)`,
		`INSERT INTO files(book_id,path,format,exists_flag,verified,kavita_mediafile_id) VALUES(2,'/b.epub','epub',0,0,900)`,
		`INSERT INTO files(book_id,path,format,exists_flag,verified) VALUES(3,'/c.epub','epub',0,0)`,
		`INSERT INTO files(book_id,path,format,exists_flag,verified) VALUES(4,'/d.epub','epub',1,1)`,
		`INSERT INTO files(book_id,path,format,exists_flag,verified) VALUES(5,'/e.epub','epub',0,0)`,
	} {
		if _, err := d.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	// Dry run reports changes but rolls them back.
	rep, err := Repair(ctx, d, RepairOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun || rep.FilesVerified != 2 || rep.BooksImported != 3 {
		t.Fatalf("dry-run report = %+v", rep)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM files WHERE verified = 1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("dry-run changed files: verified=%d", n)
	}

	// Real run.
	rep, err = Repair(ctx, d, RepairOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.FilesVerified != 2 || rep.BooksImported != 3 {
		t.Fatalf("report = %+v", rep)
	}
	wantStatus := map[int64]string{1: "imported", 2: "imported", 3: "wanted", 4: "imported", 5: "missing"}
	for id, want := range wantStatus {
		var got string
		if err := d.QueryRowContext(ctx, `SELECT status FROM books WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("book %d status=%q want %q", id, got, want)
		}
	}
	var bVerified, cVerified int
	_ = d.QueryRowContext(ctx, `SELECT verified FROM files WHERE book_id=2`).Scan(&bVerified)
	_ = d.QueryRowContext(ctx, `SELECT verified FROM files WHERE book_id=3`).Scan(&cVerified)
	if bVerified != 1 || cVerified != 0 {
		t.Errorf("file verified: b=%d c=%d want 1/0", bVerified, cVerified)
	}

	// Idempotent: second run is a clean no-op.
	rep, err = Repair(ctx, d, RepairOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.FilesVerified != 0 || rep.BooksImported != 0 {
		t.Fatalf("second run not clean: %+v", rep)
	}
	if got := rep.Text(); got == "" || rep.JSON() == "" {
		t.Fatal("empty report rendering")
	}
}
