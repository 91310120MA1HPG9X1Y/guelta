package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfig(t *testing.T) {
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
