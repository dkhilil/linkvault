package auth

import "context"

// CheckPassword is the check behind the in-app password prompts (changing
// the email or password, deleting the account). It shares the login's retry
// count and limit; the result is LoginSuccess, LoginInvalidCredentials or
// LoginTooManyAttempts with its Message.
func (c *Credentials) CheckPassword(ctx context.Context, userID int, hash, password string) (LoginResult, error) {
	return c.checkPassword(ctx, &User{ID: userID, Password: &hash}, password)
}
