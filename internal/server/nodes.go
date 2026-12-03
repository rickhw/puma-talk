package server

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const leaseTime = 180 * time.Second
const maxArtifact = int64(4 << 30)
const maxJob = int64(16 << 30)

func (s *Server) nodeRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/nodes", s.nodes)
	m.HandleFunc("POST /api/nodes", s.createNode)
	m.HandleFunc("PUT /api/nodes/{id}", s.updateNode)
	m.HandleFunc("DELETE /api/nodes/{id}", s.deleteNode)
	m.HandleFunc("POST /api/nodes/{id}/enrollment", s.rotateNode)
	m.HandleFunc("GET /api/nodes/model-catalog", s.modelCatalog)
	m.HandleFunc("PUT /api/nodes/{id}/models", s.setModels)
	m.HandleFunc("GET /api/nodes/{id}/models/history", s.modelHistory)
	m.HandleFunc("POST /api/worker/enroll", s.enroll)
	m.HandleFunc("POST /api/worker/heartbeat", s.heartbeat)
	m.HandleFunc("POST /api/worker/claim", s.claim)
	m.HandleFunc("GET /api/worker/configuration", s.configuration)
	m.HandleFunc("POST /api/worker/configuration", s.configurationReport)
	m.HandleFunc("GET /api/worker/package", s.workerPackage)
	m.HandleFunc("PUT /api/worker/jobs/{id}/artifacts/{name...}", s.upload)
	m.HandleFunc("PUT /api/worker/jobs/{id}/chunks/{name...}", s.upload)
	m.HandleFunc("GET /api/worker/jobs/{id}/input/{name...}", s.input)
	m.HandleFunc("POST /api/worker/jobs/{id}/complete", s.complete)
	m.HandleFunc("POST /api/worker/jobs/{id}/fail", s.fail)
}
func (s *Server) nodes(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	rows, e := s.Store.DB.Query("SELECT id,name,enabled,last_seen,capabilities,desired,applied FROM nodes ORDER BY name")
	if e != nil {
		problem(w, 500, "無法讀取節點")
		return
	}
	defer rows.Close()
	out := []Object{}
	for rows.Next() {
		var id, name, caps string
		var enabled, desired, applied int
		var seen sql.NullString
		if e = rows.Scan(&id, &name, &enabled, &seen, &caps, &desired, &applied); e != nil {
			problem(w, 500, "節點資料錯誤")
			return
		}
		v := Object{}
		json.Unmarshal([]byte(caps), &v)
		last, _ := time.Parse(time.RFC3339Nano, seen.String)
		out = append(out, Object{"id": id, "name": name, "enabled": enabled == 1, "last_seen": seen.String, "online": seen.Valid && time.Since(last) < 90*time.Second, "capabilities": v, "desired_model_version": desired, "applied_model_version": applied})
	}
	respond(w, 200, Object{"nodes": out})
}
func (s *Server) createNode(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	var b struct{ Name string }
	if !decode(w, r, &b) {
		return
	}
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" || len(b.Name) > 200 {
		problem(w, 422, "請提供節點名稱")
		return
	}
	id, code := secret()[:32], secret()
	_, e := s.Store.DB.Exec("INSERT INTO nodes(id,name,code,code_expires) VALUES(?,?,?,?)", id, b.Name, digest([]byte(code)), future(15*time.Minute))
	if e != nil {
		problem(w, 500, "無法建立節點")
		return
	}
	respond(w, 201, Object{"node_id": id, "code": code, "expires_in": 900})
}
func (s *Server) cancelNode(id string) {
	rows, e := s.Store.DB.Query("SELECT id,video FROM jobs WHERE node=? AND status='running'", id)
	if e != nil {
		return
	}
	type pair struct{ id, video string }
	a := []pair{}
	for rows.Next() {
		var p pair
		rows.Scan(&p.id, &p.video)
		a = append(a, p)
	}
	rows.Close()
	for _, p := range a {
		s.Store.DB.Exec("UPDATE jobs SET status='cancelled',finished=? WHERE id=?", now(), p.id)
		s.Store.DB.Exec("UPDATE videos SET status='queued',stage='等待重新分派',updated=? WHERE id=?", now(), p.video)
	}
}
func (s *Server) rotateNode(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	id, code := r.PathValue("id"), secret()
	res, e := s.Store.DB.Exec("UPDATE nodes SET token=NULL,code=?,code_expires=?,last_seen=NULL WHERE id=?", digest([]byte(code)), future(15*time.Minute), id)
	if e != nil {
		problem(w, 500, "無法建立註冊碼")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		problem(w, 404, "找不到節點")
		return
	}
	s.cancelNode(id)
	respond(w, 200, Object{"node_id": id, "code": code, "expires_in": 900})
}
func (s *Server) updateNode(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	var b struct{ Enabled bool }
	if !decode(w, r, &b) {
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	res, e := s.Store.DB.Exec("UPDATE nodes SET enabled=?,token=CASE WHEN ? THEN token ELSE NULL END WHERE id=?", b.Enabled, b.Enabled, r.PathValue("id"))
	if e != nil {
		problem(w, 500, "無法更新節點")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		problem(w, 404, "找不到節點")
		return
	}
	if !b.Enabled {
		s.cancelNode(r.PathValue("id"))
	}
	respond(w, 200, Object{"enabled": b.Enabled})
}
func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	s.cancelNode(r.PathValue("id"))
	_, e := s.Store.DB.Exec("UPDATE nodes SET enabled=0,token=NULL,code=NULL WHERE id=?", r.PathValue("id"))
	if e != nil {
		problem(w, 500, "無法撤銷節點")
		return
	}
	respond(w, 200, Object{"revoked": true})
}
func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID   string `json:"node_id"`
		Code string
	}
	if !decode(w, r, &b) {
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	token := secret()
	res, e := s.Store.DB.Exec("UPDATE nodes SET token=?,code=NULL,code_expires=NULL WHERE id=? AND enabled=1 AND token IS NULL AND code=? AND code_expires>?", digest([]byte(token)), b.ID, digest([]byte(b.Code)), now())
	if e != nil {
		problem(w, 500, "註冊失敗")
		return
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		problem(w, 401, "註冊碼已過期、使用或撤銷")
		return
	}
	respond(w, 200, Object{"node_id": b.ID, "token": token})
}
func (s *Server) node(r *http.Request) (string, error) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") || len(h) > 300 {
		return "", fmt.Errorf("missing token")
	}
	var id string
	e := s.Store.DB.QueryRow("SELECT id FROM nodes WHERE enabled=1 AND token=?", digest([]byte(h[7:]))).Scan(&id)
	return id, e
}
func (s *Server) desired(id string) Object {
	var desired, applied int
	s.Store.DB.QueryRow("SELECT desired,applied FROM nodes WHERE id=?", id).Scan(&desired, &applied)
	out := Object{"version": desired, "applied_version": applied, "status": "applied", "configuration": Object{}}
	if desired != 0 {
		var status, config, detail string
		s.Store.DB.QueryRow("SELECT status,configuration,detail FROM model_commands WHERE node=? AND version=?", id, desired).Scan(&status, &config, &detail)
		out["status"] = status
		out["detail"] = detail
		var c Object
		json.Unmarshal([]byte(config), &c)
		out["configuration"] = c
	}
	return out
}
func (s *Server) configuration(w http.ResponseWriter, r *http.Request) {
	id, e := s.node(r)
	if e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	respond(w, 200, s.desired(id))
}
func (s *Server) configurationReport(w http.ResponseWriter, r *http.Request) {
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	id, e := s.node(r)
	if e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	var b struct {
		Version        int
		Status, Detail string
	}
	if !decode(w, r, &b) {
		return
	}
	if b.Status != "applying" && b.Status != "applied" && b.Status != "failed" || len(b.Detail) > 2000 {
		problem(w, 422, "模型狀態無效")
		return
	}
	var desired int
	s.Store.DB.QueryRow("SELECT desired FROM nodes WHERE id=?", id).Scan(&desired)
	if desired != b.Version {
		problem(w, 409, "模型設定已更新")
		return
	}
	_, e = s.Store.DB.Exec("UPDATE model_commands SET status=?,detail=?,updated=? WHERE node=? AND version=?", b.Status, b.Detail, now(), id, b.Version)
	if e != nil {
		problem(w, 500, "無法更新模型狀態")
		return
	}
	if b.Status == "applied" {
		s.Store.DB.Exec("UPDATE nodes SET applied=? WHERE id=?", b.Version, id)
	}
	respond(w, 200, Object{"ok": true})
}
func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Capabilities Object
		JobID        string `json:"job_id"`
		Lease, Stage string
		Progress     int
	}
	if !decode(w, r, &b) {
		return
	}
	if len(encoded(b.Capabilities)) > 16000 || b.Progress < 0 || b.Progress > 99 || len(b.Stage) > 400 {
		problem(w, 422, "心跳資料無效")
		return
	}
	if _, ok := b.Capabilities["ready"].(bool); !ok {
		problem(w, 422, "缺少 ready 狀態")
		return
	}
	if b.Capabilities["ready"] == true && (b.Capabilities["system"] != "Darwin" || b.Capabilities["machine"] != "arm64") {
		problem(w, 422, "需要 Apple Silicon 節點")
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	id, e := s.node(r)
	if e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	if b.JobID != "" {
		job, e := s.leased(id, b.JobID, b.Lease, false)
		if e != nil {
			problem(w, 409, "租約已失效")
			return
		}
		s.Store.DB.Exec("UPDATE jobs SET expires=? WHERE id=?", future(leaseTime), b.JobID)
		s.Store.DB.Exec("UPDATE videos SET stage=?,progress=?,updated=? WHERE id=?", b.Stage, b.Progress, now(), job.Video)
	}
	_, e = s.Store.DB.Exec("UPDATE nodes SET last_seen=?,capabilities=? WHERE id=?", now(), encoded(b.Capabilities), id)
	if e != nil {
		problem(w, 500, "心跳保存失敗")
		return
	}
	respond(w, 200, Object{"ok": true, "lease_seconds": 180, "model_configuration": s.desired(id)})
}

