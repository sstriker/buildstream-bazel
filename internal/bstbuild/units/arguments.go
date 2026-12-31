package units

// InsertAfter returns the arguments of a command with others after some of these, by index.
// An input can consist of several objects, and linkers only get what the ones before a library
// need from that.
func InsertAfter(arguments []string, following map[int][]string) []string {
	result := make([]string, 0, len(arguments))
	for i, a := range arguments {
		result = append(append(result, a), following[i]...)
	}
	return result
}
