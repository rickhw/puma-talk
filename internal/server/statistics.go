package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"
)

// RefreshStatistics uses the same public YouTube metadata source as the Python CLI.
// A failed fetch preserves the last successful counts and fetchedAt timestamp.
func (s *Store) RefreshStatistics(ctx context.Context) (int, int, error) {
	videos, e := s.records()
	if e != nil {
		return 0, 0, e
	}
	success, failed := 0, 0
	for _, v := range videos {
		if ctx.Err() != nil {
			return success, failed, ctx.Err()
		}
		id := str(v["id"])
		if !videoID.MatchString(id) {
			continue
		}
		job, cancel := context.WithTimeout(ctx, 90*time.Second)
		cmd := exec.CommandContext(job, "yt-dlp", "--ignore-config", "--skip-download", "--no-playlist", "--dump-single-json", "https://www.youtube.com/watch?v="+id)
		var output boundedBuffer
		cmd.Stdout = &output
		cmd.Stderr = &bytes.Buffer{}
		err := cmd.Run()
		cancel()
		info := Object{}
		if err == nil {
			err = json.Unmarshal(output.Bytes(), &info)
		}
		s.mu.Lock()
		latest, readErr := s.record(id)
		if readErr != nil {
			s.mu.Unlock()
			return success, failed, readErr
		}
		stats := obj(latest["statistics"])
		if err != nil || info["id"] != id {
			failed++
			stats["status"] = "stale"
			stats["lastAttemptAt"] = now()
		} else {
			for key, source := range map[string]string{"views": "view_count", "likes": "like_count", "comments": "comment_count"} {
				if value, ok := info[source].(float64); ok && value >= 0 {
					stats[key] = value
				} else {
					stats[key] = nil
				}
			}
			stats["fetchedAt"] = now()
			stats["status"] = "fresh"
			success++
		}
		latest["statistics"] = stats
		_, err = s.DB.Exec("UPDATE videos SET document=?,updated=? WHERE id=?", encoded(latest), now(), id)
		s.mu.Unlock()
		if err != nil {
			return success, failed, fmt.Errorf("statistics save: %w", err)
		}
	}
	return success, failed, nil
}
