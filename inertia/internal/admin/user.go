// Package admin exists so inertia's TypeScript tests can collide on the name User.
package admin

type User struct {
	ID int `json:"id"`
}
