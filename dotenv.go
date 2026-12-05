package main

import (
	"bufio"
	"os"
	"strings"
)

// parseDotenv reads KEY=VALUE pairs from a .env file. It tolerates a leading
// `export`, single or double quotes, blank lines, full-line comments and
// trailing ` #` comments on unquoted values. Later keys override earlier ones.
func parseDotenv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		line := sc.Text()
		if first {
			line = strings.TrimPrefix(line, "\xef\xbb\xbf") // UTF-8 BOM (PowerShell's Out-File)
			first = false
		}
		k, v, ok := parseDotenvLine(line)
		if ok {
			vals[k] = v
		}
	}
	return vals, sc.Err()
}

func parseDotenvLine(line string) (key, val string, ok bool) {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") {
		return "", "", false
	}
	if rest, found := strings.CutPrefix(t, "export"); found && (strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t")) {
		t = strings.TrimSpace(rest)
	}
	eq := strings.IndexByte(t, '=')
	if eq < 1 {
		return "", "", false
	}
	key = strings.TrimSpace(t[:eq])
	val = strings.TrimSpace(t[eq+1:])

	switch {
	case len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"':
		val = val[1 : len(val)-1]
	case len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'':
		val = val[1 : len(val)-1]
	default:
		if i := strings.Index(val, " #"); i >= 0 {
			val = strings.TrimSpace(val[:i])
		}
	}
	return key, val, true
}
