package backend

import (
	"context"
	"maps"
	"math/rand"
	"slices"
	"strconv"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func candidateTestParty(request matchmaking.Request) searchParty {
	party := searchParty{Ticket: &matchmaking.Ticket{Data: matchmaking.TicketData{Request: request}}}
	for key, limits := range request.NumericFilters {
		party.filters = append(party.filters, matchFilter{key, limits})
	}
	for key, values := range request.StringFilters {
		party.stringFilters = append(party.stringFilters, stringMatchFilter{key, values})
	}
	return party
}

func TestCandidateIndexPartitionsCanonicalLabels(t *testing.T) {
	first := matchmaking.Request{Region: "east", Labels: map[string]string{"weather": "clear", "difficulty": "hard"}}
	same := matchmaking.Request{Region: "east", Labels: map[string]string{"difficulty": "hard", "weather": "clear"}}
	parties := []searchParty{
		candidateTestParty(first),
		candidateTestParty(matchmaking.Request{Region: "west", Labels: same.Labels}),
		candidateTestParty(same),
		candidateTestParty(matchmaking.Request{Region: "east", Labels: map[string]string{"difficulty": "hard"}}),
		candidateTestParty(same),
		candidateTestParty(matchmaking.Request{Region: "east"}),
		candidateTestParty(matchmaking.Request{Region: "east", Labels: map[string]string{}}),
	}
	index := newMatchCandidateIndex(t.Context(), parties)
	if got, _ := index.candidates(0, []int{-1}); !slices.Equal(got, []int{-1, 2, 4}) {
		t.Fatalf("wrong canonical region/label bucket or scratch prefix: %v", got)
	}
	if got, _ := index.candidates(2, nil); !slices.Equal(got, []int{4}) {
		t.Fatalf("candidate lookup crossed the anchor: %v", got)
	}
	if got, _ := index.candidates(5, nil); !slices.Equal(got, []int{6}) {
		t.Fatalf("nil and empty labels have different equality: %v", got)
	}
	// A fingerprint made with unescaped delimiters would alias these maps.
	a := matchmaking.Request{Labels: map[string]string{"x=y": "z"}}
	b := matchmaking.Request{Labels: map[string]string{"x": "y=z"}}
	if candidateBucketKey(a) == candidateBucketKey(b) {
		t.Fatal("unequal label maps received the same canonical key")
	}
}

func TestCandidateIndexSelectsTypedFIFOShortlists(t *testing.T) {
	minRating, maxRating := 4.0, 6.0
	parties := []searchParty{
		candidateTestParty(matchmaking.Request{NumericFilters: map[string]matchmaking.NumericRange{"rating": {Min: &minRating, Max: &maxRating}}}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 6}}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 8}}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 5}}),
		candidateTestParty(matchmaking.Request{}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 4}}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 6}}),
	}
	index := newMatchCandidateIndex(t.Context(), parties)
	if got, _ := index.candidates(0, nil); !slices.Equal(got, []int{1, 3, 5, 6}) {
		t.Fatalf("numeric posting changed FIFO order or lost an inclusive endpoint: %v", got)
	}
	parties = []searchParty{
		candidateTestParty(matchmaking.Request{StringFilters: map[string][]string{"role": {"healer", "tank"}}}),
		candidateTestParty(matchmaking.Request{StringProperties: map[string]string{"role": "tank"}}),
		candidateTestParty(matchmaking.Request{StringProperties: map[string]string{"role": "healer"}}),
		candidateTestParty(matchmaking.Request{StringProperties: map[string]string{"role": "other"},
			StringFilters: map[string][]string{"role": {"dps"}}}),
		candidateTestParty(matchmaking.Request{}),
		candidateTestParty(matchmaking.Request{StringProperties: map[string]string{"role": "tank"}}),
	}
	index = newMatchCandidateIndex(t.Context(), parties)
	if got, _ := index.candidates(0, nil); !slices.Equal(got, []int{1, 2, 5}) {
		t.Fatalf("string OR posting changed FIFO order or included a missing value: %v", got)
	}
	if got, _ := index.candidates(3, nil); len(got) != 0 {
		t.Fatalf("missing string value did not avoid scanning the bucket: %v", got)
	}
}

func TestCandidateIndexCountsOlderPositionsExaminedInNumericPosting(t *testing.T) {
	maxRating := 1.0
	parties := []searchParty{
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 1}}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 1}}),
		candidateTestParty(matchmaking.Request{NumericFilters: map[string]matchmaking.NumericRange{"rating": {Max: &maxRating}}}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 2}}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 3}}),
		candidateTestParty(matchmaking.Request{NumericProperties: matchmaking.NumericProperties{"rating": 4}}),
	}
	index := newMatchCandidateIndex(t.Context(), parties)
	if got, work := index.candidates(2, nil); len(got) != 0 || work != 2 {
		t.Fatalf("found shortlist %v and counted %d positions examined, want an empty shortlist with work 2", got, work)
	}
}

