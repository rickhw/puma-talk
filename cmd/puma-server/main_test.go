package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretFileTakesPrecedence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "client-id")
	os.WriteFile(p, []byte("file-value\n"), 0600)
	t.Setenv("GOOGLE_CLIENT_ID_FILE", p)
	t.Setenv("GOOGLE_CLIENT_ID", "environment-value")
	v, e := secretSetting("GOOGLE_CLIENT_ID")
	if e != nil || v != "file-value" {
		t.Fatal("file precedence failed")
	}
}
func TestSecretFileFailsClosed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "missing")
	t.Setenv("GOOGLE_CLIENT_SECRET_FILE", p)
	t.Setenv("GOOGLE_CLIENT_SECRET", "fallback-secret")
	if _, e := secretSetting("GOOGLE_CLIENT_SECRET"); e == nil || strings.Contains(e.Error(), "fallback-secret") {
		t.Fatal("missing file did not fail safely")
	}
	os.WriteFile(p, []byte("\n"), 0600)
	if _, e := secretSetting("GOOGLE_CLIENT_SECRET"); e == nil {
		t.Fatal("empty file accepted")
	}
}
func TestSecretEnvironmentFallback(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID_FILE", "")
	t.Setenv("GOOGLE_CLIENT_ID", " env-value\n")
	v, e := secretSetting("GOOGLE_CLIENT_ID")
	if e != nil || v != "env-value" {
		t.Fatal("environment fallback failed")
	}
}
