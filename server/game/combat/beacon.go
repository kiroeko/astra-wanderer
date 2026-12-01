package combat

// BeaconEnteredEvent is private to the authority's persistence consumers.
const BeaconEnteredEvent uint32 = 64

type BeaconVisit struct {
	Principal string `json:"principal"`
	Point     string `json:"point"`
}
