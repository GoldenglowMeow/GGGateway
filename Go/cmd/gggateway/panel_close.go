package main

// Window close and tray quit use the same draft check on the UI thread.
// A native confirmation dialog runs a nested message loop: invalidate
// duplicate replies and tolerate a simultaneous forced system shutdown.
type panelCloseCheck struct {
	id                  uintptr
	pending, confirming bool
	quit                func()
}

func (c *panelCloseCheck) begin(quit func()) (uintptr, bool) {
	if c.pending {
		if !c.confirming && quit != nil {
			c.quit = quit
		}
		return c.id, false
	}
	c.id++
	if c.id < 5 {
		c.id = 5
	}
	c.pending, c.quit = true, quit
	return c.id, true
}

func (c *panelCloseCheck) waiting(id uintptr) bool {
	return c.pending && !c.confirming && c.id == id
}

func (c *panelCloseCheck) reset() {
	c.pending, c.confirming, c.quit = false, false, nil
}

func (c *panelCloseCheck) resolve(id uintptr, dirty bool, confirm func(bool) bool, closeWindow func()) {
	if !c.waiting(id) {
		return
	}
	c.confirming = true
	action := c.quit
	accepted := !dirty || confirm(action != nil)
	if !c.pending || c.id != id {
		return
	}
	c.reset()
	if !accepted {
		return
	}
	if action != nil {
		action()
	} else {
		closeWindow()
	}
}
