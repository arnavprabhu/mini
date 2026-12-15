package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestVersionNewer(t *testing.T) {
	cases := []struct {
		latest, cur string
		want        bool
	}{
		{"v0.5.0", "v0.4.0", true},
		{"v1.0.0", "v0.9.9", true},
		{"v0.4.1", "v0.4.0", true},
		{"0.5.0", "0.4.0", true},
		{"v0.5.0", "v0.5.0", false},
		{"v0.4.0", "v0.5.0", false},
		{"v0.5.0", "v0.5.0-rc1", true},
		{"v0.5.0-rc1", "v0.5.0", false},
		{"v0.5.0", "dev", false},
		{"dev", "v0.4.0", false},
		{"", "v0.4.0", false},
	}
	for _, tc := range cases {
		if got := versionNewer(tc.latest, tc.cur); got != tc.want {
			t.Errorf("versionNewer(%q, %q) = %v, want %v", tc.latest, tc.cur, got, tc.want)
		}
	}
}

func TestUpdateAssetName(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch, want string
	}{
		{"darwin", "arm64", "mini-darwin-arm64"},
		{"darwin", "amd64", "mini-darwin-amd64"},
		{"linux", "arm64", "mini-linux-arm64"},
		{"linux", "amd64", "mini-linux-amd64"},
		{"windows", "arm64", "mini-windows-arm64.exe"},
		{"windows", "amd64", "mini-windows-amd64.exe"},
	} {
		got, err := updateAssetName(tc.goos, tc.goarch)
		if err != nil || got != tc.want {
			t.Errorf("updateAssetName(%s, %s) = %q, %v; want %q", tc.goos, tc.goarch, got, err, tc.want)
		}
	}
	if _, err := updateAssetName("freebsd", "amd64"); err == nil {
		t.Error("unsupported platform accepted")
	}
}