type Job struct{ ID, Video, Node, Status, Created string }

func (s *Server) leased(node, id, lease string, complete bool) (Job, error) {
	j := Job{}
	var expires string
	e := s.Store.DB.QueryRow("SELECT id,video,node,status,created,expires FROM jobs WHERE id=? AND node=? AND lease=?", id, node, digest([]byte(lease))).Scan(&j.ID, &j.Video, &j.Node, &j.Status, &j.Created, &expires)
	if e != nil {
		return j, e
	}
	if complete && j.Status == "complete" {
		return j, nil
	}
	t, e := time.Parse(time.RFC3339Nano, expires)
	if e != nil || time.Now().After(t) || j.Status != "running" {
		return j, fmt.Errorf("stale lease")
	}
	return j, nil
}
func (s *Server) reap() {
	rows, e := s.Store.DB.Query("SELECT id,video FROM jobs WHERE status='running' AND expires<?", now())
	if e != nil {
		return
	}
	a := []Job{}
	for rows.Next() {
		var j Job
		rows.Scan(&j.ID, &j.Video)
		a = append(a, j)
	}
	rows.Close()
	for _, j := range a {
		s.Store.DB.Exec("UPDATE jobs SET status='expired',finished=? WHERE id=?", now(), j.ID)
		s.Store.DB.Exec("UPDATE videos SET status='queued',stage='連線中斷，等待重新分派',progress=0,updated=? WHERE id=?", now(), j.Video)
	}
}
func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	id, e := s.node(r)
	if e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	s.reap()
	var seen, caps string
	var desired, applied int
	e = s.Store.DB.QueryRow("SELECT last_seen,capabilities,desired,applied FROM nodes WHERE id=?", id).Scan(&seen, &caps, &desired, &applied)
	c := Object{}
	json.Unmarshal([]byte(caps), &c)
	t, _ := time.Parse(time.RFC3339Nano, seen)
	if e != nil || time.Since(t) > 90*time.Second || c["ready"] != true || desired != applied || desired > 0 && num(c["model_config_version"]) != float64(desired) {
		problem(w, 409, "請先準備模型並更新心跳")
		return
	}
	var busy int
	s.Store.DB.QueryRow("SELECT count(*) FROM jobs WHERE node=? AND status='running'", id).Scan(&busy)
	if busy > 0 {
		problem(w, 409, "節點已有工作")
		return
	}
	var video string
	e = s.Store.DB.QueryRow("SELECT id FROM videos WHERE status='queued' ORDER BY created,id LIMIT 1").Scan(&video)
	if e == sql.ErrNoRows {
		w.WriteHeader(204)
		return
	}
	if e != nil {
		problem(w, 500, "佇列讀取失敗")
		return
	}
	job, lease := secret()[:32], secret()
	tx, e := s.Store.DB.Begin()
	if e != nil {
		problem(w, 500, "工作建立失敗")
		return
	}
	defer tx.Rollback()
	_, e = tx.Exec("INSERT INTO jobs(id,video,node,lease,expires,status,created) VALUES(?,?,?,?,?,'running',?)", job, video, id, digest([]byte(lease)), future(leaseTime), now())
	if e == nil {
		_, e = tx.Exec("UPDATE videos SET status='running',stage='節點準備分析',progress=0,updated=? WHERE id=?", now(), video)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		problem(w, 500, "工作建立失敗")
		return
	}
	inputs := []Object{}
	rows, e := s.Store.DB.Query("SELECT a.path,a.sha256,a.bytes,a.job FROM artifacts a JOIN jobs j ON a.job=j.id WHERE j.video=? AND j.id<>? ORDER BY j.created", video, job)
	type inputFile struct {
		name, hash, source string
		size               int64
	}
	files := map[string]inputFile{}
	if e == nil {
		for rows.Next() {
			var f inputFile
			rows.Scan(&f.name, &f.hash, &f.size, &f.source)
			files[f.name] = f
		}
		rows.Close()
	}
	for _, f := range files {
		src, err := safeFile(filepath.Join(s.Store.Dir, "incoming", f.source), f.name)
		if err != nil {
			continue
		}
		st, err := os.Stat(src)
		if err != nil || !st.Mode().IsRegular() || st.Size() != f.size {
			continue
		}
		file, err := os.Open(src)
		if err != nil {
			continue
		}
		hash := hashReader(file)
		file.Close()
		if hash != f.hash {
			continue
		}
		dst, err := safeFile(filepath.Join(s.Store.Dir, "incoming", job), f.name)
		if err != nil {
			continue
		}
		if os.MkdirAll(filepath.Dir(dst), 0700) != nil || os.Link(src, dst) != nil {
			continue
		}
		s.Store.DB.Exec("INSERT INTO artifacts VALUES(?,?,?,?)", job, f.name, f.size, f.hash)
		inputs = append(inputs, Object{"path": f.name, "sha256": f.hash, "bytes": f.size})
	}
	respond(w, 200, Object{"job_id": job, "video_id": video, "lease": lease, "lease_seconds": 180, "inputs": inputs})
}
func artifactName(name string) bool {
	if strings.Contains(name, "\\") || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return false
	}
	switch name {
	case "audio.wav", "asr.raw.json", "transcript.json", "transcript.txt", "analysis.json", "pipeline.log", "worker.log":
		return true
	}
	if strings.HasPrefix(name, "raw/") || strings.HasPrefix(name, "analysis-chunks/") {
		return len(strings.Split(name, "/")) == 2 && len(name) < 250
	}
	return false
}
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	// Fencing and the write share a lock: revocation cannot race a commit.
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	node, e := s.node(r)
	if e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	job, e := s.leased(node, r.PathValue("id"), r.Header.Get("X-Job-Lease"), false)
	if e != nil {
		problem(w, 409, "租約已失效")
		return
	}
	name := r.PathValue("name")
	hash := r.Header.Get("X-Artifact-SHA256")
	if !artifactName(name) || len(hash) != 64 {
		problem(w, 422, "檔案名稱或指紋無效")
		return
	}
	root := filepath.Join(s.Store.Dir, "incoming", job.ID)
	p, e := safeFile(root, name)
	if e != nil {
		problem(w, 422, "檔案路徑無效")
		return
	}
	os.MkdirAll(filepath.Dir(p), 0700)
	var used int64
	s.Store.DB.QueryRow("SELECT coalesce(sum(bytes),0) FROM artifacts WHERE job=? AND path<>?", job.ID, name).Scan(&used)
	chunk := strings.Contains(r.URL.Path, "/chunks/")
	limit := maxArtifact
	var offset, total int64
	if chunk {
		offset, e = strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
		if e != nil {
			problem(w, 422, "offset 無效")
			return
		}
		total, e = strconv.ParseInt(r.URL.Query().Get("total"), 10, 64)
		limit = 16 << 20
		if e != nil || offset < 0 || total <= 0 || total > maxArtifact || used+total > maxJob {
			problem(w, 413, "超過工作大小限制")
			return
		}
	} else if used+r.ContentLength > maxJob {
		problem(w, 413, "超過工作大小限制")
		return
	}
	tmp, e := os.CreateTemp(filepath.Dir(p), ".upload-*")
	if e != nil {
		problem(w, 500, "無法建立暫存")
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	n, e := io.Copy(tmp, http.MaxBytesReader(w, r.Body, limit))
	tmp.Close()
	if e != nil || !chunk && used+n > maxJob {
		problem(w, 413, "檔案超過限制")
		return
	}
	b, e := os.Open(tmpName)
	if e != nil {
		problem(w, 500, "無法讀取暫存")
		return
	}
	actual := hashReader(b)
	b.Close()
	expected := hash
	if chunk {
		expected = r.Header.Get("X-Chunk-SHA256")
	}
	if actual != expected {
		problem(w, 422, "檔案指紋不符")
		return
	}
	if chunk {
		if offset+n > total {
			problem(w, 422, "分段範圍無效")
			return
		}
		part := p + ".part"
		f, e := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0600)
		if e != nil {
			problem(w, 500, "無法建立分段")
			return
		}
		defer f.Close()
		info, _ := f.Stat()
		if offset > info.Size() {
			problem(w, 409, "分段尚未連續")
			return
		}
		f.Seek(offset, 0)
		src, _ := os.Open(tmpName)
		_, e = io.Copy(f, src)
		src.Close()
		if e != nil {
			problem(w, 500, "無法保存分段")
			return
		}
		received := offset + n
		if received == total {
			f.Truncate(total)
			f.Seek(0, 0)
			if hashReader(f) != hash {
				problem(w, 422, "完整檔案指紋不符")
				return
			}
			f.Close()
			if e = os.Rename(part, p); e != nil {
				problem(w, 500, "無法保存檔案")
				return
			}
			s.Store.DB.Exec("INSERT OR REPLACE INTO artifacts VALUES(?,?,?,?)", job.ID, name, total, hash)
		}
		if received < total {
			s.Store.DB.Exec("INSERT OR REPLACE INTO artifacts VALUES(?,?,?,?)", job.ID, name, received, hash)
		}
		respond(w, 200, Object{"received": received})
		return
	}
	if e = os.Rename(tmpName, p); e != nil {
		problem(w, 500, "無法保存檔案")
		return
	}
	_, e = s.Store.DB.Exec("INSERT OR REPLACE INTO artifacts VALUES(?,?,?,?)", job.ID, name, n, hash)
	if e != nil {
		problem(w, 500, "無法登記檔案")
		return
	}
	respond(w, 200, Object{"ok": true})
}
func hashReader(r io.Reader) string {
	h := sha256.New()
	io.Copy(h, r)
	return fmt.Sprintf("%x", h.Sum(nil))
}
func (s *Server) input(w http.ResponseWriter, r *http.Request) {
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	node, e := s.node(r)
	if e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	job, e := s.leased(node, r.PathValue("id"), r.Header.Get("X-Job-Lease"), false)
	if e != nil {
		problem(w, 409, "租約已失效")
		return
	}
	name := r.PathValue("name")
	var count int
	s.Store.DB.QueryRow("SELECT count(*) FROM artifacts WHERE job=? AND path=?", job.ID, name).Scan(&count)
	p, e := safeFile(filepath.Join(s.Store.Dir, "incoming", job.ID), name)
	if count != 1 || e != nil {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, p)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request) {
	var body Object
	if !decode(w, r, &body) {
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	id, e := s.node(r)
	if e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	j, e := s.leased(id, r.PathValue("id"), r.Header.Get("X-Job-Lease"), false)
	if e != nil {
		problem(w, 409, "租約已失效")
		return
	}
	if !validRun(body) {
		problem(w, 422, "執行紀錄格式無效")
		return
	}
	body = runResult(j, body)
	failure := str(body["error"])
	if len(failure) > 4000 {
		failure = failure[:4000]
	}
	if failure == "" {
		failure = "節點分析失敗"
	}
	s.Store.DB.Exec("UPDATE jobs SET status='failed',finished=?,result=? WHERE id=?", now(), encoded(body), j.ID)
	s.Store.DB.Exec("UPDATE videos SET status='failed',stage='分析失敗，可重試',error=?,updated=? WHERE id=?", failure, now(), j.Video)
	respond(w, 200, Object{"failed": true})
}
func (s *Server) workerPackage(w http.ResponseWriter, r *http.Request) {
	if _, e := s.node(r); e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Cache-Control", "no-store")
	gz := gzip.NewWriter(w)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()
	names := []string{"requirements-worker.txt"}
	for _, n := range []string{"__init__", "config", "store", "audit", "pipeline", "transcribe", "files", "analysis_contract", "worker", "model_setup"} {
		names = append(names, "app/"+n+".py")
	}
	for _, name := range names {
		b, e := os.ReadFile(filepath.Join(s.Config.WorkerDir, name))
		if e != nil {
			return
		}
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(b))})
		tw.Write(b)
	}
}
