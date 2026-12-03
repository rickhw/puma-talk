package server

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

func (s *Server) modelCatalog(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	respond(w, 200, Object{"sources": []string{"current", "local", "huggingface"}, "revision_required": true, "note": "沿用節點已安裝模型，或指定本機路徑、固定 Hugging Face commit。"})
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}/[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)
var revisionSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

func modelSpec(v Object) (Object, bool) {
	switch v["source"] {
	case "current":
		return Object{"source": "current"}, true
	case "local":
		p := str(v["path"])
		if (strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/")) && len(p) < 2000 && !strings.ContainsAny(p, "\n\r\x00") {
			return Object{"source": "local", "path": p}, true
		}
	case "huggingface":
		repo, rev := str(v["repo"]), str(v["revision"])
		if num(v["bytes"]) >= 0 && num(v["bytes"]) <= 512*1024*1024*1024 && repoName.MatchString(repo) && !strings.Contains(repo, "..") && !strings.Contains(repo, "--") && !strings.HasSuffix(repo, ".git") && revisionSHA.MatchString(rev) {
			return Object{"source": "huggingface", "repo": repo, "revision": rev, "bytes": num(v["bytes"])}, true
		}
	}
	return nil, false
}
func (s *Server) setModels(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	var b Object
	if !decode(w, r, &b) {
		return
	}
	configuration := obj(b["configuration"])
	if len(configuration) == 0 {
		configuration = obj(b["models"])
	}
	clean := Object{}
	for _, kind := range []string{"model", "whisper"} {
		v, ok := modelSpec(obj(configuration[kind]))
		if !ok {
			problem(w, 422, "模型需要 current、本機路徑，或 Hugging Face repo 與 40 碼 commit")
			return
		}
		clean[kind] = v
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	id := r.PathValue("id")
	var version int
	e := s.Store.DB.QueryRow("SELECT desired FROM nodes WHERE id=?", id).Scan(&version)
	if e != nil {
		problem(w, 404, "找不到節點")
		return
	}
	version++
	email := s.identity(r).Email
	tx, e := s.Store.DB.Begin()
	if e != nil {
		problem(w, 500, "無法更新模型")
		return
	}
	defer tx.Rollback()
	_, e = tx.Exec("UPDATE model_commands SET status='superseded',updated=? WHERE node=? AND status IN ('pending','applying')", now(), id)
	if e == nil {
		_, e = tx.Exec("INSERT INTO model_commands(node,version,status,configuration,requested_by,created,updated) VALUES(?,?,'pending',?,?,?,?)", id, version, encoded(clean), email, now(), now())
	}
	if e == nil {
		_, e = tx.Exec("UPDATE nodes SET desired=? WHERE id=?", version, id)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		problem(w, 500, "無法更新模型")
		return
	}
	respond(w, 202, Object{"version": version, "status": "pending"})
}
func (s *Server) modelHistory(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	rows, e := s.Store.DB.Query("SELECT version,status,configuration,detail,requested_by,created,updated FROM model_commands WHERE node=? ORDER BY version DESC", r.PathValue("id"))
	if e != nil {
		problem(w, 500, "無法讀取模型紀錄")
		return
	}
	defer rows.Close()
	out := []Object{}
	for rows.Next() {
		var v int
		var status, config, detail, by, created, updated string
		rows.Scan(&v, &status, &config, &detail, &by, &created, &updated)
		c := Object{}
		json.Unmarshal([]byte(config), &c)
		out = append(out, Object{"version": v, "status": status, "configuration": c, "detail": detail, "requested_by": by, "created": created, "updated": updated})
	}
	respond(w, 200, Object{"commands": out})
}
