package modes

// withBootNotice adds a boot notice to the status line on a row of its own.
// The line already holds what launch found, the jail notice for one, and a
// notice must not replace it.
func withBootNotice(status, notice string) string {
	switch {
	case notice == "":
		return status
	case status == "":
		return notice
	default:
		return status + "\n" + notice
	}
}
