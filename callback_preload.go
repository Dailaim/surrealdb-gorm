package surrealdb

import (
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	"github.com/dailaim/surrealdb-gorm/v2/clauses"
)

// handlePreloadAsFetch converts Preloads to FETCH or graph-traversal SELECT expressions.
func handlePreloadAsFetch(db *gorm.DB) {
	if db.Error != nil {
		return
	}
	if len(db.Statement.Preloads) == 0 {
		return
	}
	if db.Statement.Schema == nil {
		return // no model (Table("users")): gorm:preload reports ErrModelValueRequired
	}

	dialector, _ := db.Dialector.(*Dialector)

	var fetchFields []string
	var graphFields []string

	// GORM relationships (belongs-to, has-one, has-many, many2many with a
	// join table) are preloaded by GORM's own preloader (gorm:preload), which
	// queries the related table by foreign key: `WHERE user_id IN (...)`,
	// `WHERE id IN (...)` (mapped to record ids, see mapKeyComparisons). That
	// works for integer and RecordID keys alike. What is left — record-link
	// fields (types.Link / SliceLink) and many2many through an edge table — is
	// done natively below.
	native := map[string][]interface{}{}
	var fetchNames []string
	for key, args := range db.Statement.Preloads {
		for _, name := range expandPreloadNames(db.Statement.Schema, map[string][]interface{}{key: nil}) {
			if dialector != nil && isForeignKeyPreload(dialector, db.Statement.Schema, name) {
				native[name] = args
			} else {
				fetchNames = append(fetchNames, name)
			}
		}
	}
	sort.Strings(fetchNames)

	for _, name := range fetchNames {
		// Check if this is a many2many whose join table is an edge table.
		if dialector != nil && db.Statement.Schema != nil {
			if rel, ok := db.Statement.Schema.Relationships.Relations[name]; ok {
				if rel.Type == "many_to_many" && rel.JoinTable != nil {
					if registeredEdge, found := dialector.FindEdgeTable(rel.JoinTable.Table); found {
						relatedTable := ""
						if rel.FieldSchema != nil {
							relatedTable = rel.FieldSchema.Table
						} else {
							relatedTable = db.NamingStrategy.TableName(name)
						}
						fieldAlias := db.NamingStrategy.ColumnName("", name)

						forward := true
						if rel.FieldSchema != nil && db.Statement.Schema != nil {
							for _, ref := range rel.References {
								if ref.OwnPrimaryKey {
									if ref.ForeignKey != nil && ref.ForeignKey.DBName == "out" {
										forward = false
									}
									break
								}
							}
						}

						var expr string
						if forward {
							expr = fmt.Sprintf("->%s->%s AS %s", registeredEdge, relatedTable, fieldAlias)
						} else {
							expr = fmt.Sprintf("<-%s<-%s AS %s", registeredEdge, relatedTable, fieldAlias)
						}
						graphFields = append(graphFields, expr)
						continue
					}
				}
			}
		}

		// Regular preload → FETCH
		parts := strings.Split(name, ".")
		var dbParts []string
		currentSchema := db.Statement.Schema

		for _, part := range parts {
			mapped := part
			if currentSchema != nil {
				if field := currentSchema.LookUpField(part); field != nil && field.DBName != "" {
					mapped = field.DBName
					if field.Schema != nil {
						currentSchema = field.Schema
					} else {
						currentSchema = nil
					}
				}
			}
			if mapped == part {
				mapped = db.NamingStrategy.ColumnName("", part)
			}
			if mapped == "" {
				continue
			}
			dbParts = append(dbParts, mapped)
		}

		var currentPath string
		for i, dbPart := range dbParts {
			if i == 0 {
				currentPath = dbPart
			} else {
				currentPath = currentPath + "." + dbPart
			}
			fetchFields = append(fetchFields, currentPath)
		}
	}

	seen := make(map[string]bool)
	var uniqueFetch []string
	for _, f := range fetchFields {
		if !seen[f] {
			seen[f] = true
			uniqueFetch = append(uniqueFetch, f)
		}
	}

	if len(uniqueFetch) > 0 {
		db.Statement.AddClause(clauses.Fetch{Fields: uniqueFetch})
	}
	if len(graphFields) > 0 {
		db.Statement.AddClause(clauses.GraphSelect{Fields: graphFields})
	}
	if len(native) == 0 {
		native = nil
	}
	db.Statement.Preloads = native
}

