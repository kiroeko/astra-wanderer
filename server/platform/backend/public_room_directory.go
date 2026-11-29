package backend

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"sync/atomic"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	publicPageTTL       = 2 * time.Second
	publicPageMaxBytes  = 256 << 10
	publicPageKeyPrefix = "astra:public-rooms:v1:"
)

type publicRoomCacheMetrics struct {
	hits, misses, unavailable, writes, writeErrors atomic.Uint64
}

func (m *publicRoomCacheMetrics) write(w io.Writer) {
	fmt.Fprintln(w, "# TYPE astra_public_room_directory_cache_reads_total counter")
	fmt.Fprintf(w, "astra_public_room_directory_cache_reads_total{result=\"hit\"} %d\n"+
		"astra_public_room_directory_cache_reads_total{result=\"miss\"} %d\n"+
		"astra_public_room_directory_cache_reads_total{result=\"unavailable\"} %d\n", m.hits.Load(), m.misses.Load(), m.unavailable.Load())
	fmt.Fprintln(w, "# TYPE astra_public_room_directory_cache_writes_total counter")
	fmt.Fprintf(w, "astra_public_room_directory_cache_writes_total{result=\"stored\"} %d\n"+
		"astra_public_room_directory_cache_writes_total{result=\"unavailable\"} %d\n", m.writes.Load(), m.writeErrors.Load())
}

// readPublicRoomDirectory returns whether it queried the PostgreSQL room
// projection. A revision read is shared by a lobby refresh and is not a search.
func (r *Rooms) readPublicRoomDirectory(ctx context.Context, query roomdirectory.SearchQuery, revision *roomLobbyRevision) ([]roomdirectory.RoomView, bool, error) {
	d := r.directory
	query.PublicOnly = true
	if d == nil {
		rooms, err := r.search(ctx, "", query)
		return rooms, false, err
	}
	if d.placement.PublicDirectoryCache == nil || query.Offset != 0 {
		rooms, err := d.projection().Search(ctx, "", query)
		return rooms, true, err
	}
	if revision == nil {
		topic := roomLobbyTopic(query.Mode)
		versions := map[string]uint64{topic: 0, roomdirectory.Topic: 0}
		if err := d.store.liveVersions(ctx, versions); err != nil {
			return nil, false, err
		}
		revision = &roomLobbyRevision{scope: versions[topic], hosts: versions[roomdirectory.Topic]}
	}
	return d.cachedPublicRoomPage(ctx, query, *revision)
}

func (d *roomDirectory) cachedPublicRoomPage(ctx context.Context, query roomdirectory.SearchQuery, revision roomLobbyRevision) ([]roomdirectory.RoomView, bool, error) {
	cache := d.placement.PublicDirectoryCache
	key := d.publicRoomPageKey(query, revision)
	data, cacheErr := cache.Get(ctx, key)
	if cacheErr != nil {
		d.publicCacheMetrics.unavailable.Add(1)
	} else if rooms, valid := d.decodePublicRoomPage(key, data, query.Limit); valid {
		d.publicCacheMetrics.hits.Add(1)
		return rooms, false, nil
	} else {
		d.publicCacheMetrics.misses.Add(1)
	}
	rooms, expires, err := d.projection().PublicPage(ctx, query)
	if err == nil && cacheErr == nil && len(rooms) != 0 {
		// Use the local monotonic duration from the PostgreSQL read and leave
		// a margin for both Redis requests before any listed host can expire.
		ttl := min(publicPageTTL, time.Until(expires)-2*roomdirectory.PublicPageCacheDeadline)
		if ttl >= time.Millisecond {
			if data := d.encodePublicRoomPage(key, rooms, time.Now().Add(ttl)); data != nil {
				if err := cache.Put(ctx, key, data, ttl); err == nil {
					d.publicCacheMetrics.writes.Add(1)
				} else {
					d.publicCacheMetrics.writeErrors.Add(1)
				}
			}
		}
	}
	return rooms, true, err
}

func (d *roomDirectory) publicRoomPageKey(query roomdirectory.SearchQuery, revision roomLobbyRevision) string {
	mac := hmac.New(sha256.New, d.key[:])
	_, _ = io.WriteString(mac, publicPageKeyPrefix+d.publicCacheScope+"\x00")
	_, _ = io.WriteString(mac, strconv.FormatUint(revision.scope, 10)+":"+strconv.FormatUint(revision.hosts, 10)+"\x00"+lobbyQueryKey(query))
	return publicPageKeyPrefix + hex.EncodeToString(mac.Sum(nil))
}

func (d *roomDirectory) publicRoomPageMAC(key string, payload []byte) []byte {
	mac := hmac.New(sha256.New, d.key[:])
	_, _ = io.WriteString(mac, "public-room-page\x00"+key+"\x00")
	_, _ = mac.Write(payload)
	return mac.Sum(nil)
}

type cachedPublicRoomPage struct {
	ExpiresAt time.Time                `json:"expires_at"`
	Rooms     []roomdirectory.RoomView `json:"rooms"`
}

func (d *roomDirectory) encodePublicRoomPage(key string, rooms []roomdirectory.RoomView, expires time.Time) []byte {
	payload, err := json.Marshal(cachedPublicRoomPage{ExpiresAt: expires, Rooms: rooms})
	if err != nil || len(payload) > publicPageMaxBytes-sha256.Size {
		return nil
	}
	return append(d.publicRoomPageMAC(key, payload), payload...)
}

func (d *roomDirectory) decodePublicRoomPage(key string, data []byte, limit int) ([]roomdirectory.RoomView, bool) {
	if len(data) <= sha256.Size || len(data) > publicPageMaxBytes {
		return nil, false
	}
	payload := data[sha256.Size:]
	if !hmac.Equal(d.publicRoomPageMAC(key, payload), data[:sha256.Size]) {
		return nil, false
	}
	var page cachedPublicRoomPage
	if err := json.Unmarshal(payload, &page); err != nil || !time.Now().Before(page.ExpiresAt) || len(page.Rooms) == 0 || len(page.Rooms) > limit {
		return nil, false
	}
	for _, room := range page.Rooms {
		if room.ID == "" || room.Unlisted || room.Personal || room.ParentRoom != "" {
			return nil, false
		}
	}
	return page.Rooms, true
}
