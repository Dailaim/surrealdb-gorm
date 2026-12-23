package surrealdb_test

import (
	"context"
	"fmt"
	"sort"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
)

// Preload regressions: LimitPerRecord (ROW_NUMBER() emulation,
// preload_limit.go) and many2many through a key that is only part of a
// composite primary key (foreign key events, constraint.go).

type PLOwner struct {
	gorm.Model
	Name string
	Pets []PLPet `gorm:"foreignKey:OwnerID"`
}

type PLPet struct {
	gorm.Model
	OwnerID uint
	Name    string
}

// PLBlog / PLTag: composite primary keys (record ids pl_blogs:[1, 'ZH']); the
// many2many SharedTags refers to `id` only, so the join table's foreign keys
// point at part of the referenced record key.
type PLBlog struct {
	ID         uint   `gorm:"primaryKey"`
	Locale     string `gorm:"primaryKey"`
	Subject    string
	SharedTags []PLTag `gorm:"many2many:pl_shared_blog_tags;ForeignKey:id;References:id"`
}

type PLTag struct {
	ID     uint   `gorm:"primaryKey"`
	Locale string `gorm:"primaryKey"`
	Value  string
}

func openPLDB(t *testing.T, tables ...interface{}) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(surrealdb.Open(testDSN()), &gorm.Config{
		SkipDefaultTransaction: true,
		Logger:                 logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	m := db.Migrator()
	if err := m.DropTable(tables...); err != nil {
		t.Fatalf("drop: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(tables...) })
	return db
}

func TestPreloadLimitPerRecord(t *testing.T) {
	db := openPLDB(t, &PLOwner{}, &PLPet{})
	if err := db.AutoMigrate(&PLOwner{}, &PLPet{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	counts := map[string]int{"a": 7, "b": 2, "c": 0}
	for _, name := range []string{"a", "b", "c"} {
		o := PLOwner{Name: name}
		for i := 0; i < counts[name]; i++ {
			o.Pets = append(o.Pets, PLPet{Name: fmt.Sprintf("%s%d", name, i)})
		}
		if err := db.Create(&o).Error; err != nil {
			t.Fatalf("create: %v", err)
		}
	}
	ctx := context.Background()

	check := func(owners []PLOwner, limit int, desc bool) {
		t.Helper()
		if len(owners) != 3 {
			t.Fatalf("owners = %d", len(owners))
		}
		for _, o := range owners {
			want := min(counts[o.Name], limit)
			if len(o.Pets) != want {
				t.Errorf("%s: %d pets, want %d", o.Name, len(o.Pets), want)
			}
			names := make([]string, len(o.Pets))
			for i, p := range o.Pets {
				names[i] = p.Name
				if p.OwnerID != o.ID {
					t.Errorf("%s got pet of owner %d", o.Name, p.OwnerID)
				}
			}
			sorted := sort.SliceIsSorted(names, func(i, j int) bool {
				if desc {
					return names[i] > names[j]
				}
				return names[i] < names[j]
			})
			if !sorted {
				t.Errorf("%s pets not in order: %v", o.Name, names)
			}
			if desc && len(names) > 0 && names[0] != fmt.Sprintf("%s%d", o.Name, counts[o.Name]-1) {
				t.Errorf("%s: first pet %s, want the last one", o.Name, names[0])
			}
		}
	}

	owners, err := gorm.G[PLOwner](db).Preload("Pets", func(q gorm.PreloadBuilder) error {
		q.Order("name desc").LimitPerRecord(3)
		return nil
	}).Order("name").Find(ctx)
	if err != nil {
		t.Fatalf("preload desc: %v", err)
	}
	check(owners, 3, true)

	owners, err = gorm.G[PLOwner](db).Preload("Pets", func(q gorm.PreloadBuilder) error {
		q.Order("name").LimitPerRecord(1)
		return nil
	}).Order("name").Find(ctx)
	if err != nil {
		t.Fatalf("preload asc: %v", err)
	}
	check(owners, 1, false)

	// Default order: primary key descending (GORM's ROW_NUMBER default).
	owners, err = gorm.G[PLOwner](db).Preload("Pets", func(q gorm.PreloadBuilder) error {
		q.LimitPerRecord(2)
		return nil
	}).Order("name").Find(ctx)
	if err != nil {
		t.Fatalf("preload default order: %v", err)
	}
	for _, o := range owners {
		if want := min(counts[o.Name], 2); len(o.Pets) != want {
			t.Errorf("%s: %d pets, want %d", o.Name, len(o.Pets), want)
		}
		for i := 1; i < len(o.Pets); i++ {
			if o.Pets[i-1].ID < o.Pets[i].ID {
				t.Errorf("%s: pets not by id desc: %d before %d", o.Name, o.Pets[i-1].ID, o.Pets[i].ID)
			}
		}
	}
}

func TestPreloadManyToManyPartialCompositeKey(t *testing.T) {
	db := openPLDB(t, "pl_shared_blog_tags", &PLBlog{}, &PLTag{})
	if err := db.AutoMigrate(&PLBlog{}, &PLTag{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	blog := PLBlog{Locale: "ZH", Subject: "s", SharedTags: []PLTag{{Locale: "ZH", Value: "t1"}, {Locale: "ZH", Value: "t2"}}}
	if err := db.Save(&blog).Error; err != nil {
		t.Fatalf("save: %v", err)
	}
	en := PLBlog{ID: blog.ID, Locale: "EN"}
	if err := db.Create(&en).Error; err != nil {
		t.Fatalf("create en: %v", err)
	}
	// Each join row's foreign key events check that tags(id) / blogs(id)
	// exist; the id is part 0 of the composite record key.
	if err := db.Model(&blog).Association("SharedTags").Append(&PLTag{Locale: "ZH", Value: "t3"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if n := db.Model(&blog).Association("SharedTags").Count(); n != 3 {
		t.Errorf("zh shared tags = %d, want 3", n)
	}
	if n := db.Model(&en).Association("SharedTags").Count(); n != 3 {
		t.Errorf("en shared tags = %d, want 3 (shared by id)", n)
	}
	var got PLBlog
	if err := db.Preload("SharedTags").Where("id = ? AND locale = ?", blog.ID, "EN").First(&got).Error; err != nil || len(got.SharedTags) != 3 {
		t.Fatalf("preload = %d tags, %v", len(got.SharedTags), err)
	}
	// A join row that refers to a missing tag is still rejected.
	err := db.Table("pl_shared_blog_tags").Create(map[string]interface{}{"pl_blog_id": blog.ID, "pl_tag_id": 999999}).Error
	if err == nil {
		t.Error("join row to a missing tag was accepted")
	}
}
