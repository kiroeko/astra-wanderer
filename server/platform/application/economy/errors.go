package economy

import (
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func AssetError(err error) error {
	switch err {
	case assets.ErrInvalid, assets.ErrInvalidAnnotation:
		return postgres.ErrInvalid
	case assets.ErrBalanceLimit, assets.ErrReceiptConflict:
		return postgres.ErrConflict
	default:
		return err
	}
}
