package netcode

// MustParseStateGraph loads a generated declaration validated by the generator.
func MustParseStateGraph(data []byte) *StateGraph {
	schema, err := ParseStateGraph(data)
	if err != nil {
		panic(err)
	}
	return schema
}
