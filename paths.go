package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// cleanRelPath turns a sender-supplied path like "project/src/main.go" into
// a safe relative path. It refuses anything that could escape the receive
// folder ("..", drive letters, absolute paths) and makes names valid on
// Windows, macOS and Linux.
func cleanRelPath(p string) (string, error) {
	p = strings.ReplaceAll(p, "\\", "/")
	if p == "" || len(p) > 1024 || !utf8.ValidString(p) {
		return "", errors.New("invalid file name")
	}
	parts := strings.Split(p, "/")
	if len(parts) > 64 {
		return "", errors.New("folder nesting too deep")
	}
	var out []string
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", errors.New("file name tries to leave the receive folder")
		}
		s := safeSegment(seg)
		if s == "" {
			return "", fmt.Errorf("invalid file name %q", seg)
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return "", errors.New("empty file name")
	}
	return strings.Join(out, "/"), nil
}

func safeSegment(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, s)
	s = strings.TrimLeft(s, " ")
	s = strings.TrimRight(s, ". ")
	if s == "" {
		return ""
	}
	if windowsReserved[strings.ToUpper(strings.SplitN(s, ".", 2)[0])] {
		s = "_" + s
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return s
}

func within(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// placeFile moves tmp to target, adding " (1)", " (2)"… if a file with
// that name already exists, so nothing you have is ever overwritten.
func placeFile(tmp, target string) (string, error) {
	ext := filepath.Ext(target)
	stem := strings.TrimSuffix(target, ext)
	for i := 0; i < 1000; i++ {
		cand := target
		if i > 0 {
			cand = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if _, err := os.Lstat(cand); errors.Is(err, os.ErrNotExist) {
			os.Chmod(tmp, 0o644) // temp files start owner-only
			return cand, os.Rename(tmp, cand)
		}
	}
	return "", errors.New("too many files with the same name")
}
