package server

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

func finite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }
func validCategory(s string) bool {
	for _, c := range categories {
		if c == s {
			return true
		}
	}
	return false
}
func validateAnalysis(a, t Object, transcriptHash, sourceHash string) error {
	segments := list(t["segments"])
	if len(segments) == 0 || len(segments) > 100000 {
		return fmt.Errorf("逐字稿片段數無效")
	}
	positions := map[int]int{}
	previous := -1.
	chunks, size := 0, 0
	for i, v := range segments {
		seg := obj(v)
		id, ok := seg["id"].(float64)
		start, ok1 := seg["start"].(float64)
		end, ok2 := seg["end"].(float64)
		text := str(seg["text"])
		_, exists := positions[int(id)]
		if !ok || id != math.Trunc(id) || exists || !ok1 || !ok2 || !finite(start) || !finite(end) || start < 0 || start < previous || end < start || strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > 50000 {
			return fmt.Errorf("逐字稿格式無效")
		}
		positions[int(id)] = i
		previous = start
		n := utf8.RuneCountInString(text)
		if size > 0 && size+n > 6500 {
			chunks++
			size = 0
		}
		size += n
	}
	if size > 0 {
		chunks++
	}
	p := obj(a["provenance"])
	if t["source_sha256"] != sourceHash || p["transcript_sha256"] != transcriptHash || p["coverage"] != "full-transcript" || num(p["segments"]) != float64(len(segments)) || num(p["chunks"]) != float64(chunks) || p["engine"] != "mlx-lm" || t["engine"] != "mlx-whisper" || p["prompt_version"] != "puma-v1" || str(p["model"]) == "" || strings.TrimSpace(str(a["overview"])) == "" {
		return fmt.Errorf("來源指紋、引擎、提示詞或完整覆蓋範圍不符")
	}
	proof := func(v Object) error {
		firstID, ok := v["segment_id"].(float64)
		endID, ok2 := v["segment_end_id"].(float64)
		if !ok2 {
			endID = firstID
		}
		first, exists := positions[int(firstID)]
		last, exists2 := positions[int(endID)]
		if !ok || firstID != math.Trunc(firstID) || endID != math.Trunc(endID) || !exists || !exists2 || last < first || v["start"] != obj(segments[first])["start"] {
			return fmt.Errorf("引用時間或行號無效")
		}
		lines := []string{}
		for _, seg := range segments[first : last+1] {
			lines = append(lines, str(obj(seg)["text"]))
		}
		quote := str(v["quote"])
		if strings.TrimSpace(quote) == "" || !strings.Contains(strings.Join(lines, "\n"), quote) {
			return fmt.Errorf("引用文字與原文不符")
		}
		return nil
	}
	highlights := list(a["highlights"])
	if len(highlights) == 0 || len(highlights) > 1000 {
		return fmt.Errorf("摘要重點無效")
	}
	for _, h := range highlights {
		v := obj(h)
		if str(v["title"]) == "" || str(v["detail"]) == "" {
			return fmt.Errorf("摘要欄位無效")
		}
		if e := proof(v); e != nil {
			return e
		}
	}
	terms, ok := a["terms"].([]any)
	if !ok || len(terms) > 1000 {
		return fmt.Errorf("主題格式無效")
	}
	for _, term := range terms {
		v := obj(term)
		if !validCategory(str(v["category"])) || str(v["name_zh"]) == "" || str(v["definition"]) == "" || len(list(v["evidence"])) == 0 {
			return fmt.Errorf("主題欄位或分類無效")
		}
		for _, e := range list(v["evidence"]) {
			if err := proof(obj(e)); err != nil {
				return err
			}
		}
	}
	return nil
}
func validRun(body Object) bool {
	if len(encoded(body)) > 64000 {
		return false
	}
	n, ok := body["elapsed_seconds"].(float64)
	if !ok || n < 0 || n > 604800 || len(str(body["error"])) > 4000 {
		return false
	}
	for _, key := range []string{"stages", "versions", "cache"} {
		if v, exists := body[key]; exists {
			m, ok := v.(map[string]any)
			if !ok || len(m) > 100 {
				return false
			}
		}
	}
	stages := obj(body["stages"])
	if len(stages) > 32 {
		return false
	}
	for _, v := range stages {
		n, ok := v.(float64)
		if !ok || n < 0 || n > 604800 {
			return false
		}
	}
	return true
}
func runResult(job Job, body Object) Object {
	start, e := time.Parse(time.RFC3339Nano, job.Created)
	if e == nil {
		body["coordinator_elapsed_seconds"] = math.Max(0, time.Since(start).Seconds())
	}
	return body
}
func (s *Server) complete(w http.ResponseWriter, r *http.Request) {
	var body Object
	if !decode(w, r, &body) {
		return
	}
	if !validRun(body) {
		problem(w, 422, "耗時無效")
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	node, e := s.node(r)
	if e != nil {
		problem(w, 401, "需要有效節點憑證")
		return
	}
	job, e := s.leased(node, r.PathValue("id"), r.Header.Get("X-Job-Lease"), true)
	if e != nil {
		problem(w, 409, "租約已失效")
		return
	}
	if job.Status == "complete" {
		respond(w, 200, Object{"completed": true, "video_id": job.Video})
		return
	}
	staging := filepath.Join(s.Store.Dir, "incoming", job.ID)
	load := func(name string) (Object, []byte, error) {
		p, e := safeFile(staging, name)
		if e != nil {
			return nil, nil, e
		}
		f, e := os.Stat(p)
		if e != nil {
			return nil, nil, e
		}
		if f.Size() > 64<<20 {
			return nil, nil, fmt.Errorf("JSON 太大")
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return nil, nil, e
		}
		v := Object{}
		e = json.Unmarshal(b, &v)
		return v, b, e
	}
	analysis, _, e := load("analysis.json")
	if e != nil {
		problem(w, 422, "缺少有效 analysis.json")
		return
	}
	transcript, tb, e := load("transcript.json")
	if e != nil {
		problem(w, 422, "缺少有效 transcript.json")
		return
	}
	info, _, e := load("raw/source.info.json")
	if e != nil || info["id"] != job.Video || num(info["duration"]) <= 0 {
		problem(w, 422, "來源影片識別或長度不符")
		return
	}
	manifest, _, e := load("raw/manifest.json")
	if e != nil {
		problem(w, 422, "缺少來源校驗清單")
		return
	}
	source, e := os.Open(filepath.Join(staging, "raw/source.mp4"))
	if e != nil {
		problem(w, 422, "缺少原始影片")
		return
	}
	sourceHash := hashReader(source)
	source.Close()
	if e = validateAnalysis(analysis, transcript, digest(tb), sourceHash); e != nil {
		problem(w, 422, e.Error())
		return
	}
	for _, seg := range list(transcript["segments"]) {
		if num(obj(seg)["end"]) > num(info["duration"])+30 {
			problem(w, 422, "逐字稿超出影片長度")
			return
		}
	}
	files := list(manifest["files"])
	seen := map[string]bool{}
	if len(files) < 2 || len(files) > 30 {
		problem(w, 422, "來源校驗項目數無效")
		return
	}
	for _, f := range files {
		v := obj(f)
		name := str(v["name"])
		if strings.Contains(name, "/") || !artifactName("raw/"+name) || seen[name] {
			problem(w, 422, "來源校驗路徑無效")
			return
		}
		seen[name] = true
		p, e := safeFile(staging, "raw/"+name)
		if e != nil {
			problem(w, 422, "來源校驗路徑無效")
			return
		}
		file, e := os.Open(p)
		if e != nil {
			problem(w, 422, "來源清單缺檔")
			return
		}
		st, _ := file.Stat()
		hash := hashReader(file)
		file.Close()
		if float64(st.Size()) != num(v["bytes"]) || hash != v["sha256"] {
			problem(w, 422, "來源檔案指紋不符")
			return
		}
	}
	if !seen["source.mp4"] || !seen["source.info.json"] {
		problem(w, 422, "來源清單不完整")
		return
	}
	// Check the lease again after all I/O, before the atomic database promotion.
	if _, e = s.leased(node, job.ID, r.Header.Get("X-Job-Lease"), false); e != nil {
		problem(w, 409, "租約已失效")
		return
	}
	old, e := s.Store.record(job.Video)
	if e != nil {
		problem(w, 500, "找不到工作影片")
		return
	}
	date := str(info["upload_date"])
	if len(date) == 8 {
		date = date[:4] + "-" + date[4:6] + "-" + date[6:]
	}
	slug := str(old["slug"])
	if slug == "" {
		slug = date + "-video-" + digest([]byte(job.Video))[:12]
		if !slugID.MatchString(slug) {
			slug = "video-" + digest([]byte(job.Video))[:12]
		}
	}
	highlights := []Object{}
	for _, h := range list(analysis["highlights"]) {
		v := obj(h)
		end := v["start"]
		endID := v["segment_end_id"]
		if endID == nil {
			endID = v["segment_id"]
		}
		for _, seg := range list(transcript["segments"]) {
			if obj(seg)["id"] == endID {
				end = obj(seg)["end"]
			}
		}
		highlights = append(highlights, Object{"title": v["title"], "text": v["detail"], "start": v["start"], "end": end, "evidence": v["quote"], "citationStatus": "matched"})
	}
	keywords := []any{}
	category := "政治與公共事務"
	for _, term := range list(analysis["terms"]) {
		v := obj(term)
		if len(keywords) == 0 {
			category = str(v["category"])
		}
		if len(keywords) < 10 && !hasString(keywords, str(v["name_zh"])) {
			keywords = append(keywords, v["name_zh"])
		}
	}
	cues := []Object{}
	for _, seg := range list(transcript["segments"]) {
		v := obj(seg)
		cues = append(cues, Object{"start": v["start"], "end": v["end"], "text": v["text"]})
	}
	doc := Object{"artifactRun": job.ID, "id": job.Video, "slug": slug, "title": info["title"], "channel": info["channel"], "date": date, "duration": info["duration"], "sourceUrl": "https://www.youtube.com/watch?v=" + job.Video, "category": category, "transcript": cues, "keywords": keywords, "analysis": analysis, "article": Object{"lead": analysis["overview"], "highlights": highlights, "conclusion": "", "provenance": analysis["provenance"]}, "review": Object{"humanReviewed": false, "method": "local-ai"}, "statistics": Object{"views": info["view_count"], "likes": info["like_count"], "comments": info["comment_count"], "fetchedAt": now()}, "sourceScopeNote": "由原片本機 ASR 與 AI 整理，未完成全篇人工覆核；多人發言請搭配原片核對。"}
	root := filepath.Join(s.Store.Dir, "videos", job.Video)
	versionRoot := filepath.Join(root, "runs", job.ID)
	if e = os.MkdirAll(versionRoot, 0700); e != nil {
		problem(w, 500, "無法保存分析版本")
		return
	}
	// Publish immutable per-run files; database points to the result only after files exist.
	e = filepath.WalkDir(staging, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("不接受符號連結")
		}
		rel, _ := filepath.Rel(staging, p)
		if !artifactName(filepath.ToSlash(rel)) {
			return nil
		}
		dest := filepath.Join(versionRoot, rel)
		if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, src)
		closeErr := dst.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
	if e != nil {
		problem(w, 500, "無法保存分析檔案")
		return
	}
	body = runResult(job, body)
	body["model"] = obj(analysis["provenance"])["model"]
	body["asr_model"] = transcript["model"]
	body["prompt_version"] = "puma-v1"
	body["source_sha256"] = sourceHash
	body["transcript_sha256"] = digest(tb)
	if _, e = s.leased(node, job.ID, r.Header.Get("X-Job-Lease"), false); e != nil {
		problem(w, 409, "租約已失效")
		return
	}
	tx, e := s.Store.DB.Begin()
	if e != nil {
		problem(w, 500, "無法儲存分析")
		return
	}
	defer tx.Rollback()
	_, e = tx.Exec("UPDATE videos SET slug=?,status='complete',stage='分析完成',progress=100,error=NULL,document=?,updated=? WHERE id=?", slug, encoded(doc), now(), job.Video)
	if e == nil {
		_, e = tx.Exec("UPDATE jobs SET status='complete',finished=?,result=? WHERE id=?", now(), encoded(body), job.ID)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		problem(w, 500, "無法儲存分析")
		return
	}
	record := []byte(encoded(body))
	os.WriteFile(filepath.Join(versionRoot, "record.json"), record, 0600)
	respond(w, 200, Object{"completed": true, "video_id": job.Video})
}
