package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeySecret(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(p, []byte(`{}`), 0o600)
	t.Setenv(keySecretEnv, "0123456789abcdef0123456789abcdef")
	if c, err := loadConfig(p); err != nil || c.server.KeySecret == "" {
		t.Error("the app list should be optional with a secret:", err)
	}
	t.Setenv(keySecretEnv, "short")
	if _, err := loadConfig("../../gueltad.example.json"); err == nil {
		t.Error("accepted a short secret")
	}
}

func TestConfig(t *testing.T) {
	t.Setenv(keySecretEnv, "")
	c, err := loadConfig("../../gueltad.example.json")
	if err != nil || c.server.Apps["pk_demo"] != "demo" || c.server.Prefix != "/g" {
		t.Fatal(c, err)
	}
	for _, bad := range []string{
		`{}`,
		`{"typo":1,"apps":[{"id":"a","key":"k"}]}`,
		`{"prefix":"g/","apps":[{"id":"a","key":"k"}]}`,
		`{"apps":[{"id":"a","key":"k"},{"id":"b","key":"k"}]}`,
		`{"apps":[{"id":"a b","key":"k"}]}`,
		`{"trusted_proxies":["x"],"apps":[{"id":"a","key":"k"}]}`,
		`{"limits":{"ip_per_second":-1},"apps":[{"id":"a","key":"k"}]}`,
	} {
		p := filepath.Join(t.TempDir(), "c.json")
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := loadConfig(p); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
