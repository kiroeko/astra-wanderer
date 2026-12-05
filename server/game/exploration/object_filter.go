package exploration

func (layout *Layout) ValidWorldObjectFilter(sources []string) bool {
	seen := make(map[string]bool, len(sources))
	for _, source := range sources {
		if _, found := layout.WorldObject(source); !found || seen[source] {
			return false
		}
		seen[source] = true
	}
	return true
}
