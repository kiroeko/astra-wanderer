package backend

import (
	"context"
	"encoding/json"
	"net/http"
)

const (
	runtimePrefix      = "/runtime/"
	matchQueueLimit    = "matchmaking.queue_limit"
	matchTicketSeconds = "matchmaking.ticket_seconds"
	maxMatchQueueLimit = 4096
)

// The resource describes exactly where and when a saved value takes effect.
type runtimeSetting struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Scope    string `json:"scope"`
	Effect   string `json:"effect"`
	Unit     string `json:"unit"`
	Default  int    `json:"default"`
	Minimum  int    `json:"minimum"`
	Maximum  int    `json:"maximum"`
	Value    int    `json:"value"`
	Revision string `json:"revision,omitempty"`
}

var runtimeCatalog = map[string]runtimeSetting{
	matchQueueLimit:    {Key: matchQueueLimit, Label: "每种玩法的匹配排队组数上限", Scope: "集群内每种玩法", Effect: "新匹配申请入队时生效，设为 0 暂停新申请。", Unit: "组", Default: 1024, Minimum: 0, Maximum: maxMatchQueueLimit},
	matchTicketSeconds: {Key: matchTicketSeconds, Label: "新匹配票据有效期", Scope: "集群", Effect: "新建匹配票据时生效，已入队票据使用签发时的到期时间。", Unit: "秒", Default: 180, Minimum: 10, Maximum: 3600},
}

func (s *Store) runtimeSettings(ctx context.Context) (map[string]runtimeSetting, error) {
	result := make(map[string]runtimeSetting, len(runtimeCatalog))
	for key, setting := range runtimeCatalog {
		var payload []byte
		err := s.db.QueryRowContext(ctx, `SELECT id::text, value_data FROM config_releases
            WHERE config_key = $1 ORDER BY effective_at DESC, id DESC LIMIT 1`, runtimePrefix+key).Scan(&setting.Revision, &payload)
		switch {
		case IsMissing(err):
			setting.Value = setting.Default
		case err != nil:
			return nil, err
		default:
			var stored struct {
				Value *int `json:"value"`
			}
			if err := json.Unmarshal(payload, &stored); err != nil || stored.Value == nil ||
				*stored.Value < setting.Minimum || *stored.Value > setting.Maximum {
				return nil, ErrInvalid
			}
			setting.Value = *stored.Value
		}
		result[key] = setting
	}
	return result, nil
}

func (s *Store) setRuntimeSetting(ctx context.Context, user Identity, request, key string, value int) (runtimeSetting, error) {
	setting, ok := runtimeCatalog[key]
	if !ok {
		return runtimeSetting{}, ErrNotFound
	}
	if value < setting.Minimum || value > setting.Maximum {
		return runtimeSetting{}, ErrInvalid
	}
	raw, err := json.Marshal(struct {
		Value int `json:"value"`
	}{value})
	if err != nil {
		return runtimeSetting{}, err
	}
	release, err := s.writeConfigRelease(ctx, user, request, configPublish{
		Key: runtimePrefix + key, RolloutPercent: 100, Value: raw,
	}, "set_runtime_setting")
	if err != nil {
		return runtimeSetting{}, err
	}
	setting.Value, setting.Revision = value, release.ID
	return setting, nil
}

func (a *API) registerRuntimeSettings() {
	a.registerModeAdmission()
	a.operator("GET /v1/admin/runtime-settings", "runtime.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		settings, err := a.store.runtimeSettings(r.Context())
		return Respond(w, settings, err)
	})
	a.operator("PUT /v1/admin/runtime-settings/{key}", "runtime.write", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Value *int `json:"value"`
		}
		if err := ReadJSON(w, r, &input); err != nil || input.Value == nil {
			return ErrInvalid
		}
		setting, err := a.store.setRuntimeSetting(r.Context(), user, r.Header.Get("Idempotency-Key"), r.PathValue("key"), *input.Value)
		return Respond(w, setting, err)
	})
}