func TestCandidateIndexPreservesMutuallyCompatiblePairs(t *testing.T) {
	rng := rand.New(rand.NewSource(200))
	const count = 160
	parties := make([]searchParty, count)
	for i := range parties {
		request := matchmaking.Request{Region: strconv.Itoa(rng.Intn(3)), Labels: map[string]string{"tier": strconv.Itoa(rng.Intn(3))}}
		if rng.Intn(3) != 0 {
			request.NumericProperties = matchmaking.NumericProperties{"rating": float64(rng.Intn(8))}
		}
		if rng.Intn(3) != 0 {
			value := float64(rng.Intn(8))
			if rng.Intn(2) == 0 {
				request.NumericFilters = map[string]matchmaking.NumericRange{"rating": {Min: &value}}
			} else {
				request.NumericFilters = map[string]matchmaking.NumericRange{"rating": {Max: &value}}
			}
		}
		if rng.Intn(3) != 0 {
			request.StringProperties = map[string]string{"role": strconv.Itoa(rng.Intn(4))}
		}
		if rng.Intn(3) != 0 {
			values := []string{strconv.Itoa(rng.Intn(4)), strconv.Itoa(rng.Intn(4))}
			slices.Sort(values)
			request.StringFilters = map[string][]string{"role": slices.Compact(values)}
		}
		parties[i] = candidateTestParty(request)
	}
	index := newMatchCandidateIndex(t.Context(), parties)
	var dst []int
	for i, a := range parties {
		request := a.Data.Request
		dst, _ = index.candidates(i, dst[:0])
		var want, got []int
		for j := i + 1; j < len(parties); j++ {
			other := parties[j].Data.Request
			if request.Region == other.Region && maps.Equal(request.Labels, other.Labels) && a.compatible(&parties[j]) {
				want = append(want, j)
			}
		}
		for _, j := range dst {
			if j <= i {
				t.Fatalf("candidate %d precedes or is equal to anchor %d", j, i)
			}
			other := parties[j].Data.Request
			if request.Region != other.Region || !maps.Equal(request.Labels, other.Labels) {
				t.Fatalf("candidate %d escaped region/labels for anchor %d", j, i)
			}
			if a.compatible(&parties[j]) {
				got = append(got, j)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("anchor %d misses or reorders compatible pairs: found %v, want %v", i, got, want)
		}
	}
}

func TestCandidateIndexBreaksPostingTiesDeterministically(t *testing.T) {
	value := 1.0
	for _, tickets := range [][]matchmaking.Request{{
		{NumericFilters: map[string]matchmaking.NumericRange{"alpha": {Min: &value}, "beta": {Min: &value}}},
		{NumericProperties: matchmaking.NumericProperties{"alpha": 1}},
		{NumericProperties: matchmaking.NumericProperties{"beta": 1}},
	}, {
		{StringFilters: map[string][]string{"alpha": {"yes"}, "beta": {"yes"}}},
		{StringProperties: map[string]string{"alpha": "yes"}},
		{StringProperties: map[string]string{"beta": "yes"}},
	}} {
		parties := make([]searchParty, len(tickets))
		for i, request := range tickets {
			parties[i] = candidateTestParty(request)
		}
		for range 2 {
			index := newMatchCandidateIndex(t.Context(), parties)
			if got, _ := index.candidates(0, nil); !slices.Equal(got, []int{1}) {
				t.Fatalf("tied posting depends on map order: %v", got)
			}
			slices.Reverse(parties[0].filters)
			slices.Reverse(parties[0].stringFilters)
		}
	}
}

func TestCandidateIndexSkipsUnrelatedBucketsAndCancels(t *testing.T) {
	parties := make([]searchParty, 1024)
	for i := range parties {
		label := strconv.Itoa(i)
		if i == 0 || i == 1000 {
			label = "match"
		}
		parties[i] = candidateTestParty(matchmaking.Request{Region: "east", Labels: map[string]string{"group": label}})
	}
	ctx, cancel := context.WithCancel(t.Context())
	index := newMatchCandidateIndex(ctx, parties)
	if got, _ := index.candidates(0, nil); !slices.Equal(got, []int{1000}) {
		t.Fatalf("unrelated labels reached the shortlist: %v", got)
	}
	cancel()
	if got, _ := index.candidates(0, nil); len(got) != 0 {
		t.Fatalf("query continued after cancellation: %v", got)
	}
	if got := newMatchCandidateIndex(ctx, parties); got != nil {
		t.Fatal("index building proceeded after cancellation")
	}
}
