package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Release endpoints and update-check timing (variables so tests can override them).
var (
	updateAPIURL      = "https://api.github.com/repos/arnavprabhu/mini/releases/latest"
	updateDownloadURL = "https://github.com/arnavprabhu/mini/releases"
	updateCheckTTL    = 6 * time.Hour
	updateCheckWait   = 350 * time.Millisecond
	updateClock       = time.Now
)

// updateCache records the last background release check on disk.
type updateCache struct {
	Latest    string `json:"latest"`
	CheckedAt int64  `json:"checked_at"`
}

// updateCachePath returns ~/.local/share/mini/update-check.json.
func updateCachePath() string {
	return filepath.Join(homeDir(), ".local", "share", "mini", "update-check.json")
}

// updateReadCache reads the cached update check; missing or invalid returns zero value.
func updateReadCache() updateCache {
	b, err := os.ReadFile(updateCachePath())
	if err != nil {
		return updateCache{}
	}
	var c updateCache
	if json.Unmarshal(b, &c) != nil {
		return updateCache{}
	}
	return c
}

// updateWriteCache writes the update check cache atomically.
func updateWriteCache(c updateCache) error {
	path := updateCachePath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "update-check-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// parseSemver parses [v]MAJOR.MINOR.PATCH[-pre] into numeric parts and whether it is a prerelease.
func parseSemver(v string) (major, minor, patch int, pre string, ok bool) {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	if i := strings.IndexByte(v, '-'); i >= 0 {
		pre, v = v[i+1:], v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return 0, 0, 0, "", false
	}
	a, err1 := strconv.Atoi(parts[0])
	b, err2 := strconv.Atoi(parts[1])
	c, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || a < 0 || b < 0 || c < 0 {
		return 0, 0, 0, "", false
	}
	return a, b, c, pre, true
}

// versionNewer reports whether latest is strictly newer than current.
// Returns false when either version is not valid semver (such as "dev").
func versionNewer(latest, current string) bool {
	la, lb, lc, lpre, lok := parseSemver(latest)
	ca, cb, cc, cpre, cok := parseSemver(current)
	if !lok || !cok {
		return false
	}
	if la != ca {
		return la > ca
	}
	if lb != cb {
		return lb > cb
	}
	if lc != cc {
		return lc > cc
	}
	// Stable release is newer than a prerelease of the same version.
	if cpre != "" && lpre == "" {
		return true
	}
	if cpre == "" && lpre != "" {
		return false
	}
	return lpre > cpre
}

// updateAssetName returns the GitHub release asset filename for goos/goarch.
func updateAssetName(goos, goarch string) (string, error) {
	switch goos {
	case "darwin", "linux":
		if goarch == "arm64" || goarch == "amd64" {
			return fmt.Sprintf("mini-%s-%s", goos, goarch), nil
		}
	case "windows":
		if goarch == "arm64" || goarch == "amd64" {
			return fmt.Sprintf("mini-windows-%s.exe", goarch), nil
		}
	}
	return "", fmt.Errorf("unsupported platform %s/%s", goos, goarch)
}

// updateBaseDownloadURL returns the base release URL, honoring MINI_DOWNLOAD_URL.
func updateBaseDownloadURL() string {
	u := updateDownloadURL
	if env := strings.TrimSpace(os.Getenv("MINI_DOWNLOAD_URL")); env != "" {
		u = env
	}
	return strings.TrimRight(u, "/")
}

// fetchLatestVersion returns the latest release tag from GitHub (API with redirect fallback).
func fetchLatestVersion(ctx context.Context) (string, error) {
	if tag, err := fetchLatestFromAPI(ctx); err == nil && tag != "" {
		return tag, nil
	}
	return fetchLatestFromRedirect(ctx)
}

// fetchLatestFromAPI queries the GitHub latest-release JSON API.
func fetchLatestFromAPI(ctx context.Context) (string, error) {
	if updateAPIURL == "" {
		return "", errors.New("API URL empty")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, updateAPIURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mini/"+version)
	resp, err := apiClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&payload); err != nil {
		return "", err
	}
	tag := strings.TrimSpace(payload.TagName)
	if tag == "" {
		return "", errors.New("empty tag_name")
	}
	return tag, nil
}

// fetchLatestFromRedirect resolves <downloadURL>/latest without following redirects to read the tag.
func fetchLatestFromRedirect(ctx context.Context) (string, error) {
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, updateBaseDownloadURL()+"/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "mini/"+version)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("no redirect from releases/latest (HTTP %d)", resp.StatusCode)
	}
	loc = strings.TrimRight(loc, "/")
	if i := strings.LastIndex(loc, "/"); i >= 0 {
		tag := strings.TrimSpace(loc[i+1:])
		if tag != "" && tag != "latest" {
			return tag, nil
		}
	}
	return "", fmt.Errorf("could not parse version from %q", loc)
}

