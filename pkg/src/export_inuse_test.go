package src

// FailMoveOnce makes the next branch move fail with err, as when the
// checkout's files are held open, and restores the real move after that.
func FailMoveOnce(err error) (restore func()) {
	real := moveBranch
	moveBranch = func(home, dir, repo, branch, sha string) error {
		moveBranch = real
		return err
	}
	return func() { moveBranch = real }
}
