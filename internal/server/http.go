package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type Config struct {
	PublicURL, WebDir, StaticDir, WorkerDir, GoogleID, GoogleSecret string
	PublicRead                                                      bool
	WriteEmails                                                     []string
}
type Server struct {
	Store  *Store
	Config Config
	client *http.Client
}

func New(s *Store, c Config) (*Server, error) {
	u, e := url.Parse(c.PublicURL)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
		return nil, fmt.Errorf("PUBLIC_URL must be an HTTPS origin (HTTP only on loopback)")
	}
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	return &Server{s, c, &http.Client{Timeout: 20 * time.Second}}, nil
}
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, status int, message string) {
	respond(w, status, Object{"detail": message})
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	d := json.NewDecoder(r.Body)
	if e := d.Decode(v); e != nil {
		problem(w, 422, "JSON 格式無效")
		return false
	}
	var extra any
	if e := d.Decode(&extra); e != io.EOF {
		problem(w, 422, "只能提供一份 JSON")
		return false
	}
	return true
}
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		if e := s.Store.DB.Ping(); e != nil {
			problem(w, 503, "資料庫無法使用")
			return
		}
		respond(w, 200, Object{"status": "ok", "server": "go", "sso_configured": s.Config.GoogleID != "" && s.Config.GoogleSecret != "", "public_read": s.Config.PublicRead, "schema": 1})
	})
	m.HandleFunc("GET /auth/me", s.me)
	m.HandleFunc("GET /auth/google/login", s.login)
	m.HandleFunc("GET /auth/google/callback", s.callback)
	m.HandleFunc("POST /auth/logout", s.logout)
	m.HandleFunc("GET /api/videos", s.videos)
	m.HandleFunc("GET /api/videos/{id}", s.video)
	m.HandleFunc("POST /api/videos", s.addVideo)
	m.HandleFunc("POST /api/videos/{id}/retry", s.retry)
	m.HandleFunc("GET /api/videos/{id}/files/{name...}", s.file)
	m.HandleFunc("GET /api/archive", s.archive)
	m.HandleFunc("GET /api/terms", s.terms)
	m.HandleFunc("GET /api/press", s.press)
	m.HandleFunc("GET /api/runs", s.runs)
	s.nodeRoutes(m)
	s.channelRoutes(m)
	m.Handle("GET /web/", http.StripPrefix("/web/", http.FileServer(http.Dir(s.Config.WebDir))))
	m.Handle("GET /assets/", http.FileServer(http.Dir(s.Config.StaticDir)))
	m.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.html" {
			http.Redirect(w, r, "/"+func() string {
				if r.URL.RawQuery != "" {
					return "?" + r.URL.RawQuery
				}
				return ""
			}(), http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/manage/" {
			if id := r.URL.Query().Get("v"); id != "" {
				if v, e := s.Store.record(id); e == nil && str(v["slug"]) != "" {
					q := r.URL.Query()
					q.Del("v")
					target := "/interviews/" + url.PathEscape(str(v["slug"])) + "/"
					if len(q) > 0 {
						target += "?" + q.Encode()
					}
					http.Redirect(w, r, target, http.StatusTemporaryRedirect)
					return
				}
			}

			s.serveReader(w, r, nil)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/interviews/") && strings.HasSuffix(r.URL.Path, "/") {
			slug := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/interviews/"), "/")
			v, e := s.Store.record(slug)
			if e != nil {
				http.NotFound(w, r)
				return
			}
			s.serveReader(w, r, v)
			return
		}
		if r.URL.Path == "/english-press/" {
			s.serveReader(w, r, nil)
			return
		}
		// Keep the pre-migration article, press, ranking and social metadata URLs intact.
		p, pathErr := safeFile(s.Config.StaticDir, strings.TrimPrefix(r.URL.Path, "/"))
		if pathErr != nil {
			http.NotFound(w, r)
			return
		}
		if info, e := os.Stat(p); e == nil {
			if info.IsDir() {
				p = filepath.Join(p, "index.html")
			}
			if f, e := os.Stat(p); e == nil && f.Mode().IsRegular() {
				http.ServeFile(w, r, p)
				return
			}
		}
		http.NotFound(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin, _ := url.Parse(s.Config.PublicURL)
		if r.Host != origin.Host && r.Host != "localhost" && r.Host != "127.0.0.1" {
			problem(w, 400, "不允許的 Host")
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/auth/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		if !s.Config.PublicRead && (strings.HasPrefix(r.URL.Path, "/interviews/") || strings.HasPrefix(r.URL.Path, "/rankings/") || strings.HasPrefix(r.URL.Path, "/english-press/") || strings.HasPrefix(r.URL.Path, "/data/") || strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/health" && !strings.HasPrefix(r.URL.Path, "/api/worker/")) {
			if s.identity(r).Email == "" {
				problem(w, 401, "請先登入")
				return
			}
		}
		m.ServeHTTP(w, r)
	})
}
func (s *Server) videos(w http.ResponseWriter, r *http.Request) {
	videos, e := s.Store.records()
	if e != nil {
		problem(w, 500, "無法讀取影片")
		return
	}
	out := []Object{}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	status := r.URL.Query().Get("status")
	cat := r.URL.Query().Get("category")
	keyword := r.URL.Query().Get("keyword")
	format := r.URL.Query().Get("format")
	for _, v := range videos {
		if status != "" && v["status"] != status || cat != "" && v["category"] != cat {
			continue
		}
		if keyword != "" && !hasString(list(v["keywords"]), keyword) {
			continue
		}
		if format != "" && !hasString(list(v["formatTags"]), format) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(encoded(v)), q) {
			continue
		}
		delete(v, "transcript")
		delete(v, "review")
		delete(v, "analysis")
		publicVideo(v)
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		mode := r.URL.Query().Get("sort")
		if mode == "views" || mode == "comments" {
			a, aOK := obj(out[i]["statistics"])[mode].(float64)
			b, bOK := obj(out[j]["statistics"])[mode].(float64)
			if aOK != bOK {
				return aOK
			}
			if a != b {
				return a > b
			}
		}
		a, b := str(out[i]["date"]), str(out[j]["date"])
		if a == b {
			return str(out[i]["id"]) < str(out[j]["id"])
		}
		if mode == "oldest" {
			return a < b
		}
		return a > b
	})
	respond(w, 200, Object{"videos": out, "total": len(out), "categories": categories})
}
func hasString(a []any, k string) bool {
	for _, v := range a {
		if v == k {
			return true
		}
	}
	return false
}
func (s *Server) video(w http.ResponseWriter, r *http.Request) {
	v, e := s.Store.record(r.PathValue("id"))
	if e != nil {
		problem(w, 404, "找不到影片")
		return
	}
	v["files"] = []Object{}
	v["runs"] = []Object{}
	who := s.identity(r)
	if who.Email != "" {
		v["files"] = s.files(str(v["id"]), who.Writer)
	}
	if who.Writer {
		v["runs"], _ = s.runRecords(str(v["id"]))
	}
	if !who.Writer {
		publicVideo(v)
	}
	respond(w, 200, v)
}
func youtubeID(value string) string {
	value = strings.TrimSpace(value)
	if videoID.MatchString(value) {
		return value
	}
	u, e := url.Parse(value)
	if e != nil || u.Scheme != "https" && u.Scheme != "http" || u.User != nil {
		return ""
	}
	var id string
	switch strings.ToLower(u.Hostname()) {
	case "youtu.be":
		id = strings.Trim(u.Path, "/")
	case "youtube.com", "www.youtube.com", "m.youtube.com":
		if u.Path == "/watch" {
			id = u.Query().Get("v")
		} else {
			p := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(p) == 2 && (p[0] == "shorts" || p[0] == "live" || p[0] == "embed") {
				id = p[1]
			}
		}
	}
	if videoID.MatchString(id) {
		return id
	}
	return ""
}
func (s *Server) addVideo(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	var b struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &b) {
		return
	}
	id := youtubeID(b.URL)
	if id == "" {
		problem(w, 422, "請提供 YouTube 網址或影片 ID")
		return
	}
	s.Store.mu.Lock()
	e := s.Store.queue(id)
	s.Store.mu.Unlock()
	if e != nil {
		problem(w, 500, "無法加入佇列")
		return
	}
	respond(w, 202, Object{"id": id})
}
func (s *Server) retry(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	res, e := s.Store.DB.Exec("UPDATE videos SET status='queued',stage='等待重新分析',progress=0,error=NULL,updated=? WHERE id=? AND status='failed'", now(), r.PathValue("id"))
	if e != nil {
		problem(w, 500, "無法重試")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		problem(w, 409, "只能重試失敗的影片")
		return
	}
	respond(w, 202, Object{"queued": true})
}
func (s *Server) files(id string, writer bool) []Object {
	out := []Object{}
	root := filepath.Join(s.Store.Dir, "videos", id)
	if !writer {
		if v, e := s.Store.record(id); e == nil && str(v["artifactRun"]) != "" {
			root = filepath.Join(root, "runs", str(v["artifactRun"]))
		}
	}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if !writer && strings.EqualFold(filepath.ToSlash(rel), "record.json") {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fs.SkipDir
		}
		if d.IsDir() {
			if rel == "runs" && !writer {
				return fs.SkipDir
			}
			return nil
		}
		if info, e := d.Info(); e == nil && info.Mode().IsRegular() {
			out = append(out, Object{"path": filepath.ToSlash(rel), "bytes": info.Size()})
		}
		return nil
	})
	return out
}
func safeFile(root, name string) (string, error) {
	if name == "" || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("invalid path")
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || part == "." || part == "" {
			return "", fmt.Errorf("invalid path segment")
		}
	}
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("invalid path")
	}
	cur := root
	for _, part := range strings.Split(clean, string(os.PathSeparator)) {
		cur = filepath.Join(cur, part)
		if f, e := os.Lstat(cur); e == nil && f.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("symlink forbidden")
		}
	}
	return filepath.Join(root, clean), nil
}
func (s *Server) file(w http.ResponseWriter, r *http.Request) {
	who := s.identity(r)
	if who.Email == "" {
		problem(w, 401, "原始檔案需要登入")
		return
	}
	v, e := s.Store.record(r.PathValue("id"))
	if e != nil {
		problem(w, 404, "找不到影片")
		return
	}
	name := r.PathValue("name")
	if (strings.EqualFold(name, "runs") || strings.HasPrefix(strings.ToLower(name), "runs/")) && !who.Writer {
		problem(w, 403, "分析履歷限管理員")
		return
	}
	if !who.Writer && str(v["artifactRun"]) != "" && strings.EqualFold(name, "record.json") {
		problem(w, 403, "分析履歷限管理員")
		return
	}
	root := filepath.Join(s.Store.Dir, "videos", str(v["id"]))
	if !who.Writer && str(v["artifactRun"]) != "" {
		root = filepath.Join(root, "runs", str(v["artifactRun"]))
	}
	p, e := safeFile(root, name)
	if e != nil {
		problem(w, 400, "檔案路徑無效")
		return
	}
	f, e := os.Stat(p)
	if e != nil || !f.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Disposition", "attachment")
	http.ServeFile(w, r, p)
}
func (s *Server) press(w http.ResponseWriter, r *http.Request) {
	var doc string
	e := s.Store.DB.QueryRow("SELECT document FROM resources WHERE name='english-press'").Scan(&doc)
	if errors.Is(e, sql.ErrNoRows) {
		respond(w, 200, Object{"reports": []any{}})
		return
	}
	if e != nil {
		problem(w, 500, "無法讀取報導")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	fmt.Fprint(w, doc)
}
func (s *Server) terms(w http.ResponseWriter, r *http.Request) {
	videos, e := s.Store.records()
	if e != nil {
		problem(w, 500, "無法讀取主題")
		return
	}
	terms := map[string]Object{}
	for _, v := range videos {
		if v["status"] != "complete" {
			continue
		}
		for _, keyword := range list(v["keywords"]) {
			k := str(keyword)
			if k == "" {
				continue
			}
			if terms[k] == nil {
				terms[k] = Object{"key": k, "name": k, "mentions": []Object{}, "kind": "article-keyword"}
			}
			a := obj(v["article"])
			mentions := terms[k]["mentions"].([]Object)
			proof := []any{}
			for _, h := range list(a["highlights"]) {
				if strings.Contains(encoded(h), k) {
					proof = append(proof, h)
				}
			}
			terms[k]["mentions"] = append(mentions, Object{"id": v["id"], "slug": v["slug"], "title": v["title"], "category": v["category"], "lead": a["lead"], "evidence": proof})
		}
	}
	out := []Object{}
	q := strings.ToLower(r.URL.Query().Get("q"))
	for k, v := range terms {
		if q == "" || strings.Contains(strings.ToLower(k), q) {
			v["count"] = len(v["mentions"].([]Object))
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i]["count"].(int), out[j]["count"].(int)
		if a == b {
			return str(out[i]["key"]) < str(out[j]["key"])
		}
		return a > b
	})
	respond(w, 200, Object{"terms": out})
}
func (s *Server) runRecords(video string) ([]Object, error) {
	query := "SELECT id,video,node,status,created,finished,result FROM jobs"
	args := []any{}
	if video != "" {
		query += " WHERE video=?"
		args = append(args, video)
	}
	query += " ORDER BY created DESC"
	rows, e := s.Store.DB.Query(query, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Object{}
	for rows.Next() {
		var id, v, n, status, created, result string
		var finished sql.NullString
		if e = rows.Scan(&id, &v, &n, &status, &created, &finished, &result); e != nil {
			return nil, e
		}
		d := Object{}
		json.Unmarshal([]byte(result), &d)
		d["id"] = id
		d["video_id"] = v
		d["node_id"] = n
		d["status"] = status
		d["started_at"] = created
		d["finished_at"] = nil
		if finished.Valid {
			d["finished_at"] = finished.String
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
func (s *Server) runs(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	v, e := s.runRecords("")
	if e != nil {
		problem(w, 500, "無法讀取履歷")
		return
	}
	respond(w, 200, Object{"runs": v})
}

func (s *Server) serveReader(w http.ResponseWriter, r *http.Request, v Object) {
	b, e := os.ReadFile(filepath.Join(s.Config.WebDir, "index.html"))
	if e != nil {
		problem(w, 500, "閱讀介面尚未安裝")
		return
	}
	if v == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, s.tracking(string(b)))
		return
	}
	title := str(v["title"]) + "｜PUMA TALKS"
	description := str(obj(v["article"])["lead"])
	canonical := s.Config.PublicURL + "/interviews/" + url.PathEscape(str(v["slug"])) + "/"
	cover := s.Config.PublicURL + "/" + str(obj(v["cover"])["file"])
	if str(obj(v["cover"])["file"]) == "" {
		cover = "https://i.ytimg.com/vi/" + str(v["id"]) + "/hqdefault.jpg"
	}
	h := strings.Replace(string(b), "<title>PUMA TALKS｜對話研究室</title>", "<title>"+html.EscapeString(title)+"</title>", 1)
	meta := `<link rel="canonical" href="` + html.EscapeString(canonical) + `"><meta property="og:type" content="article"><meta property="og:title" content="` + html.EscapeString(title) + `"><meta property="og:description" content="` + html.EscapeString(description) + `"><meta property="og:url" content="` + html.EscapeString(canonical) + `"><meta property="og:image" content="` + html.EscapeString(cover) + `"><meta name="twitter:card" content="summary_large_image">`
	h = strings.Replace(h, "</head>", meta+"</head>", 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, s.tracking(h))
}

var gtmID = regexp.MustCompile(`^GTM-[A-Z0-9]+$`)

func (s *Server) tracking(h string) string {
	var document string
	if s.Store.DB.QueryRow("SELECT document FROM resources WHERE name='site'").Scan(&document) != nil {
		return h
	}
	site := Object{}
	if json.Unmarshal([]byte(document), &site) != nil {
		return h
	}
	id := str(obj(site["analytics"])["gtmContainerId"])
	if !gtmID.MatchString(id) {
		return h
	}
	script := `<script>(function(w,d,s,l,i){w[l]=w[l]||[];w[l].push({'gtm.start':new Date().getTime(),event:'gtm.js'});var f=d.getElementsByTagName(s)[0],j=d.createElement(s),dl=l!='dataLayer'?'&l='+l:'';j.async=true;j.src='https://www.googletagmanager.com/gtm.js?id='+i+dl;f.parentNode.insertBefore(j,f);})(window,document,'script','dataLayer','` + id + `');</script>`
	return strings.Replace(h, "</head>", script+"</head>", 1)
}