// parseChecksum finds the expected lowercase SHA-256 hex digest for asset in checksums.txt.
func parseChecksum(data, asset string) (string, error) {
	for _, line := range strings.Split(strings.ReplaceAll(data, "\r", ""), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == asset {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("checksums.txt has no entry for %s", asset)
}

// downloadURLBytes fetches a URL into memory up to maxBytes.
func downloadURLBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mini/"+version)
	resp, err := apiClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return nil, fmt.Errorf("download %s failed (HTTP %d): %s", rawURL, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, fmt.Errorf("download %s exceeded %d bytes", rawURL, maxBytes)
	}
	return b, nil
}

// replaceExecutable atomically replaces targetPath with data, safe even while running on Unix and Windows.
func replaceExecutable(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	f, err := os.CreateTemp(dir, ".mini-update-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if runtime.GOOS != "windows" {
		if err := f.Chmod(0o755); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		backup := targetPath + ".old"
		_ = os.Remove(backup)
		if _, err := os.Stat(targetPath); err == nil {
			if err := os.Rename(targetPath, backup); err != nil {
				return err
			}
		}
		if err := os.Rename(tmp, targetPath); err != nil {
			_ = os.Rename(backup, targetPath)
			return err
		}
		cleanup = false
		_ = os.Remove(backup)
		return nil
	}
	if err := os.Rename(tmp, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// runUpdate downloads, verifies, and installs the target (or latest) release of mini.
func runUpdate(ctx context.Context, targetVersion, targetPath string, out io.Writer) error {
	asset, err := updateAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	explicit := strings.TrimSpace(targetVersion)
	if explicit == "" {
		explicit = strings.TrimSpace(os.Getenv("MINI_VERSION"))
	}
	tag := explicit
	if tag == "" {
		checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		tag, err = fetchLatestVersion(checkCtx)
		cancel()
		if err != nil {
			return fmt.Errorf("check latest version: %w", err)
		}
		_ = updateWriteCache(updateCache{Latest: tag, CheckedAt: updateClock().Unix()})
		if version != "dev" && !versionNewer(tag, version) {
			fmt.Fprintf(out, "mini %s is already up to date\n", version)
			return nil
		}
	}
	base := updateBaseDownloadURL() + "/download/" + tag
	dlCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	fmt.Fprintf(out, "downloading mini %s (%s)...\n", tag, asset)
	sumsRaw, err := downloadURLBytes(dlCtx, base+"/checksums.txt", 1<<20)
	if err != nil {
		return err
	}
	wantSum, err := parseChecksum(string(sumsRaw), asset)
	if err != nil {
		return err
	}
	bin, err := downloadURLBytes(dlCtx, base+"/"+asset, 128<<20)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(bin)
	gotSum := hex.EncodeToString(sum[:])
	if gotSum != wantSum {
		return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", asset, wantSum, gotSum)
	}
	if targetPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		targetPath = exe
	}
	if err := replaceExecutable(targetPath, bin); err != nil {
		return fmt.Errorf("install to %s: %w", targetPath, err)
	}
	_ = updateWriteCache(updateCache{Latest: tag, CheckedAt: updateClock().Unix()})
	fmt.Fprintf(out, "updated mini: %s -> %s (%s)\n", version, tag, targetPath)
	return nil
}

// updateNotice returns a one-line notice if a newer release is available, or "".
// Uses the local cache immediately when fresh; otherwise checks briefly in the background
// without blocking startup beyond updateCheckWait.
func updateNotice(curVersion string) string {
	if curVersion == "" || curVersion == "dev" || os.Getenv("MINI_NO_UPDATE_CHECK") == "1" {
		return ""
	}
	cache := updateReadCache()
	now := updateClock().Unix()
	fresh := cache.CheckedAt > 0 && now-cache.CheckedAt < int64(updateCheckTTL.Seconds())
	latest := cache.Latest
	if !fresh {
		ch := make(chan string, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			tag, err := fetchLatestVersion(ctx)
			if err != nil || tag == "" {
				return
			}
			_ = updateWriteCache(updateCache{Latest: tag, CheckedAt: updateClock().Unix()})
			ch <- tag
		}()
		select {
		case tag := <-ch:
			latest = tag
		case <-time.After(updateCheckWait):
		}
	}
	if versionNewer(latest, curVersion) {
		return fmt.Sprintf("update available: %s → %s · run 'mini update'", curVersion, latest)
	}
	return ""
}
