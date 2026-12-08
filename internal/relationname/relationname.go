// Package relationname lets packages that hold a relationship's name, such as
// factory, call the model functions that take a pointer to its field.
package relationname

// A Name is a relationship's name, which the model functions accept in place
// of a pointer to its field.
type Name string

// Of returns a pointer to name as a Name.
func Of(name string) *Name {
	n := Name(name)

	return &n
}
