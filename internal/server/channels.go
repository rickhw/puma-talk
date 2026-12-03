package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Channel struct {
	Keywords []string `json:"keywords"`
	URL      string   `json:"url"`
	Name     string   `json:"name"`
	Timezone string   `json:"timezone"`
	Times    []string `json:"times"`
	Weekdays []int    `json:"weekdays"`
	Enabled  bool     `json:"enabled"`
	Lookback int      `json:"lookback_days"`
	Limit    int      `json:"scan_limit"`
}

func validChannel(c Channel) error {
	u, e := url.Parse(c.URL)
	if e != nil || u.Scheme != "https" || u.Host != "www.youtube.com" && u.Host != "youtube.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("請提供 https://www.youtube.com/@頻道 或 /channel/UC… 網址")
	}
	p := strings.Split(strings.Trim(u.Path, "/"), "/")
	if !(len(p) == 1 && strings.HasPrefix(p[0], "@") && len(p[0]) > 1 || len(p) == 2 && p[0] == "channel" && strings.HasPrefix(p[1], "UC")) {
		return fmt.Errorf("頻道網址格式無效")
	}
	if len(c.Keywords) > 20 {
		return fmt.Errorf("關鍵字最多 20 個")
	}
	for _, k := range c.Keywords {
		if len(k) > 100 {
			return fmt.Errorf("關鍵字過長")
		}
	}
	if _, e = time.LoadLocation(c.Timezone); e != nil {
		return fmt.Errorf("時區無效")
	}
	if len(c.Times) < 1 || len(c.Times) > 24 || len(c.Weekdays) < 1 || len(c.Weekdays) > 7 || c.Lookback < 1 || c.Lookback > 365 || c.Limit < 1 || c.Limit > 100 {
		return fmt.Errorf("時段、星期、回溯天數或數量無效")
	}
	seen := map[string]bool{}
	for _, t := range c.Times {
		v, e := time.Parse("15:04", t)
		if e != nil || v.Format("15:04") != t || seen[t] {
			return fmt.Errorf("時間須為不重複 HH:MM")
		}
		seen[t] = true
	}
	days := map[int]bool{}
	for _, d := range c.Weekdays {
		if d < 0 || d > 6 || days[d] {
			return fmt.Errorf("星期須為 0（星期日）到 6 的不重複整數")
		}
		days[d] = true
	}
	return nil
}
func nextScan(c Channel, after time.Time) string {
	loc, _ := time.LoadLocation(c.Timezone)
	base := after.In(loc)
	candidates := []time.Time{}
	for day := 0; day < 9; day++ {
		date := base.AddDate(0, 0, day)
		allowed := false
		for _, d := range c.Weekdays {
			if d == int(date.Weekday()) {
				allowed = true
			}
		}
		if !allowed {
			continue
		}
		for _, slot := range c.Times {
			t, _ := time.Parse("15:04", slot)
			candidate := time.Date(date.Year(), date.Month(), date.Day(), t.Hour(), t.Minute(), 0, 0, loc)
			if candidate.After(after) && candidate.Format("15:04") == slot {
				candidates = append(candidates, candidate)
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Before(candidates[j]) })
	if len(candidates) == 0 {
		return future(24 * time.Hour)
	}
	return candidates[0].UTC().Format("2006-01-02T15:04:05.000000000Z")
}
func (s *Server) channelRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/channels", s.channels)
	m.HandleFunc("POST /api/channels", s.saveChannel)
	m.HandleFunc("PUT /api/channels/{id}", s.saveChannel)
	m.HandleFunc("DELETE /api/channels/{id}", s.deleteChannel)
	m.HandleFunc("POST /api/channels/{id}/scan", s.scanChannel)
	m.HandleFunc("GET /api/channels/scans/history", s.scans)
}
func (s *Server) channels(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	rows, e := s.Store.DB.Query("SELECT id,document,next_scan FROM channels ORDER BY id")
	if e != nil {
		problem(w, 500, "無法讀取頻道")
		return
	}
	defer rows.Close()
	out := []Object{}
	for rows.Next() {
		var id, doc, next string
		rows.Scan(&id, &doc, &next)
		v := Object{}
		json.Unmarshal([]byte(doc), &v)
		v["id"] = id
		v["next_scan"] = next
		out = append(out, v)
	}
	respond(w, 200, Object{"channels": out})
}
func (s *Server) saveChannel(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	var c Channel
	if !decode(w, r, &c) {
		return
	}
	if len(c.Keywords) == 0 {
		c.Keywords = []string{"沈伯洋", "Puma Shen"}
	}
	if e := validChannel(c); e != nil {
		problem(w, 422, e.Error())
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	id := r.PathValue("id")
	if r.Method == "POST" {
		id = secret()[:16]
		_, e := s.Store.DB.Exec("INSERT INTO channels(id,url,document,next_scan) VALUES(?,?,?,?)", id, c.URL, encoded(c), nextScan(c, time.Now()))
		if e != nil {
			problem(w, 409, "頻道已存在或無法儲存")
			return
		}
	} else {
		res, e := s.Store.DB.Exec("UPDATE channels SET url=?,document=?,next_scan=? WHERE id=?", c.URL, encoded(c), nextScan(c, time.Now()), id)
		if e != nil {
			problem(w, 409, "頻道已存在或無法儲存")
			return
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			problem(w, 404, "找不到頻道")
			return
		}
	}
	respond(w, 200, Object{"id": id})
}
func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	_, e := s.Store.DB.Exec("DELETE FROM channels WHERE id=?", r.PathValue("id"))
	if e != nil {
		problem(w, 500, "無法刪除頻道")
		return
	}
	respond(w, 200, Object{"deleted": true})
}
func (s *Server) scans(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	rows, e := s.Store.DB.Query("SELECT id,channel,status,started,finished,result FROM scans ORDER BY started DESC LIMIT 200")
	if e != nil {
		problem(w, 500, "無法讀取掃描紀錄")
		return
	}
	defer rows.Close()
	out := []Object{}
	for rows.Next() {
		var id, channel, status, started, result string
		var finished any
		rows.Scan(&id, &channel, &status, &started, &finished, &result)
		v := Object{}
		json.Unmarshal([]byte(result), &v)
		v["id"] = id
		v["channel_id"] = channel
		v["status"] = status
		v["started_at"] = started
		v["finished_at"] = finished
		out = append(out, v)
	}
	respond(w, 200, Object{"scans": out})
}
func (s *Server) beginScan(id string) (string, error) {
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	var doc string
	if e := s.Store.DB.QueryRow("SELECT document FROM channels WHERE id=?", id).Scan(&doc); e != nil {
		return "", e
	}
	var busy int
	s.Store.DB.QueryRow("SELECT count(*) FROM scans WHERE channel=? AND status='running'", id).Scan(&busy)
	if busy > 0 {
		return "", fmt.Errorf("頻道正在掃描")
	}
	scan := secret()[:32]
	_, e := s.Store.DB.Exec("INSERT INTO scans(id,channel,status,started) VALUES(?,?,'running',?)", scan, id, now())
	if e != nil {
		return "", e
	}
	var c Channel
	json.Unmarshal([]byte(doc), &c)
	go s.executeScan(scan, c)
	return scan, nil
}
func (s *Server) scanChannel(w http.ResponseWriter, r *http.Request) {
	if !s.writer(w, r) {
		return
	}
	id, e := s.beginScan(r.PathValue("id"))
	if e != nil {
		problem(w, 409, "找不到頻道或已有掃描進行中")
		return
	}
	respond(w, 202, Object{"scan_id": id})
}

