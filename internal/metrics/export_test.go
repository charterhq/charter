package metrics

import "time"

// Age makes the last reading of the installation too old to be told.
func Age(m *Metrics) { m.seen.Load().at = time.Now().Add(-stale - time.Second) }