func TestFetchLatestVersionAndFallback(t *testing.T) {
	oldAPI, oldDL := updateAPIURL, updateDownloadURL
	t.Cleanup(func() { updateAPIURL, updateDownloadURL = oldAPI, oldDL })
	t.Setenv("MINI_DOWNLOAD_URL", "")

	t.Run("API", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"tag_name":"v0.5.0"}`)
		}))
		defer srv.Close()
		updateAPIURL = srv.URL
		tag, err := fetchLatestVersion(context.Background())
		if err != nil || tag != "v0.5.0" {
			t.Fatalf("tag=%q err=%v", tag, err)
		}
	})

	t.Run("redirect fallback on API rate limit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api" {
				http.Error(w, "rate limit", http.StatusForbidden)
				return
			}
			if r.URL.Path == "/releases/latest" {
				w.Header().Set("Location", "https://github.com/arnavprabhu/mini/releases/tag/v0.6.0")
				w.WriteHeader(http.StatusFound)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		updateAPIURL = srv.URL + "/api"
		updateDownloadURL = srv.URL + "/releases"
		tag, err := fetchLatestVersion(context.Background())
		if err != nil || tag != "v0.6.0" {
			t.Fatalf("fallback tag=%q err=%v", tag, err)
		}
	})
}

func TestParseChecksum(t *testing.T) {
	data := "AABBCC  mini-linux-amd64\r\n112233  mini-darwin-arm64\r\n"
	got, err := parseChecksum(data, "mini-linux-amd64")
	if err != nil || got != "aabbcc" {
		t.Errorf("got=%q err=%v", got, err)
	}
	if _, err := parseChecksum(data, "missing"); err == nil {
		t.Error("missing asset accepted")
	}
}

func TestRunUpdate(t *testing.T) {
	cfgTestSetup(t)
	oldAPI, oldDL, oldVer := updateAPIURL, updateDownloadURL, version
	t.Cleanup(func() { updateAPIURL, updateDownloadURL, version = oldAPI, oldDL, oldVer })
	t.Setenv("MINI_DOWNLOAD_URL", "")
	t.Setenv("MINI_VERSION", "")

	asset, err := updateAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	newBin := []byte("#!/bin/sh\necho updated-v0.5.0\n")
	sum := sha256.Sum256(newBin)
	goodChecksum := hex.EncodeToString(sum[:]) + "  " + asset + "\n"
	badChecksum := strings.Repeat("0", 64) + "  " + asset + "\n"
	serveBad := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			fmt.Fprint(w, `{"tag_name":"v0.5.0"}`)
		case "/releases/download/v0.5.0/checksums.txt":
			if serveBad {
				fmt.Fprint(w, badChecksum)
			} else {
				fmt.Fprint(w, goodChecksum)
			}
		case "/releases/download/v0.5.0/" + asset:
			w.Write(newBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	updateAPIURL = srv.URL + "/api"
	updateDownloadURL = srv.URL + "/releases"

	// Already up to date skips download.
	version = "v0.5.0"
	var out bytes.Buffer
	target := filepath.Join(t.TempDir(), "mini")
	if err := os.WriteFile(target, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runUpdate(context.Background(), "", target, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already up to date") {
		t.Errorf("out = %q", out.String())
	}
	if b, _ := os.ReadFile(target); string(b) != "old-binary" {
		t.Errorf("target changed when up to date: %q", b)
	}

	// Checksum mismatch fails without touching target.
	version = "v0.4.0"
	serveBad = true
	out.Reset()
	if err := runUpdate(context.Background(), "", target, &out); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("bad checksum err = %v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "old-binary" {
		t.Errorf("target changed after checksum mismatch: %q", b)
	}

	// Successful update verifies checksum and replaces target atomically.
	serveBad = false
	out.Reset()
	if err := runUpdate(context.Background(), "", target, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "updated mini: v0.4.0 -> v0.5.0") {
		t.Errorf("out = %q", out.String())
	}
	if b, _ := os.ReadFile(target); !bytes.Equal(b, newBin) {
		t.Errorf("updated binary = %q, want %q", b, newBin)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o111 == 0 {
			t.Errorf("updated binary not executable: mode %o", st.Mode().Perm())
		}
	}
	if c := updateReadCache(); c.Latest != "v0.5.0" {
		t.Errorf("cache after update = %+v", c)
	}
}

func TestUpdateNotice(t *testing.T) {
	cfgTestSetup(t)
	oldAPI, oldDL, oldWait := updateAPIURL, updateDownloadURL, updateCheckWait
	t.Cleanup(func() { updateAPIURL, updateDownloadURL, updateCheckWait = oldAPI, oldDL, oldWait })
	t.Setenv("MINI_NO_UPDATE_CHECK", "")

	// Dev build never notifies.
	if got := updateNotice("dev"); got != "" {
		t.Errorf("dev notice = %q", got)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"tag_name":"v0.5.0"}`)
	}))
	defer srv.Close()
	updateAPIURL = srv.URL
	updateDownloadURL = srv.URL
	updateCheckWait = 2 * time.Second

	// Opt-out via env var skips check.
	t.Setenv("MINI_NO_UPDATE_CHECK", "1")
	if got := updateNotice("v0.4.0"); got != "" || hits.Load() != 0 {
		t.Errorf("opt-out: got=%q hits=%d", got, hits.Load())
	}
	t.Setenv("MINI_NO_UPDATE_CHECK", "")

	// Cold cache fetches latest and shows notice.
	got := updateNotice("v0.4.0")
	want := "update available: v0.4.0 → v0.5.0 · run 'mini update'"
	if got != want || hits.Load() != 1 {
		t.Fatalf("cold cache: got=%q want=%q hits=%d", got, want, hits.Load())
	}

	// Fresh cache serves immediately without hitting network again.
	if got := updateNotice("v0.4.0"); got != want || hits.Load() != 1 {
		t.Fatalf("fresh cache: got=%q hits=%d", got, hits.Load())
	}

	// Up-to-date version produces no notice.
	if got := updateNotice("v0.5.0"); got != "" {
		t.Errorf("up-to-date notice = %q", got)
	}
}
