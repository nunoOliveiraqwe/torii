package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/nunoOliveiraqwe/torii/internal/sqlite"
)

func TestOpenAppliesSelectedMigrationSet(t *testing.T) {
	tests := []struct {
		name         string
		migration    sqlite.MigrationFS
		wantTables   []string
		absentTables []string
	}{
		{
			name:         "system",
			migration:    sqlite.SystemMigration,
			wantTables:   []string{"USER", "API_KEY"},
			absentTables: []string{"api", "endpoint"},
		},
		{
			name:         "middleware",
			migration:    sqlite.MiddlewareMigration,
			wantTables:   []string{"api", "endpoint"},
			absentTables: []string{"USER", "API_KEY"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			db := sqlite.NewDBWithMigration(dbPath, tt.migration)
			if err := db.Open(); err != nil {
				t.Fatalf("Open() error = %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })

			tableExists := func(name string) bool {
				var found string
				err := db.GetDb().QueryRow(
					`SELECT name FROM sqlite_master WHERE type = 'table' AND lower(name) = lower(?)`,
					name,
				).Scan(&found)
				return err == nil
			}

			for _, table := range tt.wantTables {
				if !tableExists(table) {
					t.Errorf("expected table %q to be created", table)
				}
			}
			for _, table := range tt.absentTables {
				if tableExists(table) {
					t.Errorf("table %q should not exist in the %s database", table, tt.name)
				}
			}
		})
	}
}
