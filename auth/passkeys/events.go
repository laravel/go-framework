package passkeys

// Registered is dispatched when [Register] saves a new passkey to User's
// account.
type Registered[U any] struct {
	User    U
	Passkey Passkey
}

// Verified is dispatched when [Login] or [Confirm] accepts a passkey, before
// the application logs the user in. Passkey is the row as the ceremony
// updated it, with the new counter, backup state, and LastUsedAt.
type Verified[U any] struct {
	User    U
	Passkey Passkey
}

// SignCountRegressed is dispatched, before [Verified], when [Login] or
// [Confirm] accepts a synced passkey whose signature counter didn't
// increase. A passkey that can't sync fails the ceremony in that case
// instead, since its counter going backward suggests a cloned authenticator.
// A synced passkey is copied between the user's devices by design, and
// providers that sync a counter can report an older one, so failing would
// lock its user out. SignCount is the counter the authenticator reported,
// and Passkey keeps the higher one it had.
type SignCountRegressed[U any] struct {
	User      U
	Passkey   Passkey
	SignCount uint32
}

// Deleted is dispatched when [Delete] removes a passkey from User's account.
type Deleted[U any] struct {
	User    U
	Passkey Passkey
}
