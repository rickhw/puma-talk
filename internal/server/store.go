package server

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	_ "github.com/mattn/go-sqlite3"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Object = map[string]any

var videoID = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
var slugID = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
var categories = []string{"人物與成長", "政治與公共事務", "社會與生活", "國際與安全", "文化與閱讀"}

func now() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z") }
func future(d time.Duration) string {
	return time.Now().UTC().Add(d).Format("2006-01-02T15:04:05.000000000Z")
}
func secret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func encoded(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
func obj(v any) Object {
	if o, ok := v.(map[string]any); ok {
		return o
	}
	return Object{}
}
func str(v any) string  { s, _ := v.(string); return s }
func num(v any) float64 { n, _ := v.(float64); return n }
func list(v any) []any  { a, _ := v.([]any); return a }
func readJSON(p string, v any) error {
	b, e := os.ReadFile(p)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}

type Store struct {
	DB  *sql.DB
	Dir string
	mu  sync.Mutex
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(abs, "library.sqlite3"))+"?_journal_mode=WAL&_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{DB: db, Dir: abs}
	_, err = db.Exec(`
 CREATE TABLE IF NOT EXISTS schema_version(version INTEGER PRIMARY KEY); INSERT OR IGNORE INTO schema_version VALUES(1);
 CREATE TABLE IF NOT EXISTS videos(id TEXT PRIMARY KEY,slug TEXT UNIQUE,status TEXT NOT NULL,stage TEXT NOT NULL DEFAULT '',progress INTEGER NOT NULL DEFAULT 0,error TEXT,document TEXT NOT NULL DEFAULT '{}',source_hash TEXT,created TEXT NOT NULL,updated TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS resources(name TEXT PRIMARY KEY,document TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS sessions(token TEXT PRIMARY KEY,email TEXT NOT NULL,csrf TEXT NOT NULL,expires TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS nodes(id TEXT PRIMARY KEY,name TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1,token TEXT UNIQUE,code TEXT,code_expires TEXT,last_seen TEXT,capabilities TEXT NOT NULL DEFAULT '{}',desired INTEGER NOT NULL DEFAULT 0,applied INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS jobs(id TEXT PRIMARY KEY,video TEXT NOT NULL REFERENCES videos(id),node TEXT NOT NULL REFERENCES nodes(id),lease TEXT NOT NULL,expires TEXT NOT NULL,status TEXT NOT NULL,created TEXT NOT NULL,finished TEXT,result TEXT NOT NULL DEFAULT '{}');
 CREATE UNIQUE INDEX IF NOT EXISTS one_job_video ON jobs(video) WHERE status='running'; CREATE UNIQUE INDEX IF NOT EXISTS one_job_node ON jobs(node) WHERE status='running';
 CREATE TABLE IF NOT EXISTS artifacts(job TEXT NOT NULL REFERENCES jobs(id),path TEXT NOT NULL,bytes INTEGER NOT NULL,sha256 TEXT NOT NULL,PRIMARY KEY(job,path));
 CREATE TABLE IF NOT EXISTS model_commands(node TEXT NOT NULL REFERENCES nodes(id),version INTEGER NOT NULL,status TEXT NOT NULL,configuration TEXT NOT NULL,detail TEXT NOT NULL DEFAULT '',requested_by TEXT NOT NULL,created TEXT NOT NULL,updated TEXT NOT NULL,PRIMARY KEY(node,version));
 CREATE TABLE IF NOT EXISTS channels(id TEXT PRIMARY KEY,url TEXT NOT NULL UNIQUE,document TEXT NOT NULL,next_scan TEXT NOT NULL,last_slot TEXT NOT NULL DEFAULT '');
 CREATE TABLE IF NOT EXISTS scans(id TEXT PRIMARY KEY,channel TEXT,status TEXT NOT NULL,started TEXT NOT NULL,finished TEXT,result TEXT NOT NULL DEFAULT '{}');
 `)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err = os.Chmod(filepath.Join(abs, "library.sqlite3"), 0600); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error { return s.DB.Close() }
func (s *Store) record(id string) (Object, error) {
	var doc, status, stage, updated string
	var progress int
	var failure sql.NullString
	err := s.DB.QueryRow("SELECT document,status,stage,progress,error,updated FROM videos WHERE id=? OR slug=?", id, id).Scan(&doc, &status, &stage, &progress, &failure, &updated)
	if err != nil {
		return nil, err
	}
	v := Object{}
	if err = json.Unmarshal([]byte(doc), &v); err != nil {
		return nil, err
	}
	v["status"] = status
	v["stage"] = stage
	v["progress"] = progress
	v["error"] = nil
	if failure.Valid {
		v["error"] = failure.String
	}
	v["updated"] = updated
	return v, nil
}
func (s *Store) records() ([]Object, error) {
	rows, err := s.DB.Query("SELECT id FROM videos ORDER BY created DESC,id")
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := []Object{}
	for _, id := range ids {
		v, e := s.record(id)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, nil
}
func (s *Store) queue(id string) error {
	_, e := s.DB.Exec("INSERT OR IGNORE INTO videos(id,status,stage,document,created,updated) VALUES(?,'queued','等待分析節點',?,?,?)", id, encoded(Object{"id": id, "title": id, "transcript": []any{}, "keywords": []any{}}), now(), now())
	return e
}

// Import is explicit and transactional. Runtime/worker records are never overwritten.
// The original six documents are also archived byte-for-byte for authenticated downloads.
func (s *Store) Import(source string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var index struct {
		Format     string                      `json:"format"`
		Interviews []struct{ ID, Slug string } `json:"interviews"`
	}
	if err := readJSON(filepath.Join(source, "index.json"), &index); err != nil {
		return 0, err
	}
	if index.Format != "per-interview-v1" {
		return 0, fmt.Errorf("unsupported archive format")
	}
	type entry struct {
		id, slug, hash string
		doc            Object
		files          map[string][]byte
	}
	entries := []entry{}
	seen := map[string]bool{}
	for _, row := range index.Interviews {
		if !videoID.MatchString(row.ID) || !slugID.MatchString(row.Slug) || len(row.Slug) > 130 || seen[row.ID] {
			return 0, fmt.Errorf("invalid index entry %q", row.ID)
		}
		seen[row.ID] = true
		docs := Object{}
		files := map[string][]byte{}
		for _, name := range []string{"metadata", "transcript", "editorial", "article", "statistics", "cover"} {
			p := filepath.Join(source, row.Slug, name+".json")
			info, e := os.Lstat(p)
			if e != nil {
				return 0, e
			}
			if !info.Mode().IsRegular() {
				return 0, fmt.Errorf("nonregular source: %s", p)
			}
			b, e := os.ReadFile(p)
			if e != nil {
				return 0, e
			}
			var d any
			if e = json.Unmarshal(b, &d); e != nil {
				return 0, e
			}
			docs[name] = d
			files[name+".json"] = b
		}
		meta, ed, article := obj(docs["metadata"]), obj(docs["editorial"]), obj(docs["article"])
		raw := list(docs["transcript"])
		if raw == nil {
			raw = list(obj(docs["transcript"])["transcript"])
		}
		if str(meta["id"]) != row.ID || str(article["videoId"]) != row.ID || str(article["slug"]) != row.Slug {
			return 0, fmt.Errorf("identity mismatch %s", row.ID)
		}
		lines := []string{}
		for _, c := range raw {
			v := obj(c)
			lines = append(lines, fmt.Sprintf("%.0f:%.0f:%s", math.Floor(num(v["start"])*1000+0.5), math.Floor(num(v["end"])*1000+0.5), str(v["text"])))
		}
		hash := digest([]byte(strings.Join(lines, "\n")))
		if str(obj(article["provenance"])["transcriptSha256"]) != hash || str(ed["sourceSha256"]) != hash {
			return 0, fmt.Errorf("stale transcript provenance %s", row.ID)
		}
		doc := Object{}
		for k, v := range meta {
			doc[k] = v
		}
		doc["slug"] = row.Slug
		doc["article"] = article
		doc["transcript"] = ed["transcript"]
		doc["keywords"] = ed["keywords"]
		doc["review"] = ed["review"]
		doc["statistics"] = docs["statistics"]
		doc["cover"] = docs["cover"]
		doc["legacy"] = true
		doc["sourceHash"] = hash
		entries = append(entries, entry{row.ID, row.Slug, digest([]byte(encoded(docs))), doc, files})
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	count := 0
	for _, v := range entries {
		var old sql.NullString
		e := tx.QueryRow("SELECT source_hash FROM videos WHERE id=?", v.id).Scan(&old)
		if e == nil {
			if !old.Valid || old.String != v.hash {
				return 0, fmt.Errorf("existing record differs: %s; explicit reconciliation required", v.id)
			}
			continue
		}
		if e != sql.ErrNoRows {
			return 0, e
		}
		dir := filepath.Join(s.Dir, "videos", v.id, "legacy")
		if e = os.MkdirAll(dir, 0700); e != nil {
			return 0, e
		}
		for name, b := range v.files {
			if e = os.WriteFile(filepath.Join(dir, name), b, 0600); e != nil {
				return 0, e
			}
		}
		_, e = tx.Exec("INSERT INTO videos(id,slug,status,stage,progress,document,source_hash,created,updated) VALUES(?,?,'complete','既有資料已匯入',100,?,?,?,?)", v.id, v.slug, encoded(v.doc), v.hash, now(), now())
		if e != nil {
			return 0, e
		}
		count++
	}
	for _, name := range []string{"english-press", "common-phrases", "statistics-history", "site"} {
		var v any
		if e := readJSON(filepath.Join(source, name+".json"), &v); e != nil {
			return 0, e
		}
		if _, e := tx.Exec("INSERT OR IGNORE INTO resources VALUES(?,?)", name, encoded(v)); e != nil {
			return 0, e
		}
	}
	return count, tx.Commit()
}
