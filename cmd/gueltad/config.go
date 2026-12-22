package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"

	"guelta/internal/loader"
	"guelta/internal/server"
	"guelta/internal/spool"
)

type config struct {
	listen, adminListen string
	server              server.Config
	spool               spool.Options
	clickhouse          loader.Config
}

// Hyphens and dots are fine in an app ID; quotes and spaces are not.
var appID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func loadConfig(path string) (*config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var in struct {
		Listen      string `json:"listen"`
		AdminListen string `json:"admin_listen"`
		Prefix      string `json:"prefix"`
		ClickHouse  struct {
			URL      string `json:"url"`
			User     string `json:"user"`
			Password string `json:"password"`
		} `json:"clickhouse"`
		Spool struct {
			Dir   string `json:"dir"`
			MaxMB int64  `json:"max_mb"`
		} `json:"spool"`
		TrustedProxies []string      `json:"trusted_proxies"`
		CountryHeader  string        `json:"country_header"`
		Limits         server.Limits `json:"limits"`
		Apps           []struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		} `json:"apps"`
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	c := &config{
		listen:      cmp.Or(in.Listen, "127.0.0.1:8080"),
		adminListen: cmp.Or(in.AdminListen, "127.0.0.1:9090"),
		spool:       spool.Options{Dir: cmp.Or(in.Spool.Dir, "spool"), MaxBytes: cmp.Or(in.Spool.MaxMB, 2048) << 20},
		clickhouse: loader.Config{
			URL:  cmp.Or(in.ClickHouse.URL, "http://127.0.0.1:8123/"),
			User: in.ClickHouse.User,
			// The environment wins, so the file can stay free of secrets.
			Password: cmp.Or(os.Getenv("GUELTA_CLICKHOUSE_PASSWORD"), in.ClickHouse.Password),
		},
		server: server.Config{
			Prefix:        in.Prefix,
			CountryHeader: in.CountryHeader,
			Apps:          map[string]string{},
			Limits: server.Limits{
				IPPerSecond:  cmp.Or(in.Limits.IPPerSecond, 50),
				IPBurst:      cmp.Or(in.Limits.IPBurst, 500),
				AppPerSecond: cmp.Or(in.Limits.AppPerSecond, 200),
				AppBurst:     cmp.Or(in.Limits.AppBurst, 1000),
			},
		},
	}
	if p := in.Prefix; p != "" && (!strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "{} ")) {
		return nil, errors.New(`prefix must look like "/g", or be empty`)
	}
	if u, err := url.Parse(c.clickhouse.URL); err != nil || u.Host == "" {
		return nil, errors.New("clickhouse.url is not a valid URL")
	}
	if l := c.server.Limits; c.spool.MaxBytes < 0 || l.IPPerSecond < 0 || l.IPBurst < 1 || l.AppPerSecond < 0 || l.AppBurst < 1 {
		return nil, errors.New("limits must be positive")
	}
	for _, s := range in.TrustedProxies {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("trusted_proxies: %w", err)
		}
		c.server.TrustedProxies = append(c.server.TrustedProxies, p)
	}
	for _, a := range in.Apps {
		if !appID.MatchString(a.ID) || a.Key == "" {
			return nil, fmt.Errorf("app %q needs a simple id and a key", a.ID)
		}
		if _, dup := c.server.Apps[a.Key]; dup {
			return nil, fmt.Errorf("app %q reuses the key of another app", a.ID)
		}
		c.server.Apps[a.Key] = a.ID
	}
	if len(c.server.Apps) == 0 {
		return nil, errors.New("no apps configured")
	}
	return c, nil
}
