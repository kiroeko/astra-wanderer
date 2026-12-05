package combat

type WorldBossEntry uint8

const (
	KeepWorldBosses WorldBossEntry = iota
	ResetWorldBossesOnEntry
	ResetWorldBossesWithoutWitness
)

const WorldBossResetEvent uint32 = 67
