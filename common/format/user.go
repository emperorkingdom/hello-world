package format

// UserTag builds the limiter/counter key for a user on a node.
// Plain concatenation instead of fmt.Sprintf: this runs per
// connection (and per chunk on the hy2 path).
func UserTag(tag string, uuid string) string {
	return tag + "|" + uuid
}
