// Package socialdrivers carries the social login providers that an
// application adds from package laravel, which builds the application, to
// package auth/social, which logs users in with them.
package socialdrivers

// Drivers are the providers that an application and its packages add, by
// name. Each value is a social.Driver.
type Drivers map[string]any
