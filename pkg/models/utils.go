package models

import "gorm.io/gorm"

// IsMySQL reports whether db is backed by MySQL (as opposed to SQLite).
func IsMySQL(db *gorm.DB) bool {
	return db.Dialector.Name() == "mysql"
}

// IsSQLite reports whether db is backed by SQLite.
func IsSQLite(db *gorm.DB) bool {
	return db.Dialector.Name() == "sqlite"
}
