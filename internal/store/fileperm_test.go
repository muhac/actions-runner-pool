package store

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func skipWithoutUnixModes(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not meaningful on windows")
	}
}

func fileMode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", filepath.Base(path), err)
	}
	return fi.Mode().Perm()
}

// The database holds the App's private key in the clear, and the WAL
// holds whatever was written last, so none of the three may be readable
// by other local users.
func TestOpenSQLite_NewDatabaseIsOwnerOnly(t *testing.T) {
	skipWithoutUnixModes(t)
	db := filepath.Join(t.TempDir(), "gharp.db")

	s, err := OpenSQLite("file:" + db + "?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.GetOrCreateInstanceID(context.Background()); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{db, db + "-wal", db + "-shm"} {
		if got := fileMode(t, p); got != 0o600 {
			t.Errorf("%s mode = %v, want -rw-------", filepath.Base(p), got)
		}
	}
}

// An instance upgraded from a release that created the file 0644, and
// last stopped by a crash, so the companion files are still on disk.
func TestOpenSQLite_TightensAnExistingDatabase(t *testing.T) {
	skipWithoutUnixModes(t)
	db := filepath.Join(t.TempDir(), "gharp.db")

	s, err := OpenSQLite("file:" + db)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	id, err := s.GetOrCreateInstanceID(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	files := []string{db, db + "-wal", db + "-shm"}
	for _, p := range files[1:] {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range files {
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s, err = OpenSQLite("file:" + db)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	for _, p := range files {
		if got := fileMode(t, p); got != 0o600 {
			t.Errorf("%s mode = %v, want -rw-------", filepath.Base(p), got)
		}
	}
	if got, err := s.GetOrCreateInstanceID(context.Background()); err != nil || got != id {
		t.Errorf("stored data did not survive: id=%q err=%v, want %q", got, err, id)
	}
}

func TestOpenSQLite_MemoryDSNCreatesNoFile(t *testing.T) {
	for _, dsn := range []string{":memory:", "file::memory:?cache=shared", "file:scratch?mode=memory"} {
		t.Run(dsn, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)

			s, err := OpenSQLite(dsn)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			_ = s.Close()

			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("an in-memory database left %q on disk", entries[0].Name())
			}
		})
	}
}

// sqlite refuses to open these when the file is missing. Pre-creating
// it would hide that: mode=rw would start on an empty database.
func TestOpenSQLite_DoesNotCreateWhatSQLiteWouldNot(t *testing.T) {
	for _, param := range []string{"mode=rw", "mode=ro", "immutable=1"} {
		t.Run(param, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "missing.db")

			s, err := OpenSQLite("file:" + db + "?" + param)
			if err == nil {
				_ = s.Close()
				t.Fatal("opened a database that does not exist")
			}
			if _, err := os.Stat(db); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a file was left behind (stat err = %v)", err)
			}
		})
	}
}

// Tidying permissions must not be able to stop the scheduler: a file
// gharp can open but does not own still gets used.
func TestOpenSQLite_ContinuesWhenChmodFails(t *testing.T) {
	denied := errors.New("operation not permitted")
	prevChmod := chmod
	chmod = func(string, fs.FileMode) error { return denied }
	t.Cleanup(func() { chmod = prevChmod })

	var logged bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	s, err := OpenSQLite("file:" + filepath.Join(t.TempDir(), "gharp.db"))
	if err != nil {
		t.Fatalf("open failed over a chmod error: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.GetOrCreateInstanceID(context.Background()); err != nil {
		t.Fatalf("store is not usable: %v", err)
	}

	got := logged.String()
	if !strings.Contains(got, "level=WARN") || !strings.Contains(got, denied.Error()) {
		t.Errorf("no warning about the failed chmod in %q", got)
	}
}

func TestDSNFile(t *testing.T) {
	tests := []struct {
		dsn    string
		path   string
		create bool
		ok     bool
	}{
		{"file:/data/gharp.db?_pragma=journal_mode(WAL)", "/data/gharp.db", true, true},
		{"file:gharp.db?_pragma=journal_mode(WAL)", "gharp.db", true, true},
		{"file:gharp.db", "gharp.db", true, true},
		{"file:///data/gharp.db", "/data/gharp.db", true, true},
		{"file://localhost/data/gharp.db", "/data/gharp.db", true, true},
		{"file:/data/my%20db.sqlite", "/data/my db.sqlite", true, true},
		{"/data/gharp.db", "/data/gharp.db", true, true},
		{"gharp.db?_pragma=busy_timeout(1)", "gharp.db", true, true},
		{"/data/my%20db.sqlite", "/data/my%20db.sqlite", true, true},
		{"file:/data/gharp.db?mode=rwc", "/data/gharp.db", true, true},
		// SQLite refuses to create these; an empty file would turn that
		// refusal into a silently fresh database.
		{"file:/data/gharp.db?mode=rw", "/data/gharp.db", false, true},
		{"file:/data/gharp.db?mode=ro", "/data/gharp.db", false, true},
		{"file:/data/gharp.db?immutable=1", "/data/gharp.db", false, true},
		{"file:/data/gharp.db?immutable=TRUE", "/data/gharp.db", false, true},
		{"file:/data/gharp.db?immutable=0", "/data/gharp.db", true, true},
		{"file:/data/gharp.db?immutable=off", "/data/gharp.db", true, true},

		{":memory:", "", false, false},
		{"file::memory:", "", false, false},
		{"file::memory:?cache=shared", "", false, false},
		{"file:scratch?mode=memory&cache=shared", "", false, false},
		{"file:/data/gharp.db?vfs=memdb", "", false, false},
		{"file://otherhost/data/gharp.db", "", false, false},
		{"file:", "", false, false},
		{"", "", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.dsn, func(t *testing.T) {
			path, create, ok := dsnFile(tt.dsn)
			if path != tt.path || create != tt.create || ok != tt.ok {
				t.Errorf("dsnFile = (%q, %v, %v), want (%q, %v, %v)", path, create, ok, tt.path, tt.create, tt.ok)
			}
		})
	}
}
