package agentruntimes

import "context"

// UseLoginPath does nothing on Windows: a program started from the Start menu
// gets the person's own PATH.
func UseLoginPath(context.Context) error { return nil }
