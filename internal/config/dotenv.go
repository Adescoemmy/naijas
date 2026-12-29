package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// This file loads a local .env file into the process environment before
// Load() reads it. Without it, `go run ./cmd/server` on Windows/macOS/Linux
// sees none of the values in .env (the shell does not load that file), so
// DATABASE_URL arrived empty and pgx fell back to host=localhost with the
// OS username — the exact failure Emmanuel hit.
//
// Rules:
//   - Real environment variables always win over .env values.
//   - A missing .env file is not fatal (production sets real env vars);
//     Load() then fails clearly if DATABASE_URL is still unset.
//   - Search order: $ENV_FILE (if set, only that file), then ./.env in the
//     working directory, then .env next to the executable, then .env in
//     parent directories of the working directory (so running from
//     cmd/server still finds the project-root .env). Earlier files win.
//   - Standard library only: no extra module for Emmanuel to download.

// loadDotEnv finds and applies the .env file(s) described above.
func loadDotEnv() error {
	if explicit := strings.TrimSpace(os.Getenv("ENV_FILE")); explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return fmt.Errorf("ENV_FILE is set to %q but that file cannot be read: %w", explicit, err)
		}
		return loadDotEnvFiles([]string{explicit})
	}
	return loadDotEnvFiles(dotEnvCandidates())
}

// dotEnvCandidates returns the .env paths to try, most specific first.
func dotEnvCandidates() []string {
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}

	cwd, cwdErr := os.Getwd()
	if cwdErr == nil {
		add(filepath.Join(cwd, ".env"))
	}
	if exe, err := os.Executable(); err == nil {
		add(filepath.Join(filepath.Dir(exe), ".env"))
	}
	if cwdErr == nil {
		dir := cwd
		for i := 0; i < 4; i++ {
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
			add(filepath.Join(dir, ".env"))
		}
	}
	return paths
}

// loadDotEnvFiles applies each existing file in order. Keys already present
// in the real environment (even if empty) or set by an earlier file are
// never overwritten. Missing files are skipped silently.
func loadDotEnvFiles(paths []string) error {
	applied := map[string]bool{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("reading .env file %s: %w", path, err)
		}
		values, err := parseDotEnv(string(data))
		if err != nil {
			return fmt.Errorf("parsing .env file %s: %w", path, err)
		}
		for key, value := range values {
			if applied[key] {
				continue
			}
			if _, present := os.LookupEnv(key); present {
				continue // real environment takes precedence
			}
			if err := os.Setenv(key, value); err != nil {
				return fmt.Errorf("setting %s from .env file %s: %w", key, path, err)
			}
			applied[key] = true
		}
		// Path only, never values — so startup logs show which file loaded.
		log.Printf("config: loaded environment from %s", path)
	}
	return nil
}

// parseDotEnv parses KEY=value lines. It supports blank lines, # comments,
// an optional `export ` prefix, single/double-quoted values (including
// multi-line quoted values such as a PEM key), `=` inside values (database
// URLs), Windows CRLF line endings, and a UTF-8 BOM.
func parseDotEnv(content string) (map[string]string, error) {
	content = strings.TrimPrefix(content, "\ufeff")
	lines := strings.Split(content, "\n")
	values := map[string]string{}

	for i := 0; i < len(lines); i++ {
		lineNo := i + 1
		line := strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))

		key, rawValue, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("line %d: expected KEY=value", lineNo)
		}
		key = strings.TrimSpace(key)
		if !validEnvKey(key) {
			return nil, fmt.Errorf("line %d: invalid variable name %q", lineNo, key)
		}
		rawValue = strings.TrimSpace(rawValue)

		// Multi-line quoted value: keep consuming lines until the
		// closing quote appears.
		if len(rawValue) >= 1 && (rawValue[0] == '"' || rawValue[0] == '\'') {
			quote := rawValue[0]
			for !closedQuote(rawValue, quote) && i+1 < len(lines) {
				i++
				rawValue += "\n" + strings.TrimSuffix(lines[i], "\r")
			}
			if !closedQuote(rawValue, quote) {
				return nil, fmt.Errorf("line %d: unterminated quoted value for %s", lineNo, key)
			}
		}

		values[key] = parseDotEnvValue(rawValue)
	}
	return values, nil
}

func validEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i, r := range key {
		switch {
		case r == '_' || ('A' <= r && r <= 'Z') || ('a' <= r && r <= 'z'):
		case i > 0 && '0' <= r && r <= '9':
		default:
			return false
		}
	}
	return true
}

// closedQuote reports whether a quoted value has its closing quote
// (ignoring an escaped quote inside double quotes).
func closedQuote(value string, quote byte) bool {
	if len(value) < 2 {
		return false
	}
	for i := 1; i < len(value); i++ {
		if quote == '"' && value[i] == '\\' {
			i++
			continue
		}
		if value[i] == quote {
			return true
		}
	}
	return false
}

func parseDotEnvValue(raw string) string {
	if len(raw) >= 2 && raw[0] == '\'' {
		// Single quotes: literal contents, no escape processing.
		if end := strings.IndexByte(raw[1:], '\''); end >= 0 {
			return raw[1 : 1+end]
		}
		return strings.TrimPrefix(raw, "'")
	}
	if len(raw) >= 2 && raw[0] == '"' {
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			if c == '"' {
				break
			}
			if c == '\\' && i+1 < len(raw) {
				i++
				switch raw[i] {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte(raw[i])
				}
				continue
			}
			b.WriteByte(c)
		}
		return b.String()
	}
	// Unquoted: an inline comment starts at " #"; a bare # inside a
	// value (e.g. in a password) is kept.
	if idx := strings.Index(raw, " #"); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(raw)
}
