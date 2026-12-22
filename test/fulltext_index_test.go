package surrealdb_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
)

type FtArticle struct {
	models.BaseModel
	Title string `json:"title" gorm:"index:idx_ft_title,class:FULLTEXT,option:analyzer:ft_simple"`
}

// class:FULLTEXT used to emit `SEARCH ANALYZER`, the SurrealDB v2 syntax, which
// is a parse error on v3 and v4.
func TestFulltextIndex(t *testing.T) {
	db := setupDB(t)
	m := surrealdb.Migrator{Migrator: db.Migrator().(surrealdb.Migrator).Migrator}
	db.Exec("REMOVE TABLE IF EXISTS ft_articles")
	require.NoError(t, m.DefineBasicAnalyzer("ft_simple"))
	t.Cleanup(func() {
		db.Exec("REMOVE TABLE IF EXISTS ft_articles")
		_ = m.RemoveAnalyzer("ft_simple")
	})

	require.NoError(t, db.AutoMigrate(&FtArticle{}))
	require.True(t, db.Migrator().HasIndex(&FtArticle{}, "idx_ft_title"))

	require.NoError(t, db.Create(&FtArticle{Title: "Hola mundo"}).Error)
	require.NoError(t, db.Create(&FtArticle{Title: "Adios"}).Error)

	var out []FtArticle
	require.NoError(t, db.Where("title @@ ?", "hola").Find(&out).Error)
	require.Len(t, out, 1)
	require.Equal(t, "Hola mundo", out[0].Title)
}

type MtreeDoc struct {
	models.BaseModel
	Emb []float64 `json:"emb" gorm:"type:array<float>;index:idx_mtree_emb,class:MTREE,option:dimension=3"`
}

func TestMtreeIndexRejected(t *testing.T) {
	db := setupDB(t)
	db.Exec("REMOVE TABLE IF EXISTS mtree_docs")
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS mtree_docs") })

	err := db.AutoMigrate(&MtreeDoc{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "use class:HNSW")
}
