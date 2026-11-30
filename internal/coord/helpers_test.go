package coord

import (
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// stopUsing is StopUsing returning the machine as it now is.
func stopUsing(c *Coordinator, name string, on bool) (model.Machine, error) {
	res, err := c.StopUsing(name, on)
	return res.Machine, err
}

// explainWaitReason is the full wait reason waitWordsFor gives.
func explainWaitReason(j model.Job, machines []model.MachineStatus, used map[string]sched.Usage, waking string, history map[string]model.HistoryStats, draining bool, now time.Time) string {
	return waitWordsFor(j, machines, used, waking, history, draining, now).why
}

// waitReason is the wait reason and the room it names.
func waitReason(j model.Job, machines []model.MachineStatus, used map[string]sched.Usage, waking string, history map[string]model.HistoryStats, draining bool, now time.Time) (why, room string) {
	w := waitWordsFor(j, machines, used, waking, history, draining, now)
	return w.why, w.room
}

// explainRefusal is a machine's refusal as the wait reason words it.
func explainRefusal(m model.Machine, u sched.Usage, j model.Job, n model.Needs, now time.Time) string {
	return sched.Refuse(m, u, j, n, now).String()
}
