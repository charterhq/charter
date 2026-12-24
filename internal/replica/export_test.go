package replica

import "time"

func Beaten(c *Core, at time.Time)       { c.beaten(at) }
func Steady(c *Core, now time.Time) bool { return c.steady(now) }
