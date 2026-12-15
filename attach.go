package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// imageMIME returns the MIME type for a supported image file extension, or "".
func imageMIME(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return ""
}

// expandTilde expands a leading ~/ to homeDir().
func expandTilde(p string) string {
	if p == "~" {
		return homeDir()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(homeDir(), p[2:])
	}
	return p
}

// parseAtMentions extracts @path tokens from line (ignoring emails where @ is preceded by non-space).
func parseAtMentions(line string) []string {
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(line); i++ {
		if line[i] != '@' {
			continue
		}
		if i > 0 && line[i-1] != ' ' && line[i-1] != '\t' && line[i-1] != '\n' {
			continue // part of an email or identifier
		}
		j := i + 1
		if j >= len(line) {
			break
		}
		var tok string
		if line[j] == '"' || line[j] == '\'' {
			q := line[j]
			j++
			start := j
			for j < len(line) && line[j] != q {
				j++
			}
			tok = line[start:j]
			i = j
		} else {
			start := j
			for j < len(line) && line[j] != ' ' && line[j] != '\t' && line[j] != '\n' {
				j++
			}
			tok = strings.TrimRight(line[start:j], ",.;:!?)]}")
			i = j - 1
		}
		if tok != "" && !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	return out
}

// clipboardImageFn grabs PNG image bytes from the OS clipboard; overridden in tests.
var clipboardImageFn = readClipboardImage

// readClipboardImage captures an image from the system clipboard as PNG bytes.
func readClipboardImage() ([]byte, string, error) {
	switch runtime.GOOS {
	case "darwin":
		if bin, err := exec.LookPath("pngpaste"); err == nil {
			out, err := exec.Command(bin, "-").Output()
			if err == nil && len(out) > 0 {
				return out, "image/png", nil
			}
		}
		f, err := os.CreateTemp("", "mini-clip-*.png")
		if err != nil {
			return nil, "", err
		}
		tmp := f.Name()
		f.Close()
		defer os.Remove(tmp)
		script := fmt.Sprintf(`set p to POSIX file %q
set f to open for access p with write permission
try
	write (the clipboard as «class PNGf») to f
	close access f
on error errMsg
	close access f
	error errMsg
end try`, tmp)
		if out, err := exec.Command("osascript", "-e", script).CombinedOutput(); err != nil {
			return nil, "", fmt.Errorf("no image in clipboard (%s)", strings.TrimSpace(string(out)))
		}
		data, err := os.ReadFile(tmp)
		if err != nil || len(data) == 0 {
			return nil, "", errors.New("clipboard image is empty")
		}
		return data, "image/png", nil
	case "windows":
		f, err := os.CreateTemp("", "mini-clip-*.png")
		if err != nil {
			return nil, "", err
		}
		tmp := f.Name()
		f.Close()
		defer os.Remove(tmp)
		ps := fmt.Sprintf(`Add-Type -AssemblyName System.Windows.Forms; $img = [Windows.Forms.Clipboard]::GetImage(); if ($null -eq $img) { exit 1 }; $img.Save(%q, [System.Drawing.Imaging.ImageFormat]::Png)`, tmp)
		if err := exec.Command("powershell.exe", "-NoProfile", "-Command", ps).Run(); err != nil {
			return nil, "", errors.New("no image in clipboard")
		}
		data, err := os.ReadFile(tmp)
		if err != nil || len(data) == 0 {
			return nil, "", errors.New("clipboard image is empty")
		}
		return data, "image/png", nil
	default:
		if bin, err := exec.LookPath("wl-paste"); err == nil {
			out, err := exec.Command(bin, "--no-newline", "--type", "image/png").Output()
			if err == nil && len(out) > 0 {
				return out, "image/png", nil
			}
		}
		if bin, err := exec.LookPath("xclip"); err == nil {
			out, err := exec.Command(bin, "-selection", "clipboard", "-t", "image/png", "-o").Output()
			if err == nil && len(out) > 0 {
				return out, "image/png", nil
			}
		}
		return nil, "", errors.New("no image in clipboard (install wl-paste or xclip)")
	}
}

// buildUserMessage builds a user history message, expanding @file, @dir, @image, and @clipboard mentions.
// Returns the message map and a list of short attachment labels (empty if none were attached).
func buildUserMessage(line string) (map[string]any, []string) {
	mentions := parseAtMentions(line)
	if len(mentions) == 0 {
		return map[string]any{"role": "user", "content": line}, nil
	}
	const maxImageBytes = 20 << 20
	var textBlocks []string
	var imgURLs []string
	var attached []string

	for _, tok := range mentions {
		if tok == "clipboard" {
			data, mime, err := clipboardImageFn()
			if err == nil && len(data) > 0 && len(data) <= maxImageBytes {
				imgURLs = append(imgURLs, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
				attached = append(attached, "clipboard ("+mime+")")
			}
			continue
		}
		path := expandTilde(tok)
		fi, err := os.Stat(path)
		if err != nil {
			continue // leave non-existent @tokens untouched
		}
		if fi.IsDir() {
			entries, err := os.ReadDir(path)
			if err != nil {
				continue
			}
			var names []string
			for i, e := range entries {
				if i >= 200 {
					names = append(names, fmt.Sprintf("… (%d more)", len(entries)-200))
					break
				}
				n := e.Name()
				if e.IsDir() {
					n += "/"
				}
				names = append(names, n)
			}
			textBlocks = append(textBlocks, fmt.Sprintf("<dir path=%q>\n%s\n</dir>", tok, strings.Join(names, "\n")))
			attached = append(attached, tok)
			continue
		}
		if mime := imageMIME(path); mime != "" {
			if fi.Size() > maxImageBytes {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil || len(data) == 0 {
				continue
			}
			imgURLs = append(imgURLs, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
			attached = append(attached, tok)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		probe := data
		if len(probe) > 512 {
			probe = probe[:512]
		}
		if bytes.IndexByte(probe, 0) >= 0 {
			continue // skip non-image binary files
		}
		textBlocks = append(textBlocks, fmt.Sprintf("<file path=%q>\n%s\n</file>", tok, clip(string(data), 30000)))
		attached = append(attached, tok)
	}

	fullText := line
	if len(textBlocks) > 0 {
		fullText = line + "\n\n" + strings.Join(textBlocks, "\n\n")
	}
	if len(imgURLs) == 0 {
		return map[string]any{"role": "user", "content": fullText}, attached
	}
	parts := make([]any, 0, 1+len(imgURLs))
	parts = append(parts, map[string]any{"type": "text", "text": fullText})
	for _, u := range imgURLs {
		parts = append(parts, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": u},
		})
	}
	return map[string]any{"role": "user", "content": parts}, attached
}
