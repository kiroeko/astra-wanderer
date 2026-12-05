package matchmaking

import (
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

type Request struct {
	Mode              string                  `json:"mode"`
	PartyID           string                  `json:"party_id"`
	CharacterID       string                  `json:"character_id"`
	RoomID            string                  `json:"room_id"`
	Region            string                  `json:"region,omitempty"`
	MinPlayers        int                     `json:"min_players,omitempty"`
	MaxLevelGap       int                     `json:"max_level_gap,omitempty"`
	Labels            map[string]string       `json:"labels,omitempty"`
	NumericProperties NumericProperties       `json:"numeric_properties,omitempty"`
	NumericFilters    map[string]NumericRange `json:"numeric_filters,omitempty"`
	StringProperties  map[string]string       `json:"string_properties,omitempty"`
	StringFilters     map[string][]string     `json:"string_filters,omitempty"`
}

type NumericRange struct {
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
}

// JSON null names a missing measurement and must not become numeric zero.
type NumericProperties map[string]float64

func (p *NumericProperties) UnmarshalJSON(data []byte) error {
	var values map[string]*float64
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	if values == nil {
		*p = nil
		return nil
	}
	result := make(NumericProperties, len(values))
	for name, value := range values {
		if value == nil || !Finite(*value) {
			return ErrInvalid
		}
		result[name] = *value
	}
	*p = result
	return nil
}

func Finite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }

func (r NumericRange) Valid() bool {
	return (r.Min != nil || r.Max != nil) && (r.Min == nil || Finite(*r.Min)) &&
		(r.Max == nil || Finite(*r.Max)) && (r.Min == nil || r.Max == nil || *r.Min <= *r.Max)
}

type Status struct {
	ID           string           `json:"id"`
	Mode         string           `json:"mode"`
	State        string           `json:"state"`
	Players      int              `json:"players"`
	ExpiresAt    time.Time        `json:"expires_at"`
	Grant        *admission.Grant `json:"grant,omitempty"`
	Confirmation *Confirmation    `json:"confirmation,omitempty"`
	Failure      string           `json:"failure,omitempty"`
	GrantSession string           `json:"-"`
}

type TicketData struct {
	FormatVersion       uint32             `json:"format_version"`
	Leader              string             `json:"leader"`
	Request             Request            `json:"request"`
	Members             []admission.Member `json:"members"`
	Grants              []admission.Grant  `json:"grants,omitempty"`
	LowLevel            int                `json:"low_level"`
	HighLevel           int                `json:"high_level"`
	RoomPlan            *RoomPlan          `json:"room_plan,omitempty"`
	ConfirmationNext    string             `json:"confirmation_next_state,omitempty"`
	ConfirmationFailure string             `json:"confirmation_failure,omitempty"`
	DeclinedBy          string             `json:"confirmation_declined_by,omitempty"`
}

type Ticket struct {
	ID, State, Batch string
	Created, Expires time.Time
	ConfirmUntil     sql.NullTime
	Confirmation     Confirmation
	ConfirmationOpen bool
	Data             TicketData
}

// ProposalRejected identifies a member who became ineligible before the
// proposal could commit. The caller can fail just their queued ticket.
type ProposalRejected struct {
	Account string
	Cause   error
}

func (rejection *ProposalRejected) Error() string { return rejection.Cause.Error() }
func (rejection *ProposalRejected) Unwrap() error { return rejection.Cause }

func (t *Ticket) Status(slot int) Status {
	status := Status{ID: t.ID, Mode: t.Data.Request.Mode, State: t.State, Players: len(t.Data.Members), ExpiresAt: t.Expires}
	switch t.State {
	case "confirming":
		confirmation := t.Confirmation
		confirmation.ID, confirmation.Deadline = t.Batch, t.ConfirmUntil.Time
		status.Confirmation = &confirmation
	case "preparing", "allocating":
		status.State = "queued"
	case "matched":
		if slot >= 0 && slot < len(t.Data.Grants) && slot < len(t.Data.Members) {
			status.Grant = &t.Data.Grants[slot]
			if access := t.Data.Members[slot].RoomAccess; access != nil {
				status.GrantSession = access.Session
			}
		}
	case "failed":
		status.Failure = t.Data.ConfirmationFailure
	}
	return status
}

type Confirmation struct {
	ID        string    `json:"id"`
	Deadline  time.Time `json:"deadline"`
	Players   int       `json:"players"`
	Accepted  int       `json:"accepted"`
	Confirmed bool      `json:"confirmed"`
}

const (
	ConfirmationDeclined = "confirmation_declined"
	ConfirmationTimeout  = "confirmation_timeout"
)

// RoomPlan chooses an existing room of the same mode or names a room for
// the platform to allocate. The zero value uses the default hidden room.
type RoomPlan struct {
	RoomID   string `json:"room_id,omitempty"`
	RoomName string `json:"room_name,omitempty"`
}

func (ticket *Ticket) DestinationRoom() string {
	if ticket.Data.RoomPlan != nil {
		return ticket.Data.RoomPlan.RoomID
	}
	return ticket.Data.Request.RoomID
}

type QueuePosition struct {
	Created time.Time
	ID      string
}

func (position QueuePosition) Index(tickets []*Ticket) int {
	first := sort.Search(len(tickets), func(i int) bool {
		return tickets[i].Created.After(position.Created) || tickets[i].Created.Equal(position.Created) && tickets[i].ID >= position.ID
	})
	if first == len(tickets) {
		return 0 // The remaining tail was removed since the prior pass.
	}
	return first
}
