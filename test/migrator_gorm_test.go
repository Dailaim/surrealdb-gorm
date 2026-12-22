package surrealdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type MigIdxModel struct {
	ID        string `gorm:"primaryKey"`
	Name      string `gorm:"index"`
	Code      string `gorm:"unique;comment:the code"`
	Age       int    `gorm:"default:18"`
	Label     string `gorm:"type:varchar(50);default:'hello'"`
	Active    bool   `gorm:"default:true"`
	CreatedAt time.Time
}

// TestAutoMigrateWithOpenTransaction: on SurrealDB 4.0 a blocking DEFINE INDEX
// waits for every transaction that is still open, so an unrelated open
// transaction used to stall AutoMigrate until the 30 s query timeout.
func TestAutoMigrateWithOpenTransaction(t *testing.T) {
	db := setupDB(t)
	db.Exec("REMOVE TABLE IF EXISTS mig_idx_models")
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS mig_idx_models") })

	tx := db.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	var n int64
	require.NoError(t, tx.Model(&User{}).Count(&n).Error)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	require.NoError(t, db.WithContext(ctx).AutoMigrate(&MigIdxModel{}))
	require.Less(t, time.Since(start), 8*time.Second)
	require.True(t, db.Migrator().HasIndex(&MigIdxModel{}, "Name"))
	// Migrating again (existing table) is fast too.
	start = time.Now()
	require.NoError(t, db.WithContext(ctx).AutoMigrate(&MigIdxModel{}))
	require.Less(t, time.Since(start), 8*time.Second)
}

func TestMigratorDropTableAndGetTables(t *testing.T) {
	db := setupDB(t)
	m := db.Migrator()
	require.NoError(t, m.DropTable(&MigIdxModel{}, "mig_custom_table"))
	require.False(t, m.HasTable(&MigIdxModel{}))

	require.NoError(t, db.AutoMigrate(&MigIdxModel{}))
	require.True(t, m.HasTable(&MigIdxModel{}))
	require.True(t, m.HasTable("mig_idx_models"))

	// A Table() override is honoured by CreateTable / AutoMigrate.
	require.NoError(t, db.Table("mig_custom_table").AutoMigrate(&MigIdxModel{}))
	require.True(t, m.HasTable("mig_custom_table"))
	require.True(t, db.Table("mig_custom_table").Migrator().HasIndex(&MigIdxModel{}, "Name"))

	tables, err := m.GetTables()
	require.NoError(t, err)
	require.Contains(t, tables, "mig_idx_models")
	require.Contains(t, tables, "mig_custom_table")

	require.NoError(t, m.DropTable(&MigIdxModel{}, "mig_custom_table"))
	require.False(t, m.HasTable(&MigIdxModel{}))
	require.False(t, m.HasTable("mig_custom_table"))
	// Dropping a missing table is not an error.
	require.NoError(t, m.DropTable("mig_custom_table"))
}

func TestMigratorColumnTypesDefaultsAndIndexes(t *testing.T) {
	db := setupDB(t)
	m := db.Migrator()
	require.NoError(t, m.DropTable(&MigIdxModel{}))
	t.Cleanup(func() { _ = m.DropTable(&MigIdxModel{}) })
	require.NoError(t, db.AutoMigrate(&MigIdxModel{}))

	cols, err := m.ColumnTypes(&MigIdxModel{})
	require.NoError(t, err)
	require.Equal(t, []string{"id", "name", "code", "age", "label", "active", "created_at"}, columnNames(cols))
	pk, _ := cols[0].PrimaryKey()
	require.True(t, pk)

	byName := map[string]gorm.ColumnType{}
	for _, c := range cols {
		byName[c.Name()] = c
	}
	def, ok := byName["age"].DefaultValue()
	require.True(t, ok)
	require.Equal(t, "18", def)
	def, ok = byName["label"].DefaultValue()
	require.True(t, ok)
	require.Equal(t, "hello", def)
	require.Equal(t, "string", byName["label"].DatabaseTypeName())
	comment, ok := byName["code"].Comment()
	require.True(t, ok)
	require.Equal(t, "the code", comment)
	unique, _ := byName["code"].Unique()
	require.True(t, unique, "unique tag creates a UNIQUE index")
	nullable, _ := byName["name"].Nullable()
	require.True(t, nullable)

	// Defaults apply on create (numbers unquoted, strings quoted once, bools).
	require.NoError(t, db.Exec("CREATE mig_idx_models:d SET code = 'd'").Error)
	var row struct {
		Age    int
		Label  string
		Active bool
	}
	require.NoError(t, db.Raw("SELECT age, label, active FROM ONLY mig_idx_models:d").Scan(&row).Error)
	require.Equal(t, 18, row.Age)
	require.Equal(t, "hello", row.Label)
	require.True(t, row.Active)

	// Unique `unique` tag is enforced.
	require.Error(t, db.Exec("CREATE mig_idx_models:e SET code = 'd'").Error)

	// Indexes: drop / create / rename / list, by field name or index name.
	require.True(t, m.HasIndex(&MigIdxModel{}, "Name"))
	require.NoError(t, m.DropIndex(&MigIdxModel{}, "Name"))
	require.False(t, m.HasIndex(&MigIdxModel{}, "Name"))
	require.NoError(t, m.CreateIndex(&MigIdxModel{}, "Name"))
	require.True(t, m.HasIndex(&MigIdxModel{}, "idx_mig_idx_models_name"))
	require.NoError(t, m.RenameIndex(&MigIdxModel{}, "idx_mig_idx_models_name", "idx_renamed"))
	require.True(t, m.HasIndex(&MigIdxModel{}, "idx_renamed"))
	require.False(t, m.HasIndex(&MigIdxModel{}, "idx_mig_idx_models_name"))
	idxs, err := m.GetIndexes(&MigIdxModel{})
	require.NoError(t, err)
	found := false
	for _, idx := range idxs {
		if idx.Name() == "idx_renamed" {
			found = true
			require.Equal(t, []string{"name"}, idx.Columns())
		}
	}
	require.True(t, found)

	// Columns: add / alter / drop.
	type MigIdxModel2 struct {
		ID    string `gorm:"primaryKey"`
		Extra int    `gorm:"default:7"`
		Name  string `gorm:"type:text;default:'x'"`
	}
	mt := db.Table("mig_idx_models").Migrator()
	require.NoError(t, mt.AddColumn(&MigIdxModel2{}, "Extra"))
	require.True(t, m.HasColumn(&MigIdxModel{}, "extra"))
	require.NoError(t, mt.AlterColumn(&MigIdxModel2{}, "Name"))
	cols, err = m.ColumnTypes(&MigIdxModel{})
	require.NoError(t, err)
	for _, c := range cols {
		if c.Name() == "name" {
			def, ok := c.DefaultValue()
			require.True(t, ok)
			require.Equal(t, "x", def)
		}
	}
	require.NoError(t, mt.DropColumn(&MigIdxModel2{}, "Extra"))
	require.False(t, m.HasColumn(&MigIdxModel{}, "extra"))

	_, err = m.ColumnTypes("mig_no_such_table")
	require.Error(t, err)
}

