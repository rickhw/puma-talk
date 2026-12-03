package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	st, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { st.Close() })
	root := filepath.Join("..", "..")
	s, e := New(st, Config{PublicURL: "http://127.0.0.1:8080", PublicRead: true, WriteEmails: []string{"admin@example.org"}, WebDir: filepath.Join(root, "web"), StaticDir: filepath.Join(root, "dist"), WorkerDir: filepath.Join(root, "worker")})
	if e != nil {
		t.Fatal(e)
	}
	return s, s.Handler()
}
func request(h http.Handler, method, path string, body any, token string, headers ...string) *httptest.ResponseRecorder {
	var b []byte
	if v, ok := body.([]byte); ok {
		b = v
	} else if body != nil {
		b = []byte(encoded(body))
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, bytes.NewReader(b))
	if token != "" {
		if strings.HasPrefix(token, "session:") {
			r.AddCookie(&http.Cookie{Name: "puma_session", Value: strings.TrimPrefix(token, "session:")})
			r.Header.Set("Origin", "http://127.0.0.1:8080")
			r.Header.Set("X-CSRF-Token", "csrf")
		} else {
			r.Header.Set("Authorization", "Bearer "+token)
		}
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func document(t *testing.T, w *httptest.ResponseRecorder) Object {
	t.Helper()
	v := Object{}
	if e := json.Unmarshal(w.Body.Bytes(), &v); e != nil {
		t.Fatalf("invalid JSON %s", w.Body.String())
	}
	return v
}
func expect(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("got %d want %d: %s", w.Code, status, w.Body.String())
	}
}
func session(t *testing.T, s *Server, email string) string {
	t.Helper()
	token := secret()
	if _, e := s.Store.DB.Exec("INSERT INTO sessions VALUES(?,?,?,?)", digest([]byte(token)), email, "csrf", future(time.Hour)); e != nil {
		t.Fatal(e)
	}
	return "session:" + token
}
func readyNode(t *testing.T, s *Server, h http.Handler, admin string) (string, string) {
	t.Helper()
	res := request(h, "POST", "/api/nodes", Object{"name": "test node"}, admin)
	expect(t, res, 201)
	n := document(t, res)
	id := str(n["node_id"])
	enrolled := request(h, "POST", "/api/worker/enroll", n, "")
	expect(t, enrolled, 200)
	token := str(document(t, enrolled)["token"])
	expect(t, request(h, "POST", "/api/worker/enroll", n, ""), 401)
	expect(t, request(h, "POST", "/api/worker/heartbeat", Object{"capabilities": Object{"ready": true, "system": "Darwin", "machine": "arm64", "model": "local-test", "asr_model": "whisper-test"}}, token), 200)
	return id, token
}
func claimJob(t *testing.T, h http.Handler, token string) Object {
	t.Helper()
	w := request(h, "POST", "/api/worker/claim", nil, token)
	expect(t, w, 200)
	return document(t, w)
}
func uploadArtifact(t *testing.T, h http.Handler, token string, j Object, name string, b []byte) {
	t.Helper()
	expect(t, request(h, "PUT", "/api/worker/jobs/"+str(j["job_id"])+"/artifacts/"+name, b, token, "X-Job-Lease", str(j["lease"]), "X-Artifact-SHA256", digest(b)), 200)
}
func TestRolesCSRFAndDirectURLs(t *testing.T) {
	s, h := testServer(t)
	admin := session(t, s, "admin@example.org")
	reader := session(t, s, "reader@example.org")
	expect(t, request(h, "GET", "/api/nodes", nil, ""), 401)
	expect(t, request(h, "GET", "/api/nodes", nil, reader), 403)
	expect(t, request(h, "POST", "/api/videos", Object{"url": "4dIMaWvxlug"}, admin, "X-CSRF-Token", "bad"), 403)
	expect(t, request(h, "POST", "/api/videos", Object{"url": "4dIMaWvxlug"}, admin, "Origin", "https://attacker.example"), 403)
	expect(t, request(h, "POST", "/api/videos", Object{"url": "https://attacker.example/watch?v=4dIMaWvxlug"}, admin), 422)
	expect(t, request(h, "POST", "/api/videos", Object{"url": "https://youtu.be/4dIMaWvxlug"}, admin), 202)
	expect(t, request(h, "POST", "/api/videos", Object{"url": "4dIMaWvxlug"}, admin), 202)
	var n int
	s.Store.DB.QueryRow("SELECT count(*) FROM videos").Scan(&n)
	if n != 1 {
		t.Fatal("dedup failed")
	}
	expect(t, request(h, "POST", "/api/videos/4dIMaWvxlug/retry", nil, admin), 409)
	v := document(t, request(h, "GET", "/api/videos/4dIMaWvxlug", nil, ""))
	if len(list(v["files"])) != 0 || len(list(v["runs"])) != 0 {
		t.Fatal("private lists exposed")
	}
	expect(t, request(h, "GET", "/api/videos/4dIMaWvxlug/files/legacy/%2e%2e/runs/secret.json", nil, reader), 400)
	expect(t, request(h, "GET", "/api/videos/4dIMaWvxlug/files/runs/secret.json", nil, reader), 403)
	expect(t, request(h, "GET", "/api/videos/4dIMaWvxlug/files/transcript.json", nil, ""), 401)
}
func TestYouTubeParsing(t *testing.T) {
	for _, u := range []string{"4dIMaWvxlug", "https://youtube.com/watch?v=4dIMaWvxlug&t=5", "https://youtu.be/4dIMaWvxlug", "https://www.youtube.com/shorts/4dIMaWvxlug", "https://youtube.com/live/4dIMaWvxlug"} {
		if youtubeID(u) != "4dIMaWvxlug" {
			t.Fatal(u)
		}
	}
	for _, u := range []string{"https://youtube.com.attacker.org/watch?v=4dIMaWvxlug", "https://youtube.com@attacker.org/watch?v=4dIMaWvxlug", "file:///4dIMaWvxlug", "https://youtu.be/4dIMaWvxlug/extra"} {
		if youtubeID(u) != "" {
			t.Fatal(u)
		}
	}
}
func TestLeasesRevocationAndCheckpoints(t *testing.T) {
	s, h := testServer(t)
	admin := session(t, s, "admin@example.org")
	id, token := readyNode(t, s, h, admin)
	s.Store.queue("4dIMaWvxlug")
	j := claimJob(t, h, token)
	expect(t, request(h, "POST", "/api/worker/claim", nil, token), 409)
	uploadArtifact(t, h, token, j, "transcript.txt", []byte("checkpoint"))
	expect(t, request(h, "PUT", "/api/worker/jobs/"+str(j["job_id"])+"/artifacts/analysis.json", []byte("bad"), token, "X-Job-Lease", str(j["lease"]), "X-Artifact-SHA256", strings.Repeat("0", 64)), 422)
	s.Store.DB.Exec("UPDATE jobs SET expires=? WHERE id=?", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), j["job_id"])
	expect(t, request(h, "POST", "/api/worker/jobs/"+str(j["job_id"])+"/fail", Object{"error": "stale"}, token, "X-Job-Lease", str(j["lease"])), 409)
	j2 := claimJob(t, h, token)
	if j2["job_id"] == j["job_id"] || len(list(j2["inputs"])) != 1 {
		t.Fatal("expired job not requeued with checkpoint")
	}
	w := request(h, "GET", "/api/worker/jobs/"+str(j2["job_id"])+"/input/transcript.txt", nil, token, "X-Job-Lease", str(j2["lease"]))
	expect(t, w, 200)
	if w.Body.String() != "checkpoint" {
		t.Fatal(w.Body.String())
	}
	expect(t, request(h, "PUT", "/api/nodes/"+id, Object{"enabled": false}, admin), 200)
	expect(t, request(h, "POST", "/api/worker/heartbeat", Object{"capabilities": Object{"ready": false}}, token), 401)
	v, _ := s.Store.record("4dIMaWvxlug")
	if v["status"] != "queued" {
		t.Fatal(v["status"])
	}
}
func TestChunkedUploadAndHash(t *testing.T) {
	s, h := testServer(t)
	admin := session(t, s, "admin@example.org")
	_, token := readyNode(t, s, h, admin)
	s.Store.queue("4dIMaWvxlug")
	j := claimJob(t, h, token)
	data := []byte("firstsecond")
	base := "/api/worker/jobs/" + str(j["job_id"]) + "/chunks/audio.wav"
	for i, part := range [][]byte{data[:5], data[5:]} {
		offset := 0
		if i == 1 {
			offset = 5
		}
		w := request(h, "PUT", base+fmt.Sprintf("?offset=%d&total=%d", offset, len(data)), part, token, "X-Job-Lease", str(j["lease"]), "X-Artifact-SHA256", digest(data), "X-Chunk-SHA256", digest(part))
		expect(t, w, 200)
	}
	b, e := os.ReadFile(filepath.Join(s.Store.Dir, "incoming", str(j["job_id"]), "audio.wav"))
	if e != nil || !bytes.Equal(b, data) {
		t.Fatal("chunk assembly failed", e)
	}
}
func TestValidatedCompletionAndRejection(t *testing.T) {
	s, h := testServer(t)
	admin := session(t, s, "admin@example.org")
	_, token := readyNode(t, s, h, admin)
	s.Store.queue("4dIMaWvxlug")
	j := claimJob(t, h, token)
	raw := []byte("fake test media; no inference")
	info := []byte(encoded(Object{"id": "4dIMaWvxlug", "title": "測試公開對話", "channel": "test", "duration": 30, "upload_date": "20261202"}))
	tr := Object{"engine": "mlx-whisper", "model": "test", "source_sha256": digest(raw), "segments": []any{Object{"id": 0, "start": 1, "end": 3, "text": "這是原文證據"}}}
	tb := []byte(encoded(tr))
	a := Object{"overview": "摘要", "highlights": []any{Object{"title": "重點", "detail": "保留原文範圍", "start": 1, "segment_id": 0, "segment_end_id": 0, "quote": "這是原文證據"}}, "terms": []any{}, "provenance": Object{"engine": "mlx-lm", "model": "test-model", "prompt_version": "puma-v1", "transcript_sha256": digest(tb), "coverage": "full-transcript", "segments": 1, "chunks": 1}}
	for name, b := range map[string][]byte{"raw/source.mp4": raw, "raw/source.info.json": info, "raw/manifest.json": []byte(encoded(Object{"files": []any{Object{"name": "source.mp4", "bytes": len(raw), "sha256": digest(raw)}, Object{"name": "source.info.json", "bytes": len(info), "sha256": digest(info)}}})), "transcript.json": tb} {
		uploadArtifact(t, h, token, j, name, b)
	}
	obj(list(a["highlights"])[0])["quote"] = "憑空編造"
	uploadArtifact(t, h, token, j, "analysis.json", []byte(encoded(a)))
	endpoint := "/api/worker/jobs/" + str(j["job_id"]) + "/complete"
	expect(t, request(h, "POST", endpoint, Object{"elapsed_seconds": 2}, token, "X-Job-Lease", str(j["lease"])), 422)
	v, _ := s.Store.record("4dIMaWvxlug")
	if v["status"] != "running" {
		t.Fatal("invalid result published")
	}
	obj(list(a["highlights"])[0])["quote"] = "這是原文證據"
	uploadArtifact(t, h, token, j, "analysis.json", []byte(encoded(a)))
	expect(t, request(h, "POST", endpoint, Object{"elapsed_seconds": 2}, token, "X-Job-Lease", str(j["lease"])), 200)
	expect(t, request(h, "POST", endpoint, Object{"elapsed_seconds": 2}, token, "X-Job-Lease", str(j["lease"])), 200)
	v, _ = s.Store.record("4dIMaWvxlug")
	if v["status"] != "complete" || str(v["slug"]) == "" {
		t.Fatal("valid result missing")
	}
	reader := session(t, s, "reader@example.org")
	file := request(h, "GET", "/api/videos/4dIMaWvxlug/files/transcript.json", nil, reader)
	expect(t, file, 200)
	expect(t, request(h, "GET", "/api/videos/4dIMaWvxlug/files/record.json", nil, reader), 403)
	detail := document(t, request(h, "GET", "/api/videos/4dIMaWvxlug", nil, reader))
	for _, f := range list(detail["files"]) {
		if obj(f)["path"] == "record.json" {
			t.Fatal("reader can see run audit record")
		}
	}
	article := request(h, "GET", "/interviews/"+str(v["slug"])+"/", nil, "")
	expect(t, article, 200)
	if !strings.Contains(article.Body.String(), `property="og:title" content="測試公開對話`) {
		t.Fatal("missing server-rendered OG")
	}
}
func TestModelsDeferAndRejectUnpinned(t *testing.T) {
	s, h := testServer(t)
	admin := session(t, s, "admin@example.org")
	id, token := readyNode(t, s, h, admin)
	config := Object{"model": Object{"source": "current"}, "whisper": Object{"source": "current"}}
	expect(t, request(h, "PUT", "/api/nodes/"+id+"/models", Object{"configuration": config}, admin), 202)
	expect(t, request(h, "POST", "/api/worker/claim", nil, token), 409)
	expect(t, request(h, "POST", "/api/worker/configuration", Object{"version": 1, "status": "applied"}, token), 200)
	config["model"] = Object{"source": "huggingface", "repo": "owner/model", "revision": "main"}
	expect(t, request(h, "PUT", "/api/nodes/"+id+"/models", Object{"configuration": config}, admin), 422)
	expect(t, request(h, "POST", "/api/worker/configuration", Object{"version": 0, "status": "applied"}, token), 409)
}
func TestScheduleAndChannelValidation(t *testing.T) {
	c := Channel{URL: "https://www.youtube.com/@test", Timezone: "Asia/Taipei", Times: []string{"06:00", "19:00"}, Weekdays: []int{1, 2, 3, 4, 5}, Lookback: 7, Limit: 20, Enabled: true}
	if e := validChannel(c); e != nil {
		t.Fatal(e)
	}
	after, _ := time.Parse(time.RFC3339, "2026-12-04T12:00:00Z")
	next := nextScan(c, after)
	if !strings.HasPrefix(next, "2026-12-06T22:00:00") {
		t.Fatal("weekend scheduling", next)
	}
	c.URL = "https://attacker.example/@test"
	if validChannel(c) == nil {
		t.Fatal("arbitrary scan source accepted")
	}
	c.URL = "https://www.youtube.com/@test"
	c.Timezone = "America/New_York"
	c.Times = []string{"02:30"}
	c.Weekdays = []int{0}
	after, _ = time.Parse(time.RFC3339, "2026-03-08T05:00:00Z")
	next = nextScan(c, after)
	if !strings.HasPrefix(next, "2026-03-15T06:30:00") {
		t.Fatal("nonexistent DST time", next)
	}
}
func TestNonpublicReading(t *testing.T) {
	s, _ := testServer(t)
	s.Config.PublicRead = false
	h := s.Handler()
	for _, path := range []string{"/api/videos", "/api/terms", "/data/interviews.json", "/interviews/test/", "/english-press/", "/rankings/views/"} {
		expect(t, request(h, "GET", path, nil, ""), 401)
	}
	expect(t, request(h, "GET", "/api/health", nil, ""), 200)
	expect(t, request(h, "GET", "/", nil, ""), 200)
}
func TestArchiveMigrationIsIdempotentAndPreservesBytes(t *testing.T) {
	s, _ := testServer(t)
	source := filepath.Join("..", "..", "data")
	var index struct{ Interviews []struct{ ID, Slug string } }
	if e := readJSON(filepath.Join(source, "index.json"), &index); e != nil {
		t.Fatal(e)
	}
	n, e := s.Store.Import(source)
	if e != nil || n != len(index.Interviews) {
		t.Fatal(n, e)
	}
	n, e = s.Store.Import(source)
	if e != nil || n != 0 {
		t.Fatal(n, e)
	}
	row := index.Interviews[0]
	for _, file := range []string{"metadata.json", "transcript.json", "editorial.json", "article.json", "statistics.json", "cover.json"} {
		before, _ := os.ReadFile(filepath.Join(source, row.Slug, file))
		after, _ := os.ReadFile(filepath.Join(s.Store.Dir, "videos", row.ID, "legacy", file))
		if !bytes.Equal(before, after) {
			t.Fatal("migration changed source", file)
		}
	}
	s.Store.DB.Exec("UPDATE videos SET source_hash='different' WHERE id=?", row.ID)
	if _, e = s.Store.Import(source); e == nil {
		t.Fatal("conflicting migration silently overwrote runtime")
	}
}

