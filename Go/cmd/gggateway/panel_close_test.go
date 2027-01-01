package main

import "testing"

func TestTrayQuitRequiresDraftConfirmation(t *testing.T) {
	var check panelCloseCheck
	stops, closes := 0, 0
	stop := func() { stops++ }
	closeWindow := func() { closes++ }
	id, send := check.begin(stop)
	if !send || !check.waiting(id) {
		t.Fatal("missing query")
	}
	check.resolve(id, true, func(quitting bool) bool {
		if !quitting {
			t.Fatal("wrong confirmation")
		}
		// A reply already in flight must not override a timeout prompt.
		check.resolve(id, false, nil, closeWindow)
		return false
	}, closeWindow)
	if check.waiting(id) || stops+closes != 0 {
		t.Fatal("cancelled quit dropped the window")
	}
	next, _ := check.begin(stop)
	check.resolve(id, false, nil, closeWindow)
	if next == id || !check.waiting(next) {
		t.Fatal("accepted old reply")
	}
	check.resolve(next, true, func(quitting bool) bool { return quitting }, closeWindow)
	if stops != 1 || closes != 0 {
		t.Fatal("quit did not stop the app exactly once")
	}
}

func TestPanelCloseAndShutdownRemainDistinct(t *testing.T) {
	var check panelCloseCheck
	stops, closes := 0, 0
	stop := func() { stops++ }
	closeWindow := func() { closes++ }
	id, _ := check.begin(nil)
	check.resolve(id, false, nil, closeWindow)
	if stops != 0 || closes != 1 {
		t.Fatal("title bar close stopped the app")
	}
	id, _ = check.begin(nil)
	if _, again := check.begin(stop); again {
		t.Fatal("duplicate draft query")
	}
	check.resolve(id, false, nil, closeWindow)
	if stops != 1 || closes != 1 {
		t.Fatal("tray quit did not use existing check")
	}
	id, _ = check.begin(stop)
	check.resolve(id, true, func(bool) bool { check.reset(); return true }, closeWindow)
	if stops != 1 || closes != 1 {
		t.Fatal("forced shutdown repeated action")
	}
}
