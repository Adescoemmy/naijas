package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDotEnv(t *testing.T) {
	content := "\ufeff# comment\r\n" +
		"PORT=8080\r\n" +
		"\r\n" +
		"export DATABASE_URL=postgresql://postgres.abc:p%40ss@aws-0.pooler.supabase.com:5432/postgres?sslmode=require\r\n" +
		"EMPTY=\n" +
		"SINGLE='literal $HOME # not comment'\n" +
		"DOUBLE=\"line1\\nline2\"\n" +
		"INLINE=value # trailing comment\n" +
		"HASH_IN_VALUE=pa#ss\n" +
		"SPACED = spaced value \n" +
		"PEM=\"-----BEGIN KEY-----\nabc123\n-----END KEY-----\"\n" +
		"DUPLICATE=first\n" +
		"DUPLICATE=second\n"

	values, err := parseDotEnv(content)
	if err != nil {
		t.Fatalf("parseDotEnv: %v", err)
	}
	want := map[string]string{
		"PORT":          "8080",
		"DATABASE_URL":  "postgresql://postgres.abc:p%40ss@aws-0.pooler.supabase.com:5432/postgres?sslmode=require",
		"EMPTY":         "",
		"SINGLE":        "literal $HOME # not comment",
		"DOUBLE":        "line1\nline2",
		"INLINE":        "value",
		"HASH_IN_VALUE": "pa#ss",
		"SPACED":        "spaced value",
		"PEM":           "-----BEGIN KEY-----\nabc123\n-----END KEY-----",
		"DUPLICATE":     "second",
	}
	for key, expected := range want {
		if got := values[key]; got != expected {
			t.Errorf("%s = %q, want %q", key, got, expected)
		}
	}
}

func TestParseDotEnvErrors(t *testing.T) {
	for _, content := range []string{
		"NO_EQUALS_SIGN\n",
		"1BAD=value\n",
		"KEY=\"unterminated\n",
	} {
		if _, err := parseDotEnv(content); err == nil {
			t.Errorf("parseDotEnv(%q) succeeded, want error", content)
		}
	}
}

func writeEnvFile(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	return path
}

// Real environment variables beat .env values; earlier files beat later
// ones; missing files are not fatal.
func TestLoadDotEnvFilesPrecedence(t *testing.T) {
	dir := t.TempDir()
	first := writeEnvFile(t, dir, "FROM_FIRST=first\nSHARED=first\nREAL_WINS=from_file\n")
	secondDir := t.TempDir()
	second := writeEnvFile(t, secondDir, "SHARED=second\nFROM_SECOND=second\n")

	t.Setenv("REAL_WINS", "from_real_env")
	for _, key := range []string{"FROM_FIRST", "SHARED", "FROM_SECOND"} {
		t.Setenv(key, "") // register cleanup, then unset for the test
		os.Unsetenv(key)
	}

	missing := filepath.Join(dir, "does-not-exist.env")
	if err := loadDotEnvFiles([]string{missing, first, second}); err != nil {
		t.Fatalf("loadDotEnvFiles: %v", err)
	}
	if got := os.Getenv("REAL_WINS"); got != "from_real_env" {
		t.Errorf("REAL_WINS = %q, want real environment to win", got)
	}
	if got := os.Getenv("SHARED"); got != "first" {
		t.Errorf("SHARED = %q, want earlier file to win", got)
	}
	if got := os.Getenv("FROM_FIRST"); got != "first" {
		t.Errorf("FROM_FIRST = %q", got)
	}
	if got := os.Getenv("FROM_SECOND"); got != "second" {
		t.Errorf("FROM_SECOND = %q", got)
	}
}

// The Emmanuel case: DATABASE_URL only exists in .env in the working
// directory, and Load() must pick it up.
func TestLoadReadsDotEnvFromWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	writeEnvFile(t, dir, "DATABASE_URL=postgresql://postgres.abc:secret@aws-0.pooler.supabase.com:5432/postgres\nPAYSTACK_ENABLED=false\n")
	chdir(t, dir)
	t.Setenv("DATABASE_URL", "")
	os.Unsetenv("DATABASE_URL")
	t.Setenv("PAYSTACK_ENABLED", "")
	os.Unsetenv("PAYSTACK_ENABLED")
	t.Setenv("JWT_SECRET", "test-jwt-secret-that-is-long-enough-0123456789")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !strings.Contains(cfg.DatabaseURL, "pooler.supabase.com") {
		t.Errorf("DatabaseURL = %q, want value from .env", cfg.DatabaseURL)
	}
}

// Empty or placeholder DATABASE_URL must fail with an error naming the
// variable, not a pgx localhost fallback.
func TestLoadDatabaseURLErrors(t *testing.T) {
	dir := t.TempDir() // no .env here
	chdir(t, dir)

	t.Setenv("DATABASE_URL", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "DATABASE_URL is not set") {
		t.Errorf("empty DATABASE_URL: err = %v", err)
	}

	t.Setenv("DATABASE_URL", "postgresql://postgres.xxxx:YOUR_PASSWORD@aws-0-xxxx.pooler.supabase.com:5432/postgres")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "DATABASE_URL is still a placeholder") {
		t.Errorf("placeholder DATABASE_URL: err = %v", err)
	}
}

// chdir switches the working directory for one test (t.Chdir needs Go 1.24;
// go.mod targets 1.22).
func chdir(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}
