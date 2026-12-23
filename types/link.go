package types

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm/schema"
)

// Identifiable is implemented by models that expose their record id
// (models.BaseModel does); Link uses it to fill Link.ID from a fetched record.
type Identifiable interface {
	GetID() *RecordID
}

// Link is a record<T> reference to a record of T. ID is the linked record id
// (set it to write the link); Data holds the linked record once it is fetched
// (db.Preload("Field") or a clauses.Fetch), and is nil otherwise.
type Link[T any] struct {
	ID   *RecordID
	Data *T
}

// UnmarshalJSON accepts either a record id or a fetched record object.
func (l *Link[T]) UnmarshalJSON(data []byte) error {
	// 1. Caso FETCH: Intentamos desserializar el objeto completo (T)
	// Si el primer caracter es '{', es un objeto
	if len(data) > 0 && data[0] == '{' {
		var obj T
		// Use surrealMapToStruct to respect GORM tags
		if err := surrealMapToStruct(&obj, data); err == nil {
			l.Data = &obj
			// Aquí podrías extraer el ID del objeto si tu struct T tiene campo ID
			if getter, ok := any(&obj).(Identifiable); ok {
				l.ID = getter.GetID()
			}
			return nil
		}
	}

	// 2. Caso NO FETCH: Intentamos desserializar solo el RecordID
	var id RecordID
	if err := json.Unmarshal(data, &id); err == nil {
		l.ID = &id
		return nil
	}

	return nil
}

func (l *Link[T]) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	// 1. Intentamos convertir a bytes (normalmente Surreal envía JSON como bytes o string)
	var data []byte
	switch v := value.(type) {
	case []byte:
		data = v
	case string:
		data = []byte(v)
	default:
		// Handle map/slice directly if driver returns it?
		// Fallback to json marshal
		b, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("tipo no soportado para Link: %T", value)
		}
		data = b
	}

	if len(data) == 0 {
		return nil
	}

	// 2. Si empieza con '{', es un objeto (FETCH realizado)
	if len(data) > 0 && data[0] == '{' {
		var obj T
		// Usamos surrealMapToStruct para respetar tags de GORM (column:...)
		if err := surrealMapToStruct(&obj, data); err != nil {
			return err
		}
		l.Data = &obj

		if getter, ok := any(&obj).(Identifiable); ok {
			l.ID = getter.GetID()
		}

		return nil
	}

	// 3. Not an object: treat it as the record ID string (e.g. "book:123").
	// l.ID may be nil at this point, so always allocate before writing to it
	// (parseInto has a pointer receiver and would panic on a nil receiver).
	if l.ID == nil {
		l.ID = &RecordID{}
	}
	// SurrealDB sometimes wraps the id in extra quotes ("\"book:1\""); decode as a
	// JSON string first and fall back to the raw bytes.
	var idString string
	if err := json.Unmarshal(data, &idString); err == nil {
		return l.ID.parseInto(idString)
	}
	return l.ID.parseInto(string(data))
}

// Value implements driver.Valuer: only the linked record id is written, never
// the nested Data.
func (l Link[T]) Value() (driver.Value, error) {
	if l.ID != nil {
		return l.ID, nil
	}
	// Si tenemos el objeto cargado pero no el ID separado, intentamos obtener el ID del objeto
	// (Esto depende de tu lógica, pero por seguridad devolvemos nil si no hay ID)
	// Try to get ID from Data
	if l.Data != nil {
		val := reflect.ValueOf(l.Data)
		if val.Kind() == reflect.Ptr {
			val = val.Elem()
		}
		if val.Kind() == reflect.Struct {
			// Naive check for ID field?
			// Best to rely on interface
			if getter, ok := any(l.Data).(Identifiable); ok {
				return getter.GetID(), nil
			}
		}
	}

	return nil, nil
}

// MarshalJSON encodes the link as the fetched record when Data is set, and as
// the record id otherwise (not as {"ID": ..., "Data": ...}).
func (l Link[T]) MarshalJSON() ([]byte, error) {
	if l.Data != nil {
		return json.Marshal(l.Data) // Devuelve el objeto completo
	}
	if l.ID != nil {
		return json.Marshal(l.ID.String()) // Devuelve solo el string ID
	}
	return json.Marshal(nil)
}

func (l Link[T]) MarshalCBOR() ([]byte, error) {
	if l.ID != nil {
		return l.ID.MarshalCBOR()
	}
	nilCustom := models.CustomNil{}
	return nilCustom.MarshalCBOR()
}

// GormDataType returns the SurrealDB record type for this Link.
// It tries to discover the target table for T (via TableName() or reflection)
// and returns record<table> so that SurrealDB knows the exact reference.
func (Link[T]) GormDataType() string {
	var zero T
	v := reflect.ValueOf(&zero).Elem()

	// Try pointer receiver: (*T).TableName()
	if v.CanAddr() {
		addr := v.Addr()
		if m := addr.MethodByName("TableName"); m.IsValid() {
			out := m.Call(nil)
			if len(out) == 1 && out[0].Kind() == reflect.String {
				return fmt.Sprintf("record<%s>", out[0].String())
			}
		}
	}

	// Try value receiver: (T).TableName()
	if m := v.MethodByName("TableName"); m.IsValid() {
		out := m.Call(nil)
		if len(out) == 1 && out[0].Kind() == reflect.String {
			return fmt.Sprintf("record<%s>", out[0].String())
		}
	}

	// Fallback: derive table name from the type name using GORM naming strategy.
	rt := v.Type()
	if rt.Kind() == reflect.Ptr {
		rt = rt.Elem()
	}
	if rt.Kind() == reflect.Struct {
		ns := schema.NamingStrategy{}
		table := ns.TableName(rt.Name())
		return fmt.Sprintf("record<%s>", table)
	}

	return "record"
}
