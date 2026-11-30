package backend

import (
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

type SaveSlotMetadata = storage.SaveSlotMetadata
type SaveSlot = storage.SaveSlot

func parseSaveSlot(value string) (int, error) {
	slot, err := strconv.Atoi(value)
	if err != nil || !storage.ValidSaveSlotNumber(slot) || strconv.Itoa(slot) != value {
		return 0, ErrInvalid
	}
	return slot, nil
}
