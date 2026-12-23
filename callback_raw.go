package surrealdb

import "gorm.io/gorm"

// rawCallback backs db.Exec. Like GORM's own, a DryRun session only builds
// the statement (Statement.SQL and Vars, as given) and sends nothing.
func rawCallback(db *gorm.DB) {
	if db.Error != nil || db.DryRun {
		return
	}
	executeSQL(db)
}
