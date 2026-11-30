package coord

import "takt.now/takt/internal/model"

// stopUsing is StopUsing returning the machine as it now is.
func stopUsing(c *Coordinator, name string, on bool) (model.Machine, error) {
	res, err := c.StopUsing(name, on)
	return res.Machine, err
}
