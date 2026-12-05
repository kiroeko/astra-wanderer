package stamina

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const staminaDayMillis = int64(24 * time.Hour / time.Millisecond)

var ErrInsufficient = &httpapi.HTTPError{Status: http.StatusConflict, Code: "stamina_insufficient",
	Message: "the account does not have enough stamina to claim this reward"}
var errItemMissing = &httpapi.HTTPError{Status: http.StatusConflict, Code: "stamina_item_missing",
	Message: "the account does not have the selected restoration item"}

type Rate struct {
	NaturalCap    int64 `json:"natural_cap"`
	DailyRecovery int64 `json:"daily_recovery"`
}

type Phase struct {
	Rate
	StartsAt time.Time `json:"starts_at"`
}

type Rules struct {
	Rate
	Phases      []Phase          `json:"phases,omitempty"`
	Consumables map[string]int64 `json:"consumables,omitempty"`
}

func DefaultRules() Rules {
	return Rules{Rate: Rate{NaturalCap: 300, DailyRecovery: 400},
		Consumables: map[string]int64{"stamina-tonic": 60}}
}

func (rate Rate) valid() bool {
	return rate.NaturalCap > 0 && rate.NaturalCap <= math.MaxInt64/staminaDayMillis &&
		rate.DailyRecovery > 0 && rate.DailyRecovery <= staminaDayMillis && rate.DailyRecovery%10 == 0
}

func (rules Rules) Clone() Rules {
	rules.Phases = slices.Clone(rules.Phases)
	rules.Consumables = maps.Clone(rules.Consumables)
	return rules
}

func Resolve(config *Rules) (Rules, error) {
	rules := DefaultRules()
	if config != nil {
		rules = config.Clone()
	}
	if !rules.Rate.valid() {
		return Rules{}, fmt.Errorf("invalid natural cap or daily recovery")
	}
	var previous time.Time
	for index, phase := range rules.Phases {
		phase.StartsAt = phase.StartsAt.UTC().Truncate(time.Millisecond)
		if !phase.StartsAt.After(previous) || !phase.Rate.valid() {
			return Rules{}, fmt.Errorf("invalid stamina phase %d", index+1)
		}
		rules.Phases[index] = phase
		previous = phase.StartsAt
	}
	for item, amount := range rules.Consumables {
		if !keys.Valid(item, 64) || amount <= 0 {
			return Rules{}, fmt.Errorf("invalid stamina consumable %q", item)
		}
	}
	return rules, nil
}

func (rules Rules) rateAt(at time.Time) Rate {
	rate := rules.Rate
	for _, phase := range rules.Phases {
		if phase.StartsAt.After(at) {
			break
		}
		rate = phase.Rate
	}
	return rate
}

type Snapshot struct {
	Balance   int64     `json:"balance"`
	Progress  int64     `json:"progress"`
	SettledAt time.Time `json:"settled_at"`
}

func (balance Snapshot) Valid() bool {
	return balance.Balance >= 0 && balance.Progress >= 0 && balance.Progress < staminaDayMillis && !balance.SettledAt.IsZero()
}

func (balance *Snapshot) advance(at time.Time, rate Rate) {
	elapsed := at.UnixMilli() - balance.SettledAt.UnixMilli()
	balance.SettledAt = at
	if balance.Balance >= rate.NaturalCap {
		balance.Progress = 0
		return
	}
	required := (rate.NaturalCap-balance.Balance)*staminaDayMillis - balance.Progress
	if elapsed > (required-1)/rate.DailyRecovery {
		balance.Balance, balance.Progress = rate.NaturalCap, 0
		return
	}
	progress := balance.Progress + elapsed*rate.DailyRecovery
	balance.Balance += progress / staminaDayMillis
	balance.Progress = progress % staminaDayMillis
}

func (rules Rules) settle(balance Snapshot, at time.Time) Snapshot {
	at = at.UTC().Truncate(time.Millisecond)
	if at.Before(balance.SettledAt) {
		return balance
	}
	rate := rules.rateAt(balance.SettledAt)
	for _, phase := range rules.Phases {
		if phase.StartsAt.After(at) {
			break
		}
		if phase.StartsAt.After(balance.SettledAt) {
			balance.advance(phase.StartsAt, rate)
			rate = phase.Rate
		}
	}
	balance.advance(at, rate)
	return balance
}

type View struct {
	Rate
	Balance        int64      `json:"balance"`
	NextRecoveryAt *time.Time `json:"next_recovery_at,omitempty"`
}

func (rules Rules) view(balance Snapshot) View {
	rate := rules.rateAt(balance.SettledAt)
	view := View{Rate: rate, Balance: balance.Balance}
	if balance.Balance >= rate.NaturalCap {
		return view
	}
	for _, phase := range rules.Phases {
		if !phase.StartsAt.After(balance.SettledAt) {
			continue
		}
		next := balance.nextAt(rate)
		if next != nil && !next.After(phase.StartsAt) {
			view.NextRecoveryAt = next
			return view
		}
		balance.advance(phase.StartsAt, rate)
		rate = phase.Rate
	}
	view.NextRecoveryAt = balance.nextAt(rate)
	return view
}