func TestStatisticsPreserveFailureAndMissingCounts(t *testing.T) {
	s, _ := testServer(t)
	s.Store.queue("4dIMaWvxlug")
	bin := t.TempDir()
	script := filepath.Join(bin, "yt-dlp")
	if e := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' '{\"id\":\"4dIMaWvxlug\",\"view_count\":123,\"like_count\":0}'\n"), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ok, failed, e := s.Store.RefreshStatistics(context.Background())
	if e != nil || ok != 1 || failed != 0 {
		t.Fatal(ok, failed, e)
	}
	v, _ := s.Store.record("4dIMaWvxlug")
	stats := obj(v["statistics"])
	if num(stats["views"]) != 123 || stats["likes"] != float64(0) || stats["comments"] != nil {
		t.Fatal(stats)
	}
	stamp := stats["fetchedAt"]
	os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0700)
	ok, failed, e = s.Store.RefreshStatistics(context.Background())
	if e != nil || ok != 0 || failed != 1 {
		t.Fatal(ok, failed, e)
	}
	v, _ = s.Store.record("4dIMaWvxlug")
	stats = obj(v["statistics"])
	if stats["views"] != float64(123) || stats["likes"] != float64(0) || stats["fetchedAt"] != stamp || stats["status"] != "stale" {
		t.Fatal(stats)
	}
}

func TestPublicModelIdentityDoesNotLeakNodePaths(t *testing.T) {
	v := Object{"error": "cannot read /private/user/audio.wav", "article": Object{"provenance": Object{"model": "/private/user/models/real-model", "model_source": Object{"source": "local", "path": "/private/user/models/real-model"}}}}
	publicVideo(v)
	p := obj(obj(v["article"])["provenance"])
	if strings.Contains(str(v["error"]), "/private/") {
		t.Fatal("private failure path exposed")
	}
	if p["model"] != "real-model" || p["model_source"] != nil {
		t.Fatal(p)
	}
}
