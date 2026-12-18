package store

import (
	"os"
	"path/filepath"
	"strings"
)

// Build paths are stored relative to the data folder (the folder holding the database file), so moving the
// data folder moves the builds with it. Callers always see absolute paths.

// looksAbsolute also recognises Windows and rooted paths when running elsewhere, because rows written on
// another machine or by an older version can hold either style.
func looksAbsolute(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "/") {
		return true
	}
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// splitSegments splits on both slash styles, dropping empty parts.
func splitSegments(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' })
}

// relativeBuildPath turns p into a path relative to dir when it lies inside dir, else returns it unchanged.
func (s *Store) relativeBuildPath(p string) string {
	if p == "" || !looksAbsolute(p) {
		return p
	}
	rel, err := filepath.Rel(s.dir, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || looksAbsolute(rel) {
		return p
	}
	return rel
}

// absoluteBuildPath resolves a stored path under the data folder; absolute paths pass through.
func (s *Store) absoluteBuildPath(p string) string {
	if p == "" || looksAbsolute(p) {
		return p
	}
	return filepath.Join(append([]string{s.dir}, splitSegments(p)...)...)
}

// fromBuildsSegment returns the part of an absolute path from its last segment named "builds" onwards, or
// "" when there is none.
func fromBuildsSegment(p string) string {
	segs := splitSegments(p)
	for i := len(segs) - 1; i >= 0; i-- {
		if strings.EqualFold(segs[i], "builds") {
			return filepath.Join(segs[i:]...)
		}
	}
	return ""
}

// fixBuildPaths makes every stored build path relative where it can. A path outside the data folder that
// has a "builds" segment is assumed to come from a data folder that has since moved. Safe to run repeatedly.
func (s *Store) fixBuildPaths() error {
	rows, err := s.db.Query(`SELECT id, path FROM builds`)
	if err != nil {
		return err
	}
	type change struct {
		id   int64
		path string
	}
	var changes []change
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			rows.Close()
			return err
		}
		if !looksAbsolute(p) {
			continue
		}
		np := s.relativeBuildPath(p)
		if np == p {
			if _, err := os.Stat(p); err == nil {
				continue // the build is still where the row says: it did not move, so leave it
			}
			np = fromBuildsSegment(p)
		}
		if np != "" && np != p {
			changes = append(changes, change{id, np})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close() // one connection only: finish reading before writing
	for _, c := range changes {
		if _, err := s.db.Exec(`UPDATE builds SET path=? WHERE id=?`, c.path, c.id); err != nil {
			return err
		}
	}
	return nil
}