func (balance Snapshot) nextAt(rate Rate) *time.Time {
	if balance.Balance >= rate.NaturalCap {
		return nil
	}
	wait := (staminaDayMillis-1-balance.Progress)/rate.DailyRecovery + 1
	next := balance.SettledAt.Add(time.Duration(wait) * time.Millisecond)
	return &next
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func ReadSnapshot(ctx context.Context, db rowReader, account string) (Snapshot, error) {
	balance, _, err := readStamina(ctx, db, account, false)
	return balance, err
}

func ImportSnapshotTx(ctx context.Context, tx *sql.Tx, account string, balance Snapshot) error {
	if !balance.Valid() {
		return postgres.ErrInvalid
	}
	return writeStamina(ctx, tx, account, balance)
}

func readStamina(ctx context.Context, db rowReader, account string, lock bool) (Snapshot, time.Time, error) {
	statement := `SELECT balance,progress,settled_at,clock_timestamp() FROM player_stamina WHERE account_id=$1`
	if lock {
		statement += " FOR UPDATE"
	}
	var balance Snapshot
	var at time.Time
	err := db.QueryRowContext(ctx, statement, account).Scan(&balance.Balance, &balance.Progress, &balance.SettledAt, &at)
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	}
	return balance, at.UTC(), err
}

func writeStamina(ctx context.Context, tx *sql.Tx, account string, balance Snapshot) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_stamina (account_id,balance,progress,settled_at) VALUES ($1,$2,$3,$4)
		ON CONFLICT (account_id) DO UPDATE SET balance=EXCLUDED.balance,progress=EXCLUDED.progress,settled_at=EXCLUDED.settled_at`,
		account, balance.Balance, balance.Progress, balance.SettledAt)
	return err
}

func (rules Rules) InitializeTx(ctx context.Context, tx *sql.Tx, account string) error {
	var at time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&at); err != nil {
		return err
	}
	return writeStamina(ctx, tx, account, Snapshot{Balance: rules.rateAt(at).NaturalCap,
		SettledAt: at.UTC().Truncate(time.Millisecond)})
}

func (rules Rules) SpendTx(ctx context.Context, tx *sql.Tx, account string, amount int64) error {
	if amount == 0 {
		return nil
	}
	if amount < 0 {
		return postgres.ErrInvalid
	}
	balance, at, err := readStamina(ctx, tx, account, true)
	if err != nil {
		return err
	}
	balance = rules.settle(balance, at)
	if balance.Balance < amount {
		return ErrInsufficient
	}
	balance.Balance -= amount
	return writeStamina(ctx, tx, account, balance)
}

func (rules Rules) RegisterRoutes(protect httpapi.Player, db *sql.DB) {
	const path = "/v1/player-save/stamina"
	protect("GET "+path, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		balance, at, err := readStamina(r.Context(), db, user.ID, false)
		if err != nil {
			return err
		}
		return httpjson.OK(w, rules.view(rules.settle(balance, at)), nil)
	})
	protect("POST "+path+"/restore", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Item string `json:"item"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		result, err := rules.Restore(r.Context(), db, user, r.Header.Get("Idempotency-Key"), input.Item)
		return httpjson.OK(w, result, err)
	})
}

func (rules Rules) Restore(ctx context.Context, db *sql.DB, user identity.Identity, request, item string) (json.RawMessage, error) {
	if !keys.Valid(request, 96) || !keys.Valid(item, 64) {
		return nil, postgres.ErrInvalid
	}
	return postgres.InTx(ctx, db, func(tx *sql.Tx) (json.RawMessage, error) {
		if err := identity.LockAccountForUpdate(ctx, tx, user.ID); err != nil {
			return nil, err
		}
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return nil, err
		}
		var same bool
		var response json.RawMessage
		err := tx.QueryRowContext(ctx, `SELECT item_key=$3,response FROM player_stamina_restorations
			WHERE account_id=$1 AND request_id=$2`, user.ID, request, item).Scan(&same, &response)
		if !postgres.IsMissing(err) {
			if err == nil && !same {
				return nil, postgres.ErrConflict
			}
			return response, err
		}
		amount := rules.Consumables[item]
		if amount == 0 {
			return nil, postgres.ErrInvalid
		}
		writer, err := backpack.LockTx(ctx, tx, user.ID)
		if err != nil {
			return nil, err
		}
		balance, at, err := readStamina(ctx, tx, user.ID, true)
		if err != nil {
			return nil, err
		}
		balance = rules.settle(balance, at)
		if balance.Balance > math.MaxInt64-amount {
			return nil, assets.ErrBalanceLimit
		}
		spent, err := writer.Spend(ctx, assets.GoldCurrency, "stamina-restore", request, nil, assets.ItemStack{Key: item, Quantity: 1})
		if err != nil {
			return nil, err
		}
		if !spent {
			return nil, errItemMissing
		}
		balance.Balance += amount
		balance = rules.settle(balance, at)
		if err := writeStamina(ctx, tx, user.ID, balance); err != nil {
			return nil, err
		}
		response, err = json.Marshal(rules.view(balance))
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO player_stamina_restorations (account_id,request_id,item_key,response) VALUES ($1,$2,$3,$4)`,
			user.ID, request, item, string(response))
		return response, err
	})
}
