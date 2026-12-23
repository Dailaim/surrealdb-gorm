package tests_test

// surrealdb-gorm adaptations to GORM's test setup (NOT part of upstream GORM).
//
// All harness changes that are needed only so the suite can start against
// SurrealDB live here (plus the two marked call sites in tests_test.go). They
// touch setup only, never individual test bodies, so every failure in the
// suite is still attributed to the driver. See ../NOTICE and ../REPORT.md.

import (
	"gorm.io/gorm"
)

// surrealdbDropTable replaces DB.Migrator().DropTable in RunMigrations.
//
// At the time of writing the driver does not implement Migrator.DropTable, so
// GORM's generic migrator emits SQL `DROP TABLE IF EXISTS ...`, which SurrealDB
// rejects with a parse error and RunMigrations would os.Exit(1) before any test
// runs. Tests that call DropTable themselves still use the driver's migrator.
func surrealdbDropTable(values ...interface{}) error {
	for _, v := range values {
		name, ok := v.(string)
		if !ok {
			stmt := &gorm.Statement{DB: DB}
			if err := stmt.Parse(v); err != nil {
				return err
			}
			name = stmt.Table
		}
		if err := DB.Exec("REMOVE TABLE IF EXISTS `" + name + "`").Error; err != nil {
			return err
		}
	}
	return nil
}
