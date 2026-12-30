package localcell

const (
	errUpdatePGControl fixedCause = "localcell: update PostgreSQL control data is invalid or not shut down"
	errUpdatePGSetting fixedCause = "localcell: update max_prepared_transactions is not proven disabled"
)

type updateColdControl struct{ version, catalog, system, state, checkpoint string }

// updateColdProbe uses the checkpoint decoder on a disposable input projection.
type updateColdProbe struct{ cell *Cell }
