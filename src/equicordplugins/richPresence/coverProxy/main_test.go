/*
 * Vencord, a Discord client mod
 * Copyright (c) 2026 Vendicated and contributors
 * SPDX-License-Identifier: GPL-3.0-or-later
 */

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func TestSignMatchesPlugin(t *testing.T) {
	// Vector produced by the plugin's signCoverPath (WebCrypto HMAC-SHA256, 16 bytes, base64url).
	if got, want := sign(testSecret, "1800000000", "al-abc123_6789"), "FFyNnFBVxh_aZJ9azl2mnA"; got != want {
		t.Fatalf("sign = %q, want %q", got, want)
	}
}

func TestLoadConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.env")
	os.WriteFile(path, []byte("# comment\n\nCP_TEST_A = from-file\nCP_TEST_B=pa=ss word\nCP_TEST_C=from-file\n"), 0o600)
	t.Setenv("CP_TEST_A", "")
	t.Setenv("CP_TEST_B", "")
	os.Unsetenv("CP_TEST_A")
	os.Unsetenv("CP_TEST_B")
	t.Setenv("CP_TEST_C", "from-env")

	if err := loadConfigFile(path); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"CP_TEST_A": "from-file", "CP_TEST_B": "pa=ss word", "CP_TEST_C": "from-env"} {
		if got := os.Getenv(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if err := loadConfigFile(filepath.Join(t.TempDir(), "missing.env")); err != nil {
		t.Errorf("missing file: %v", err)
	}
	os.WriteFile(path, []byte("NOPE\n"), 0o600)
	if err := loadConfigFile(path); err == nil {
		t.Error("malformed line: expected error")
	}
}

func TestServeCover(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/rest/getCoverArt" || q.Get("u") != "alice" || q.Get("t") == "" || q.Get("size") != "512" || q.Get("f") != "json" {
			t.Errorf("unexpected upstream request %s", r.URL)
		}
		switch q.Get("id") {
		case "svg":
			w.Header().Set("Content-Type", "image/svg+xml")
		case "missing":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"subsonic-response":{"status":"failed","error":{"code":70,"message":"Artwork not found"}}}`)
			return
		default:
			w.Header().Set("Content-Type", "image/png")
		}
		io.WriteString(w, "PNGDATA")
	}))
	defer upstream.Close()

	ndURL, _ := url.Parse(upstream.URL)
	p := &proxy{
		secret: testSecret, ndURL: ndURL, ndUser: "alice", ndPass: "hunter2",
		size: "512", maxTTL: 86400, maxBytes: 1 << 20, client: upstream.Client(),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /c/{exp}/{id}/{sig}", p.serveCover)

	now := time.Now().Unix()
	path := func(exp int64, id string) string {
		e := strconv.FormatInt(exp, 10)
		return "/c/" + e + "/" + id + "/" + sign(testSecret, e, id)
	}

	cases := []struct {
		name, path string
		status     int
	}{
		{"valid", path(now+300, "al-abc_123"), http.StatusOK},
		{"expired", path(now-1, "al-abc_123"), http.StatusNotFound},
		{"beyond max ttl", path(now+90000, "al-abc_123"), http.StatusNotFound},
		{"bad signature", "/c/" + strconv.FormatInt(now+300, 10) + "/al-abc_123/AAAAAAAAAAAAAAAAAAAAAA", http.StatusNotFound},
		{"signature for other id", "/c/" + strconv.FormatInt(now+300, 10) + "/al-other/" + sign(testSecret, strconv.FormatInt(now+300, 10), "al-abc_123"), http.StatusNotFound},
		{"bad id charset", path(now+300, "al.abc"), http.StatusNotFound},
		{"disallowed content type", path(now+300, "svg"), http.StatusBadGateway},
		{"subsonic error", path(now+300, "missing"), http.StatusBadGateway},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.name, rec.Code, c.status)
		}
		if c.status == http.StatusOK && (rec.Body.String() != "PNGDATA" || rec.Header().Get("Content-Type") != "image/png") {
			t.Errorf("%s: unexpected response %q %q", c.name, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}
}
