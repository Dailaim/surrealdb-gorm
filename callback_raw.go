package surrealdb

import "gorm.io/gorm"

func rawCallback(db *gorm.DB) {
	if db.Error != nil {
		return
	}
	executeSQL(db)
}
