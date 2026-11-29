package backend

import (
	"cmp"
	"context"
	"encoding/binary"
	"maps"
	"slices"
	"sort"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

type matchCandidateIndex struct {
	ctx     context.Context
	parties []searchParty
	buckets []*matchCandidateBucket
}

type matchCandidateBucket struct {
	positions []int
	numbers   map[string][]matchNumericPosting
	strings   map[string]map[string][]int
}

type matchNumericPosting struct {
	value    float64
	position int
}

type matchBucketKey struct{ region, labels string }

func candidateBucketKey(request matchmaking.Request) matchBucketKey {
	if len(request.Labels) == 0 {
		return matchBucketKey{region: request.Region}
	}
	var encoded []byte
	for _, key := range slices.Sorted(maps.Keys(request.Labels)) {
		value := request.Labels[key]
		encoded = binary.AppendUvarint(encoded, uint64(len(key)))
		encoded = append(encoded, key...)
		encoded = binary.AppendUvarint(encoded, uint64(len(value)))
		encoded = append(encoded, value...)
	}
	return matchBucketKey{request.Region, string(encoded)}
}

// A sweep indexes the queue snapshot in dequeue order. Build typed postings
// only for properties that a ticket actually filters in its own bucket.
func newMatchCandidateIndex(ctx context.Context, parties []searchParty) *matchCandidateIndex {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil
	}
	index := &matchCandidateIndex{ctx: ctx, parties: parties, buckets: make([]*matchCandidateBucket, len(parties))}
	buckets := make(map[matchBucketKey]*matchCandidateBucket)
	for i := range parties {
		if ctx.Err() != nil {
			return nil
		}
		party := &parties[i]
		key := candidateBucketKey(party.Data.Request)
		bucket := buckets[key]
		if bucket == nil {
			bucket = &matchCandidateBucket{}
			buckets[key] = bucket
		}
		bucket.positions = append(bucket.positions, i)
		index.buckets[i] = bucket
		if len(party.filters) != 0 && bucket.numbers == nil {
			bucket.numbers = make(map[string][]matchNumericPosting)
		}
		for _, filter := range party.filters {
			bucket.numbers[filter.key] = nil
		}
		if len(party.stringFilters) != 0 && bucket.strings == nil {
			bucket.strings = make(map[string]map[string][]int)
		}
		for _, filter := range party.stringFilters {
			bucket.strings[filter.key] = nil
		}
	}
	for _, bucket := range buckets {
		if len(bucket.positions) < 2 || len(bucket.numbers)+len(bucket.strings) == 0 {
			continue
		}
		for _, i := range bucket.positions {
			if ctx.Err() != nil {
				return nil
			}
			request := parties[i].Data.Request
			for name, value := range request.NumericProperties {
				if posting, wanted := bucket.numbers[name]; wanted {
					bucket.numbers[name] = append(posting, matchNumericPosting{value, i})
				}
			}
			for name, value := range request.StringProperties {
				if posting, wanted := bucket.strings[name]; wanted {
					if posting == nil {
						posting = make(map[string][]int)
						bucket.strings[name] = posting
					}
					posting[value] = append(posting[value], i)
				}
			}
		}
		for _, posting := range bucket.numbers {
			if ctx.Err() != nil {
				return nil
			}
			slices.SortFunc(posting, func(a, b matchNumericPosting) int { return cmp.Compare(a.value, b.value) })
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return index
}

// candidates appends the FIFO suffix of one necessary posting and returns
// the number of positions inspected to materialize it. The selector still
// checks the complete hard restrictions in both directions.
func (index *matchCandidateIndex) candidates(first int, dst []int) ([]int, int) {
	if index.ctx.Err() != nil {
		return dst, 0
	}
	anchor := &index.parties[first]
	bucket := index.buckets[first]
	positions := candidateSuffix(bucket.positions, first)
	count := len(positions)
	if count == 0 {
		return dst, 0
	}
	var numeric []matchNumericPosting
	var numericKey string
	for _, filter := range anchor.filters {
		matches := numericCandidates(bucket.numbers[filter.key], filter.NumericRange)
		if len(matches) == 0 {
			return dst, 0
		}
		if len(matches) < count || len(matches) == count && numeric != nil && filter.key < numericKey {
			count, numeric, numericKey = len(matches), matches, filter.key
		}
	}
	var exact *stringMatchFilter
	for i := range anchor.stringFilters {
		filter := &anchor.stringFilters[i]
		size := 0
		for _, value := range filter.values {
			size += len(candidateSuffix(bucket.strings[filter.key][value], first))
		}
		if size == 0 {
			return dst, 0
		}
		if size < count || size == count && exact != nil && filter.key < exact.key {
			count, exact = size, filter
		}
	}
	start := len(dst)
	work := 0
	switch {
	case exact != nil:
		for _, value := range exact.values {
			dst = append(dst, candidateSuffix(bucket.strings[exact.key][value], first)...)
		}
		work = len(dst) - start
	case numeric != nil:
		work = len(numeric) // The ordered value range can include older tickets.
		for _, entry := range numeric {
			if entry.position > first {
				dst = append(dst, entry.position)
			}
		}
	default:
		return append(dst, positions...), len(positions)
	}
	suffix := dst[start:]
	slices.Sort(suffix)
	return dst[:start+len(slices.Compact(suffix))], work
}

func candidateSuffix(positions []int, first int) []int {
	start, _ := slices.BinarySearch(positions, first+1)
	return positions[start:]
}

func numericCandidates(posting []matchNumericPosting, bounds matchmaking.NumericRange) []matchNumericPosting {
	if bounds.Min != nil {
		start, _ := slices.BinarySearchFunc(posting, *bounds.Min, func(entry matchNumericPosting, bound float64) int {
			return cmp.Compare(entry.value, bound)
		})
		posting = posting[start:]
	}
	if bounds.Max != nil {
		end := sort.Search(len(posting), func(i int) bool { return posting[i].value > *bounds.Max })
		posting = posting[:end]
	}
	return posting
}
