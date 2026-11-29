package schema

import _ "embed"

//go:embed primitives_v1.sql
var primitivesV1 string

func PrimitivesV1() Component {
	return Component{Name: "postgres_primitives", DDL: primitivesV1}
}
