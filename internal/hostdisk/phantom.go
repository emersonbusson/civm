package hostdisk

func IsPhantomReclaim(taskRunning, scriptProcessAlive, reclaimLockHeld bool) bool {
	return taskRunning && !scriptProcessAlive && !reclaimLockHeld
}
