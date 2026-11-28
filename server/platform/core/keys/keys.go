// Package keys validates short identifiers shared by storage, services, and APIs.
package keys

func Valid(key string, maximum int) bool {
	if key == "" || len(key) > maximum {
		return false
	}
	for _, character := range key {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '_' || character == '-' || character == '.') {
			return false
		}
	}
	return true
}
