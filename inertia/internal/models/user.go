// Package models exists so inertia's TypeScript tests can collide on the name User.
package models

type User struct {
	Name string `json:"name"`
}
