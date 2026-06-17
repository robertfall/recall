package recall

import (
	"os"
	"path/filepath"
)

const appName = "recall"

func ClaudeConfigDir(override string) string {
	if override != "" {
		return ExpandHome(override)
	}
	if configured := os.Getenv("CLAUDE_CONFIG_DIR"); configured != "" {
		return ExpandHome(configured)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".claude"
	}
	return filepath.Join(home, ".claude")
}

func TranscriptRoot(override string) string {
	return filepath.Join(ClaudeConfigDir(override), "projects")
}

func CodexConfigDir(override string) string {
	if override != "" {
		return ExpandHome(override)
	}
	if configured := os.Getenv("CODEX_HOME"); configured != "" {
		return ExpandHome(configured)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".codex"
	}
	return filepath.Join(home, ".codex")
}

func CodexSessionRoot(override string) string {
	return filepath.Join(CodexConfigDir(override), "sessions")
}

func DefaultDBPath() string {
	if configured := firstEnv("RECALL_DB", "RECLAUDE_DB", "CLAUDE_RECALL_DB"); configured != "" {
		return ExpandHome(configured)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "recall.sqlite3"
	}
	return filepath.Join(home, ".local", "share", appName, "recall.sqlite3")
}

func firstEnv(names ...string) string {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}

func ExpandHome(path string) string {
	if path == "~" {
		home, err := os.UserHomeDir()
		if err == nil {
			return home
		}
	}
	if len(path) > 2 && path[:2] == "~/" {
		home, err := os.UserHomeDir()
		if err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}
