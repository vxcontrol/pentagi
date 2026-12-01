package migrations

import (
	"regexp"
	"strings"
	"testing"
)

// goose keys a migration on the digits before the first underscore; a clash panics the server at startup.
func TestMigrations_EmbedMigrations_VersionsAreUniqueAcrossFileNames(t *testing.T) {
	entries, err := EmbedMigrations.ReadDir("sql")
	if err != nil {
		t.Fatalf("read sql dir: %v", err)
	}

	seen := make(map[string]string, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		version, _, found := strings.Cut(name, "_")
		if !found {
			t.Errorf("%s has no version prefix", name)
			continue
		}
		if previous, clash := seen[version]; clash {
			t.Errorf("%s and %s share goose version %s", previous, name, version)
			continue
		}
		seen[version] = name
	}

	if len(seen) == 0 {
		t.Fatal("no migrations found, so this proves nothing")
	}
}

var (
	createIndexStatement = regexp.MustCompile(`(?im)^\s*CREATE\s+INDEX\s+(\w+)\s+ON\s+(\w+)\s*\(\s*(\w+)\s*\)\s*;`)
	dropIndexStatement   = regexp.MustCompile(`(?im)^\s*DROP\s+INDEX\s+IF\s+EXISTS\s+(\w+)\s*;`)
)

// A btree entry over 2704 bytes fails the insert, so these TEXT columns, which hold whole agent
// tasks and search or vector queries, must not keep a btree index once every migration has run.
func TestMigrations_EmbedMigrations_NoBtreeIndexOnUnboundedLogText(t *testing.T) {
	unbounded := map[string]bool{
		"agentlogs.task":     true,
		"vecstorelogs.query": true,
		"searchlogs.query":   true,
	}

	entries, err := EmbedMigrations.ReadDir("sql")
	if err != nil {
		t.Fatalf("read sql dir: %v", err)
	}

	live := map[string]string{}
	for _, entry := range entries {
		body, err := EmbedMigrations.ReadFile("sql/" + entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		up, _, _ := strings.Cut(string(body), "-- +goose Down")

		for _, match := range createIndexStatement.FindAllStringSubmatch(up, -1) {
			live[match[1]] = match[2] + "." + match[3]
		}
		for _, match := range dropIndexStatement.FindAllStringSubmatch(up, -1) {
			delete(live, match[1])
		}
	}

	for index, column := range live {
		if unbounded[column] {
			t.Errorf("%s is a btree index on %s, an unbounded TEXT column", index, column)
		}
	}
}