// isForeignKeyPreload reports whether the preload path name starts with a
// GORM relationship that GORM's preloader handles by foreign key, i.e. any
// relationship except a many2many whose join table is an edge table.
// Relationships of embedded structs ("Address.Country") count too.
func isForeignKeyPreload(d *Dialector, sch *schema.Schema, name string) bool {
	if sch == nil {
		return false
	}
	first := strings.SplitN(name, ".", 2)[0]
	rel, ok := sch.Relationships.Relations[first]
	if !ok {
		if _, embedded := sch.Relationships.EmbeddedRelations[first]; embedded {
			return true
		}
		return false
	}
	if rel.Type == schema.Many2Many && rel.JoinTable != nil {
		if _, isEdge := d.FindEdgeTable(rel.JoinTable.Table); isEdge {
			return false
		}
	}
	return len(rel.References) > 0
}

// expandPreloadNames returns the preload paths with GORM's
// clause.Associations placeholder ("~~~as~~~") replaced by the names of the
// relationships at that level, the way GORM's own preloader does: at the top
// level (Preload(clause.Associations)) and after a nested path
// (Preload("Orders." + clause.Associations)). Relationships of embedded
// structs are included by their embedded path. The result is sorted, so the
// generated FETCH list is deterministic.
func expandPreloadNames(sch *schema.Schema, preloads map[string][]interface{}) []string {
	seen := make(map[string]bool)
	var out []string
	var expand func(s *schema.Schema, prefix string, parts []string)
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	expand = func(s *schema.Schema, prefix string, parts []string) {
		if len(parts) == 0 {
			if prefix != "" {
				add(prefix)
			}
			return
		}
		join := func(name string) string {
			if prefix == "" {
				return name
			}
			return prefix + "." + name
		}
		if parts[0] != clause.Associations {
			var next *schema.Schema
			if s != nil {
				if rel, ok := s.Relationships.Relations[parts[0]]; ok {
					next = rel.FieldSchema
				}
			}
			expand(next, join(parts[0]), parts[1:])
			return
		}
		if s == nil {
			return // unknown schema: nothing to expand the placeholder into
		}
		for _, name := range relationNames(s) {
			var next *schema.Schema
			if rel, ok := s.Relationships.Relations[name]; ok {
				next = rel.FieldSchema
			}
			expand(next, join(name), parts[1:])
		}
	}
	for name := range preloads {
		expand(sch, "", strings.Split(name, "."))
	}
	sort.Strings(out)
	return out
}

// relationNames lists the relationships declared directly on s (not the ones
// it inherits through a relation), plus those of its embedded structs as
// dotted paths ("Address.Country").
func relationNames(s *schema.Schema) []string {
	var names []string
	for _, rel := range s.Relationships.Relations {
		if rel.Schema == s && len(rel.Field.EmbeddedBindNames) <= 1 {
			names = append(names, rel.Name)
		}
	}
	var embedded func(r *schema.Relationships)
	embedded = func(r *schema.Relationships) {
		if r == nil {
			return
		}
		for _, rel := range r.Relations {
			if len(rel.Field.EmbeddedBindNames) > 1 {
				names = append(names, strings.Join(rel.Field.EmbeddedBindNames, "."))
			}
		}
		for _, sub := range r.EmbeddedRelations {
			embedded(sub)
		}
	}
	for _, r := range s.Relationships.EmbeddedRelations {
		embedded(r)
	}
	sort.Strings(names)
	return names
}
