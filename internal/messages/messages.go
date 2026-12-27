// Package messages lists the English text that the framework translates, which
// lang:publish writes to a language's file. Its test checks the lists against
// the framework's source and views.
package messages

// Texts are the messages besides the validation messages and [Plurals].
var Texts = []string{
	"All rights reserved.",
	"If the button doesn't work, paste this URL into your browser:",
	"Next",
	"Previous",
	"Reset password",
	"Reset your password",
	"The given data was invalid.",
	"The provided password is incorrect.",
	"The provided two-factor authentication code was invalid.",
	"These credentials do not match our records.",
	"This link expires in :minutes minutes. If you didn't ask to reset your password, you can ignore this email.",
	"This link expires in :minutes minutes. If you didn't create an account, you can ignore this email.",
	"This password reset token is invalid.",
	"Use the button below to verify the email address for your :app account.",
	"Verify email address",
	"Verify your email address",
	"We received a request to reset the password for your :app account. Use the button below to choose a new password.",
	"Your login has expired. Please log in again.",
}

// Plurals are the plural text of each message that depends on a count.
var Plurals = []string{
	"(and :count more errors)",
	"Too many attempts. Please try again in :seconds seconds.",
	"Too many login attempts. Please try again in :seconds seconds.",
}
