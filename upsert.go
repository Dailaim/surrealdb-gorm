package surrealdb

import (
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// Upserts: a create whose rows carry their record id (see record_key.go), or
// that has an OnConflict clause, is sent as one SurrealQL INSERT:
//
//	INSERT [IGNORE] INTO `table` $data [ON DUPLICATE KEY UPDATE col = $input.col, ...]
//
// A duplicate primary key is a duplicate record id: a plain Create fails with
// "already exists", OnConflict{DoNothing} becomes INSERT IGNORE, and
// UpdateAll / DoUpdates become ON DUPLICATE KEY UPDATE (`excluded.col` →
// `$input.col`). Save on a value whose record does not exist yet ends here too
// (GORM retries a Save that updated nothing as Create + OnConflict{UpdateAll}),
// so Save upserts. The rows themselves are built by createRecords
// (callback_create.go), so every create path shares GORM's value semantics.

// createOnConflict returns the statement's ON CONFLICT clause when it asks for
// anything (DoNothing or updates). callbacks.ConvertToCreateValues has already
// expanded UpdateAll into DoUpdates (or DoNothing when nothing is updatable).
func createOnConflict(stmt *gorm.Statement) (clause.OnConflict, bool) {
	c, ok := stmt.Clauses["ON CONFLICT"]
	if !ok {
		return clause.OnConflict{}, false
	}
	oc, ok := c.Expression.(clause.OnConflict)
	if !ok || (!oc.DoNothing && !oc.UpdateAll && len(oc.DoUpdates) == 0) {
		return clause.OnConflict{}, false
	}
	return oc, true
}

// insertSQL builds the INSERT for rows bound to $data. With hasConflict, the
// OnConflict clause oc decides between INSERT IGNORE and ON DUPLICATE KEY
// UPDATE; values of literal assignments are added to params.
func insertSQL(sch *schema.Schema, table string, oc clause.OnConflict, hasConflict bool, params map[string]interface{}) (string, error) {
	var set []string
	if hasConflict && !oc.DoNothing {
		var err error
		if set, err = conflictAssignments(sch, oc, params); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	b.WriteString("INSERT ")
	if hasConflict && len(set) == 0 {
		b.WriteString("IGNORE ") // DoNothing, or nothing to update
	}
	b.WriteString("INTO ")
	b.WriteString(quoteIdent(table))
	b.WriteString(" $data")
	if len(set) > 0 {
		b.WriteString(" ON DUPLICATE KEY UPDATE ")
		b.WriteString(strings.Join(set, ", "))
	}
	return b.String(), nil
}

// conflictAssignments renders the ON DUPLICATE KEY UPDATE list. DoUpdates is
// taken as is, with `excluded.col` (as built by clause.AssignmentColumns and
// by GORM's UpdateAll expansion) mapped to `$input.col`. An UpdateAll that was
// not expanded (no schema columns to go by) updates every updatable,
// non-primary-key column except creation times with the incoming value. The
// record id (`id`) is never reassigned.
func conflictAssignments(sch *schema.Schema, oc clause.OnConflict, params map[string]interface{}) ([]string, error) {
	var set []string
	if len(oc.DoUpdates) == 0 {
		if !oc.UpdateAll || sch == nil {
			return nil, nil
		}
		for _, f := range sch.Fields {
			if f.DBName == "" || f.DBName == "id" || f.PrimaryKey || !f.Updatable || f.AutoCreateTime > 0 {
				continue
			}
			set = append(set, fmt.Sprintf("%s = $input.%s", quoteIdent(f.DBName), quoteIdent(f.DBName)))
		}
		return set, nil
	}
	for i, a := range oc.DoUpdates {
		if a.Column.Name == "id" {
			continue
		}
		col := quoteIdent(a.Column.Name)
		switch v := a.Value.(type) {
		case clause.Column:
			if v.Table == "excluded" {
				set = append(set, fmt.Sprintf("%s = $input.%s", col, quoteIdent(v.Name)))
			} else {
				set = append(set, fmt.Sprintf("%s = %s", col, quoteIdent(v.Name)))
			}
		case clause.Expr:
			// gorm.Expr("age + ?", 1): each ? becomes a parameter.
			if strings.Count(v.SQL, "?") != len(v.Vars) {
				return nil, fmt.Errorf("surrealdb: OnConflict DoUpdates expression %q has %d arguments for %d placeholders", v.SQL, len(v.Vars), strings.Count(v.SQL, "?"))
			}
			sql := v.SQL
			for j, arg := range v.Vars {
				key := fmt.Sprintf("u%d_%d", i+1, j+1)
				sv, ok, err := createValue(arg)
				if err != nil {
					return nil, fmt.Errorf("surrealdb: OnConflict value of %s: %w", a.Column.Name, err)
				}
				if !ok {
					sv = nil
				}
				params[key] = sv
				sql = strings.Replace(sql, "?", "$"+key, 1)
			}
			set = append(set, fmt.Sprintf("%s = %s", col, sql))
		default:
			key := fmt.Sprintf("u%d", i+1)
			sv, ok, err := createValue(v)
			if err != nil {
				return nil, fmt.Errorf("surrealdb: OnConflict value of %s: %w", a.Column.Name, err)
			}
			if !ok {
				sv = nil
			}
			params[key] = sv
			set = append(set, fmt.Sprintf("%s = $%s", col, key))
		}
	}
	return set, nil
}

// quoteIdent backtick-quotes a SurrealQL identifier (table or field name).
func quoteIdent(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "\\`") + "`"
}
