package manifest

import (
	"fmt"
	"time"
)

// Record moves a workspace to phase `to`, enforcing the phase graph.
// For failed/blocked it sets LastGoodPhase (keeping an existing one when the
// workspace was already failed/blocked) and requires a reason.
// It returns an error, and changes nothing, if the transition is not allowed.
func (w *Workspace) Record(to Phase, reason string, now time.Time) error {
	if err := CheckTransition(w.Strategy, w.Status, to); err != nil {
		return err
	}
	st := w.Status
	if to.IsTerminalError() {
		if reason == "" {
			return fmt.Errorf("a reason is required to record %s", to)
		}
		if !st.Phase.IsTerminalError() {
			st.LastGoodPhase = st.Phase
		}
		st.Reason = reason
	} else {
		st.LastGoodPhase = ""
		st.Reason = ""
	}
	st.Phase = to
	st.UpdatedAt = now.UTC().Format(time.RFC3339)
	w.Status = st
	return nil
}
