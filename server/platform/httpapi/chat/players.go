// Package chat mounts persistent chat independently of room and joined delivery.
package chat

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type ChatTargetHookInput struct {
	Scope     string `json:"scope"`
	Channel   string `json:"channel"`
	MessageID uint64 `json:"message_id,omitempty"`
}

type ChatMessageHookInput struct {
	ChatTargetHookInput
	Body string `json:"body"`
}

type ChatHistoryHookInput struct {
	ChatTargetHookInput
	Before, After string
	Limit         int
}

type PlayerOperations struct {
	History httpapi.GameOperation[ChatHistoryHookInput, domain.Page]
	Send    httpapi.GameOperation[ChatMessageHookInput, domain.Message]
	Edit    httpapi.GameOperation[ChatMessageHookInput, domain.Message]
	Remove  httpapi.GameChange[ChatTargetHookInput]
}

type ChannelAccess struct {
	Party       func(context.Context, string, string) error
	Guild       func(context.Context, string, string) error
	Room        func(*http.Request, identity.Identity, string) error
	ForwardRoom func(http.ResponseWriter, *http.Request, string) (bool, error)
}

// Resolve applies the installed membership policy. World and direct channels
// derive their access from the authenticated account and chat repository.
func (policy ChannelAccess) Resolve(r *http.Request, actor identity.Identity) (domain.Channel, error) {
	channel, err := domain.PlayerChannel(r.PathValue("scope"), r.PathValue("channel"), actor.ID)
	if err != nil {
		return domain.Channel{}, err
	}
	switch channel.Scope {
	case "party":
		if policy.Party == nil {
			return domain.Channel{}, domain.ErrNotFound
		}
		err = policy.Party(r.Context(), actor.ID, channel.Key)
	case "guild":
		if policy.Guild == nil {
			return domain.Channel{}, domain.ErrNotFound
		}
		err = policy.Guild(r.Context(), actor.ID, channel.Key)
	case "room":
		if policy.Room == nil {
			return domain.Channel{}, domain.ErrNotFound
		}
		err = policy.Room(r, actor, channel.Key)
	}
	return channel, err
}

type endpoints struct {
	store  *domain.Repository
	access ChannelAccess
	ops    PlayerOperations
}

func RegisterPlayer(player httpapi.Player, store *domain.Repository, access ChannelAccess, operations PlayerOperations) error {
	if player == nil || store == nil || access.ForwardRoom != nil && access.Room == nil {
		return errors.New("chat requires player authentication and its repository, and room forwarding requires room authorization")
	}
	endpoint := endpoints{store: store, access: access, ops: operations}
	endpoint.registerPlayer(player)
	return nil
}

func (a endpoints) registerPlayer(player httpapi.Player) {
	player("GET /v1/chat/{scope}/{channel}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		if r.PathValue("scope") == "room" && a.access.ForwardRoom != nil {
			if forwarded, err := a.access.ForwardRoom(w, r, r.PathValue("channel")); forwarded || err != nil {
				return err
			}
		}
		channel, err := a.access.Resolve(r, user)
		if err != nil {
			return err
		}
		query := r.URL.Query()
		limit := domain.DefaultPageSize
		if text := query.Get("limit"); text != "" {
			limit, err = strconv.Atoi(text)
			if err != nil {
				return domain.ErrInvalid
			}
		}
		target := ChatTargetHookInput{Scope: channel.Scope, Channel: r.PathValue("channel")}
		input := ChatHistoryHookInput{ChatTargetHookInput: target, Before: query.Get("before"), After: query.Get("after"), Limit: limit}
		page, err := a.ops.History.Invoke(r.Context(), user, input, func(ctx context.Context, projected ChatHistoryHookInput) (domain.Page, error) {
			if projected.ChatTargetHookInput != target {
				return domain.Page{}, domain.ErrInvalid
			}
			return a.store.History(ctx, user.ID, channel, projected.Before, projected.After, projected.Limit)
		})
		return httpjson.OK(w, page, err)
	})
	player("POST /v1/chat/{scope}/{channel}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		if r.PathValue("scope") == "room" && a.access.ForwardRoom != nil {
			if forwarded, err := a.access.ForwardRoom(w, r, r.PathValue("channel")); forwarded || err != nil {
				return err
			}
		}
		channel, err := a.access.Resolve(r, user)
		if err != nil {
			return err
		}
		var message struct {
			Body string `json:"body"`
		}
		if err := httpjson.Read(w, r, &message); err != nil {
			return err
		}
		target := ChatTargetHookInput{Scope: channel.Scope, Channel: r.PathValue("channel")}
		posted, err := a.ops.Send.Invoke(r.Context(), user, ChatMessageHookInput{target, message.Body},
			func(ctx context.Context, projected ChatMessageHookInput) (domain.Message, error) {
				if projected.ChatTargetHookInput != target {
					return domain.Message{}, domain.ErrInvalid
				}
				return a.store.Send(ctx, user.ID, channel, r.Header.Get("Idempotency-Key"), projected.Body)
			})
		return httpjson.OK(w, posted, err)
	})
	player("PATCH /v1/chat/{scope}/{channel}/{message}", a.changeChat(true))
	player("DELETE /v1/chat/{scope}/{channel}/{message}", a.changeChat(false))
}

func (a endpoints) changeChat(edit bool) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		if r.PathValue("scope") == "room" && a.access.ForwardRoom != nil {
			if forwarded, err := a.access.ForwardRoom(w, r, r.PathValue("channel")); forwarded || err != nil {
				return err
			}
		}
		channel, err := a.access.Resolve(r, user)
		if err != nil {
			return err
		}
		id, err := strconv.ParseUint(r.PathValue("message"), 10, 64)
		if err != nil || id == 0 {
			return domain.ErrInvalid
		}
		target := ChatTargetHookInput{Scope: channel.Scope, Channel: r.PathValue("channel"), MessageID: id}
		if !edit {
			return httpjson.NoContent(w, a.ops.Remove.Invoke(r.Context(), user, target,
				func(ctx context.Context, projected ChatTargetHookInput) error {
					if projected != target {
						return domain.ErrInvalid
					}
					_, err := a.store.ChangeOwn(ctx, user.ID, channel, id, nil)
					return err
				}))
		}
		var body struct {
			Body string `json:"body"`
		}
		if err := httpjson.Read(w, r, &body); err != nil {
			return err
		}
		message, err := a.ops.Edit.Invoke(r.Context(), user, ChatMessageHookInput{target, body.Body},
			func(ctx context.Context, projected ChatMessageHookInput) (domain.Message, error) {
				if projected.ChatTargetHookInput != target {
					return domain.Message{}, domain.ErrInvalid
				}
				return a.store.ChangeOwn(ctx, user.ID, channel, id, &projected.Body)
			})
		return httpjson.OK(w, message, err)
	}
}
