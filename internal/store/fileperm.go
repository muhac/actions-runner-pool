package store

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// dbFileMode keeps the database to its owner: app_config stores the
// App's private key and webhook secret in the clear.
const dbFileMode fs.FileMode = 0o600

var chmod = os.Chmod

// restrictDBFiles makes the database file owner-only before sqlite
// opens it. sqlite gives the -wal, -shm and -journal files it creates
// the mode of the main file, so getting that one right first covers
// them; the explicit chmod is for files left behind by an older release
// or a crash.
func restrictDBFiles(dsn string) error {
	path, create, ok := dsnFile(dsn)
	if !ok {
		return nil
	}
	if create {
		// A zero-length file is a new database to sqlite. Creating it
		// here means it never exists with a wider mode.
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, dbFileMode)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	var errs []error
	for _, p := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if err := chmod(p, dbFileMode); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// dsnFile extracts the on-disk path from a modernc.org/sqlite DSN, and
// whether sqlite would create the file if it is missing. ok is false
// for in-memory databases and for DSNs it cannot place on the local
// filesystem; those are left exactly as they were.
func dsnFile(dsn string) (path string, create, ok bool) {
	path, query, _ := strings.Cut(dsn, "?")
	params, err := url.ParseQuery(query)
	if err != nil || params.Has("vfs") {
		return "", false, false
	}
	create = true
	switch params.Get("mode") {
	case "memory":
		return "", false, false
	case "ro", "rw":
		create = false
	}
	if sqliteURIBool(params.Get("immutable")) {
		create = false
	}

	// Only "file:" DSNs are URIs to sqlite; a bare path is used as is.
	if rest, isURI := strings.CutPrefix(path, "file:"); isURI {
		if after, hasAuthority := strings.CutPrefix(rest, "//"); hasAuthority {
			host, p, found := strings.Cut(after, "/")
			if !found || (host != "" && host != "localhost") {
				return "", false, false
			}
			rest = "/" + p
		}
		if rest, err = url.PathUnescape(rest); err != nil {
			return "", false, false
		}
		path = rest
	}
	if path == "" || path == ":memory:" {
		return "", false, false
	}
	return path, create, true
}

// sqliteURIBool reads a URI parameter the way sqlite3_uri_boolean does.
func sqliteURIBool(v string) bool {
	switch strings.ToLower(v) {
	case "on", "yes", "true":
		return true
	}
	n, err := strconv.Atoi(v)
	return err == nil && n != 0
}
