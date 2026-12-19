package limiter

// The dynamic speed limit itself lives in Limiter.UpdateDynamicSpeedLimit
// (limiter.go), driven by node.Controller.SpeedChecker. The former
// AddDynamicSpeedLimit helper here had no callers and was destructive:
// it replaced the whole UserLimitInfo, wiping UID, static SpeedLimit
// and DeviceLimit, so it was removed rather than wired up.

// determineSpeedLimit returns the minimum non-zero rate.
// Negative values (malformed panel/config data) are treated as
// "no limit" for that side instead of cancelling the other side.
func determineSpeedLimit(limit1, limit2 int) (limit int) {
	if limit1 < 0 {
		limit1 = 0
	}
	if limit2 < 0 {
		limit2 = 0
	}
	if limit1 == 0 || limit2 == 0 {
		if limit1 > limit2 {
			return limit1
		} else if limit1 < limit2 {
			return limit2
		} else {
			return 0
		}
	} else {
		if limit1 > limit2 {
			return limit2
		} else if limit1 < limit2 {
			return limit1
		} else {
			return limit1
		}
	}
}