type boundedBuffer struct{ bytes.Buffer }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 32<<20 {
		return 0, fmt.Errorf("scan output too large")
	}
	return b.Buffer.Write(p)
}
func (s *Server) executeScan(id string, c Channel) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	discovered := map[string]Object{}
	var failure error
	for _, tab := range []string{"videos", "streams"} {
		cmd := exec.CommandContext(ctx, "yt-dlp", "--ignore-config", "--skip-download", "--no-warnings", "--dump-json", "--playlist-end", strconv.Itoa(c.Limit), "--match-filter", "!is_live & !is_upcoming", strings.TrimRight(c.URL, "/")+"/"+tab)
		var out boundedBuffer
		cmd.Stdout = &out
		cmd.Stderr = &bytes.Buffer{}
		err := cmd.Run()
		if err != nil {
			failure = fmt.Errorf("YouTube 掃描失敗，請檢查 yt-dlp、頻道與網路連線")
		}
		for _, line := range strings.Split(out.String(), "\n") {
			v := Object{}
			if json.Unmarshal([]byte(line), &v) != nil {
				continue
			}
			video := str(v["id"])
			date := str(v["upload_date"])
			published, e := time.Parse("20060102", date)
			if !videoID.MatchString(video) || e != nil || published.Before(time.Now().AddDate(0, 0, -c.Lookback)) || v["is_live"] == true || v["is_upcoming"] == true || v["live_status"] == "post_live" {
				continue
			}
			text := strings.ToLower(str(v["title"]) + " " + str(v["description"]))
			matched := len(c.Keywords) == 0
			for _, keyword := range c.Keywords {
				if strings.Contains(text, strings.ToLower(keyword)) {
					matched = true
				}
			}
			if !matched {
				continue
			}
			discovered[video] = v
		}
	}
	ids := []string{}
	for video := range discovered {
		ids = append(ids, video)
	}
	sort.Slice(ids, func(i, j int) bool {
		return str(discovered[ids[i]]["upload_date"]) > str(discovered[ids[j]]["upload_date"])
	})
	if len(ids) > c.Limit {
		ids = ids[:c.Limit]
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	queued := 0
	for _, video := range ids {
		var n int
		s.Store.DB.QueryRow("SELECT count(*) FROM videos WHERE id=?", video).Scan(&n)
		if n == 0 {
			if e := s.Store.queue(video); e == nil {
				queued++
			}
		}
	}
	status := "complete"
	result := Object{"discovered": len(ids), "queued": queued}
	if failure != nil {
		status = "failed"
		result["error"] = failure.Error()
	}
	s.Store.DB.Exec("UPDATE scans SET status=?,finished=?,result=? WHERE id=?", status, now(), encoded(result), id)
}
func (s *Server) RunScheduler(ctx context.Context) {
	s.Store.DB.Exec("UPDATE scans SET status='interrupted',finished=?,result='{"+`"error":"服務重新啟動，先前掃描已中止"`+"}' WHERE status='running'", now())
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick()
		}
	}
}
func (s *Server) tick() {
	s.Store.mu.Lock()
	s.reap()
	rows, e := s.Store.DB.Query("SELECT id,document,next_scan FROM channels WHERE next_scan<=?", now())
	if e != nil {
		s.Store.mu.Unlock()
		return
	}
	type due struct{ id, doc, next string }
	items := []due{}
	for rows.Next() {
		var v due
		rows.Scan(&v.id, &v.doc, &v.next)
		items = append(items, v)
	}
	rows.Close()
	s.Store.mu.Unlock()
	for _, v := range items {
		var c Channel
		if json.Unmarshal([]byte(v.doc), &c) != nil {
			continue
		}
		if c.Enabled {
			s.beginScan(v.id)
		}
		s.Store.DB.Exec("UPDATE channels SET next_scan=?,last_slot=? WHERE id=?", nextScan(c, time.Now()), v.next, v.id)
	}
}
