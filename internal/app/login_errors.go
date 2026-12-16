package app

import "fmt"

// PasswordExpiredError is a refused login whose cause is known: the password is
// right, but the server will not open a session until it has been changed. No
// retry and no .env edit alone can fix it; someone has to set a new password in
// the account's web self-care first. A source puts it in the chain of its Auth
// error so the alert can say exactly that instead of "fix the credentials".
type PasswordExpiredError struct {
	Account string // the login whose password expired
	Portal  string // address of the web self-care where it is changed
	Setting string // .env key holding the password; empty when the login does not use one
	Err     error  // what the server answered
}

// Error says where to change the password, then what the server answered.
func (e *PasswordExpiredError) Error() string {
	return fmt.Sprintf("the password of account %s has expired; change it in the account's web self-care (%s): %v",
		e.Account, e.Portal, e.Err)
}

// Unwrap exposes the server's answer.
func (e *PasswordExpiredError) Unwrap() error { return e.Err }

// LoginLockedError is a refused login whose cause is known: the server has
// locked the login for a while after too many attempts. Nothing in .env is
// wrong; the lock has to lapse or be lifted by the provider.
type LoginLockedError struct {
	Account string // the login that is locked
	Err     error  // what the server answered
}

// Error names the locked account, then what the server answered.
func (e *LoginLockedError) Error() string {
	return fmt.Sprintf("the login of account %s is locked after too many attempts: %v", e.Account, e.Err)
}

// Unwrap exposes the server's answer.
func (e *LoginLockedError) Unwrap() error { return e.Err }
