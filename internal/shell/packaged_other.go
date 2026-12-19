//go:build !windows

package shell

func packaged() bool { return false }

// ShowError does nothing where a terminal or a log has the error.
func ShowError(error) {}
