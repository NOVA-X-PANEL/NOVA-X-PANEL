package database

import (
	"path/filepath"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"reflect"
	"testing"
)

func TestMigrationModelsMatchPanelModels(t *testing.T) {
	names := func(models []any) map[string]bool {
		set := make(map[string]bool, len(models))
		for _, m := range models {
			set[reflect.TypeOf(m).Elem().Name()] = true
		}
		return set
	}
	panel := names(allModels())
	migration := names(migrationModels())

	for name := range panel {
		if !migration[name] {
			t.Errorf("model %s is in allModels but missing from migrationModels: cross-db migration silently drops its rows", name)
		}
	}
	for name := range migration {
		if !panel[name] {
			t.Errorf("model %s is in migrationModels but missing from allModels: its table never exists on a live panel", name)
		}
	}
}

func TestCopyIKEv2LedgerAllowsOldBackupsAndPreservesCurrentCounters(t *testing.T) {
	root := t.TempDir()
	open := func(name string) *gorm.DB {
		handle, err := gorm.Open(sqlite.Open(filepath.Join(root, name)), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := handle.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
		return handle
	}
	src, dst := open("older.db"), open("destination.db")
	m := &model.IKEv2ChildCounter{}
	if err := dst.AutoMigrate(m); err != nil {
		t.Fatal(err)
	}
	if n, err := copyTable(src, dst, m); err != nil || n != 0 {
		t.Fatalf("old backup missing table: %d %v", n, err)
	}
	if src.Migrator().HasTable(m) {
		t.Fatal("the old backup was modified")
	}
	if err := src.AutoMigrate(m); err != nil {
		t.Fatal(err)
	}
	row := model.IKEv2ChildCounter{Key: "fixture", Name: "qa", Rx: 100, Tx: 200}
	if err := src.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := copyTable(src, dst, m); err != nil || n != 1 {
		t.Fatalf("migrating current accounting table: %d %v", n, err)
	}
	var saved model.IKEv2ChildCounter
	if err := dst.First(&saved).Error; err != nil || saved.Rx != 100 || saved.Tx != 200 {
		t.Fatalf("destination accounting row: %+v %v", saved, err)
	}
}
