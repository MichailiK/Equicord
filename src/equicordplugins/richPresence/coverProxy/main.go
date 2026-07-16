/*
 * Vencord, a Discord client mod
 * Copyright (c) 2026 Vendicated and contributors
 * SPDX-License-Identifier: GPL-3.0-or-later
 */

package main

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

var allowedTypes = map[string]bool{
	"image/jpeg": true,
	"image/png":  true,
	"image/webp": true,
	"image/gif":  true,
	"image/avif": true,
}

type proxy struct {
	secret   string
	ndURL    *url.URL
	ndUser   string
	ndPass   string
	size     string
	maxTTL   int64
	maxBytes int64
	client   *http.Client
}

func sign(secret, exp, id string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(exp + "/" + id))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

func (p *proxy) serveCover(w http.ResponseWriter, r *http.Request) {
	expStr, id, sig := r.PathValue("exp"), r.PathValue("id"), r.PathValue("sig")
	exp, err := strconv.ParseInt(expStr, 10, 64)
	now := time.Now().Unix()
	if err != nil || exp < now || exp > now+p.maxTTL || !idPattern.MatchString(id) ||
		!hmac.Equal([]byte(sig), []byte(sign(p.secret, expStr, id))) {
		http.NotFound(w, r)
		return
	}

	saltBytes := make([]byte, 8)
	rand.Read(saltBytes)
	salt := hex.EncodeToString(saltBytes)
	token := md5.Sum([]byte(p.ndPass + salt))
	upstream := p.ndURL.JoinPath("rest", "getCoverArt")
	upstream.RawQuery = url.Values{
		"id":   {id},
		"size": {p.size},
		"u":    {p.ndUser},
		"t":    {hex.EncodeToString(token[:])},
		"s":    {salt},
		"v":    {"1.16.1"},
		"c":    {"equicord-cover-proxy"},
		"f":    {"json"},
	}.Encode()

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream.String(), nil)
	if err != nil {
		log.Printf("cover %s: building request: %v", id, err)
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	res, err := p.client.Do(req)
	if err != nil {
		log.Printf("cover %s: upstream unreachable", id)
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()

	contentType := res.Header.Get("Content-Type")
	if res.StatusCode != http.StatusOK || !allowedTypes[contentType] {
		var subsonic struct {
			Response struct {
				Error struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			} `json:"subsonic-response"`
		}
		json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&subsonic)
		e := subsonic.Response.Error
		log.Printf("cover %s: upstream returned %d %q, subsonic error %d: %s", id, res.StatusCode, contentType, e.Code, e.Message)
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, p.maxBytes+1))
	if err != nil || int64(len(body)) > p.maxBytes {
		log.Printf("cover %s: upstream body unreadable or larger than %d bytes", id, p.maxBytes)
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}

	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", fmt.Sprintf("public, max-age=%d, immutable", exp-now))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	w.Write(body)
}

func readSecret(name string) (string, error) {
	if file := os.Getenv(name + "_FILE"); file != "" {
		b, err := os.ReadFile(file)
		return strings.TrimSpace(string(b)), err
	}
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("%s or %s_FILE must be set", name, name)
}

func loadConfigFile(path string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("%s:%d: expected KEY=VALUE", path, i+1)
		}
		key = strings.TrimSpace(key)
		if _, set := os.LookupEnv(key); !set {
			os.Setenv(key, strings.TrimSpace(value))
		}
	}
	return nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func newProxy(secret string) (*proxy, error) {
	ndURL, err := url.Parse(os.Getenv("NAVIDROME_URL"))
	if err != nil || (ndURL.Scheme != "http" && ndURL.Scheme != "https") || ndURL.Host == "" {
		return nil, errors.New("NAVIDROME_URL must be an http(s) URL")
	}
	ndUser := os.Getenv("NAVIDROME_USER")
	if ndUser == "" {
		return nil, errors.New("NAVIDROME_USER must be set")
	}
	ndPass, err := readSecret("NAVIDROME_PASSWORD")
	if err != nil {
		return nil, err
	}
	size, err := strconv.Atoi(envOr("COVER_SIZE", "512"))
	if err != nil || size < 1 {
		return nil, errors.New("COVER_SIZE must be a positive integer")
	}
	maxTTL, err := time.ParseDuration(envOr("MAX_TTL", "24h"))
	if err != nil || maxTTL <= 0 {
		return nil, errors.New("MAX_TTL must be a positive duration like 24h")
	}
	maxBytes, err := strconv.ParseInt(envOr("MAX_BYTES", "10485760"), 10, 64)
	if err != nil || maxBytes < 1 {
		return nil, errors.New("MAX_BYTES must be a positive integer")
	}
	return &proxy{
		secret:   secret,
		ndURL:    ndURL,
		ndUser:   ndUser,
		ndPass:   ndPass,
		size:     strconv.Itoa(size),
		maxTTL:   int64(maxTTL.Seconds()),
		maxBytes: maxBytes,
		client:   &http.Client{Timeout: 15 * time.Second},
	}, nil
}

func main() {
	genSecret := flag.Bool("gen-secret", false, "print a new random signing secret and exit")
	signID := flag.String("sign", "", "print a signed path for this cover art id, valid for 10 minutes, and exit")
	configPath := flag.String("config", "navidrome-cover-proxy.env", "KEY=VALUE config file, ignored if missing")
	flag.Parse()

	if *genSecret {
		b := make([]byte, 32)
		rand.Read(b)
		fmt.Println(base64.RawURLEncoding.EncodeToString(b))
		return
	}

	if err := loadConfigFile(*configPath); err != nil {
		log.Fatal(err)
	}

	secret, err := readSecret("SIGNING_SECRET")
	if err == nil && len(secret) < 32 {
		err = errors.New("SIGNING_SECRET must be at least 32 characters, generate one with -gen-secret")
	}
	if err != nil {
		log.Fatal(err)
	}

	if *signID != "" {
		exp := strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)
		fmt.Printf("/c/%s/%s/%s\n", exp, *signID, sign(secret, exp, *signID))
		return
	}

	p, err := newProxy(secret)
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /c/{exp}/{id}/{sig}", p.serveCover)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok\n")
	})

	srv := &http.Server{
		Addr:              envOr("LISTEN_ADDR", ":8080"),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Printf("listening on %s", srv.Addr)
	log.Fatal(srv.ListenAndServe())
}