// A UNIQUE index over existing duplicates fails AutoMigrate and is not left behind.
func TestAutoMigrateUniqueIndexOverDuplicates(t *testing.T) {
	type MigDupModel struct {
		ID    string `gorm:"primaryKey"`
		Email string
	}
	type MigDupModelUnique struct {
		ID    string `gorm:"primaryKey"`
		Email string `gorm:"uniqueIndex:idx_mig_dup_email"`
	}
	db := setupDB(t)
	m := db.Migrator()
	require.NoError(t, m.DropTable(&MigDupModel{}))
	t.Cleanup(func() { _ = m.DropTable(&MigDupModel{}) })
	require.NoError(t, db.AutoMigrate(&MigDupModel{}))
	require.NoError(t, db.Exec("CREATE mig_dup_models:1 SET email = 'a'; CREATE mig_dup_models:2 SET email = 'a'").Error)

	err := db.Table("mig_dup_models").AutoMigrate(&MigDupModelUnique{})
	require.Error(t, err)
	require.False(t, m.HasIndex("mig_dup_models", "idx_mig_dup_email"))
}

func TestAutoMigrateRelationships(t *testing.T) {
	type MigRelA struct {
		ID string `gorm:"primaryKey"`
	}
	type MigRelB struct {
		ID string `gorm:"primaryKey"`
	}
	type MigRelC struct {
		ID        string `gorm:"primaryKey"`
		MigRelAID string
		MigRelA   *MigRelA
		MigRelBID string
		MigRelB   *MigRelB `gorm:"-:migration"`
	}
	db := setupDB(t)
	m := db.Migrator()
	require.NoError(t, m.DropTable(&MigRelA{}, &MigRelB{}, &MigRelC{}))
	t.Cleanup(func() { _ = m.DropTable(&MigRelA{}, &MigRelB{}, &MigRelC{}) })

	tx := db.Session(&gorm.Session{})
	tx.IgnoreRelationshipsWhenMigrating = true
	require.NoError(t, tx.AutoMigrate(&MigRelC{}))
	require.True(t, m.HasTable(&MigRelC{}))
	require.False(t, m.HasTable(&MigRelA{}))

	tx.IgnoreRelationshipsWhenMigrating = false
	require.NoError(t, tx.AutoMigrate(&MigRelC{}))
	require.True(t, m.HasTable(&MigRelA{}), "related models are migrated")
	require.False(t, m.HasTable(&MigRelB{}), "-:migration relations are not")
}

func columnNames(cols []gorm.ColumnType) []string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.Name()
	}
	return names
}

// An existing optional field is not tightened to NOT NULL (records may hold
// NONE), while a NOT NULL field may become optional (as in GORM).
func TestAutoMigrateNullableRules(t *testing.T) {
	type MigNullModel struct {
		ID    string  `gorm:"primaryKey"`
		Bonus float64 `gorm:"not null"`
		Stock float64
	}
	type MigNullModel2 struct {
		ID    string `gorm:"primaryKey"`
		Bonus float64
		Stock float64 `gorm:"not null"`
	}
	db := setupDB(t)
	m := db.Migrator()
	require.NoError(t, m.DropTable(&MigNullModel{}))
	t.Cleanup(func() { _ = m.DropTable(&MigNullModel{}) })
	require.NoError(t, db.AutoMigrate(&MigNullModel{}))
	require.NoError(t, db.Table("mig_null_models").AutoMigrate(&MigNullModel2{}))
	cols, err := m.ColumnTypes(&MigNullModel{})
	require.NoError(t, err)
	for _, c := range cols {
		if c.Name() == "bonus" || c.Name() == "stock" {
			nullable, ok := c.Nullable()
			require.True(t, ok)
			require.True(t, nullable, c.Name())
		}
	}
}
