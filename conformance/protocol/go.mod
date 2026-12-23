// Driver adapter for SurrealDB's cross-SDK conformance scenarios
// (github.com/surrealdb/surrealdb-protocol, conformance/). See README.md.
// Separate module so it is NOT part of the published surrealdb-gorm module.
module github.com/dailaim/surrealdb-gorm/v2/conformance/protocol

go 1.25.5

require (
	github.com/dailaim/surrealdb-gorm/v2 v2.0.0
	github.com/surrealdb/surrealdb.go/v2 v2.0.1
	gorm.io/gorm v1.31.2
)

require (
	github.com/dolthub/maphash v0.1.0 // indirect
	github.com/fxamacker/cbor/v2 v2.9.2 // indirect
	github.com/gofrs/uuid v4.4.0+incompatible // indirect
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/jinzhu/inflection v1.0.0 // indirect
	github.com/jinzhu/now v1.1.5 // indirect
	github.com/klauspost/compress v1.18.7 // indirect
	github.com/lxzan/gws v1.8.9 // indirect
	github.com/shopspring/decimal v1.4.0 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	golang.org/x/text v0.20.0 // indirect
)

replace github.com/dailaim/surrealdb-gorm/v2 => ../..
