package combat

// BeaconEnteredEvent is private to the authority's persistence consumers.
const BeaconEnteredEvent uint32 = 64

type BeaconVisit struct {
	Principal string `json:"principal"`
	Point     string `json:"point"`
}

// BeaconProtection uses a withdrawing body's own position. The controlled and
// parked fighters use the controlled fighter's position.
func BeaconProtection(activeProtected, withdrawing bool, atWithdrawalPosition func() bool) bool {
	if withdrawing {
		return atWithdrawalPosition()
	}
	return activeProtected
}
