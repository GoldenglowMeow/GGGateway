package gateway

import (
	"errors"
	"testing"
)

type testStartup struct {
	enabled             bool
	denyRead, denyWrite bool
	changes             int
}

func (s *testStartup) Enabled() (bool, error) {
	if s.denyRead {
		return false, errors.New("read denied")
	}
	return s.enabled, nil
}
func (s *testStartup) SetEnabled(value bool) (func() error, error) {
	if s.denyWrite {
		return nil, errors.New("write denied")
	}
	previous := s.enabled
	s.enabled = value
	s.changes++
	return func() error { s.enabled = previous; return nil }, nil
}

func TestDesktopStartupPreferences(t *testing.T) {
	g, current := testGateway(t, nil, 0)
	state := func() M { return dashboardRequest(t, g, "state", M{}, 200) }
	original := state()
	if _, present := original["autoStart"]; present {
		t.Fatal("unexpected startup option in server mode")
	}
	patch := M{"version": original["settingsVersion"], "autoStart": false}
	dashboardRequest(t, g, "preferences", patch, 400)
	osSetting := &testStartup{enabled: true}
	g.Startup = osSetting
	if state()["autoStart"] != true {
		t.Fatal("did not preserve previous startup entry")
	}
	dashboardRequest(t, g, "preferences", patch, 200)
	after := state()
	if after["autoStart"] != false || after["settingsVersion"] == original["settingsVersion"] || g.current != current || osSetting.changes != 1 {
		t.Fatal("change failed, did not invalidate drafts, or restarted the service")
	}
	patch["autoStart"] = true
	dashboardRequest(t, g, "preferences", patch, 400)
	if osSetting.enabled || osSetting.changes != 1 {
		t.Fatal("accepted stale edit")
	}
	patch["version"] = after["settingsVersion"]
	patch["options"] = M{"port": 0}
	dashboardRequest(t, g, "preferences", patch, 400)
	if osSetting.changes != 1 {
		t.Fatal("applied startup before validating other preferences")
	}
	patch["options"] = M{"retries": 3}
	osSetting.denyWrite = true
	dashboardRequest(t, g, "preferences", patch, 400)
	if g.Snapshot().Options.Retries == 3 || osSetting.enabled {
		t.Fatal("partially committed failed settings")
	}
	osSetting.denyWrite = false
	dashboardRequest(t, g, "preferences", patch, 200)
	if g.Snapshot().Options.Retries != 3 || !osSetting.enabled {
		t.Fatal("mixed settings save failed")
	}
	osSetting.denyRead = true
	if s := state(); s["autoStart"] != nil || s["autoStartError"] == nil {
		t.Fatal("registry read failure shown as disabled")
	}
	dashboardRequest(t, g, "preferences", M{"version": state()["settingsVersion"], "options": M{"retries": 2}}, 200)
	if osSetting.changes != 2 {
		t.Fatal("unrelated preferences changed startup")
	}
}

func TestDesktopStartupRollback(t *testing.T) {
	g, _ := testGateway(t, nil, 0)
	osSetting := &testStartup{enabled: true}
	g.Startup = osSetting
	_, err := g.store.db.Exec("CREATE TRIGGER failSave BEFORE INSERT ON settings BEGIN SELECT RAISE(FAIL, 'test only'); END;")
	must(t, err)
	defer g.store.db.Exec("DROP TRIGGER failSave")
	before := g.Snapshot().Options
	dashboardRequest(t, g, "preferences", M{"version": g.state()["settingsVersion"], "options": M{"retries": 4}, "autoStart": false}, 400)
	if osSetting.changes != 1 || !osSetting.enabled || g.Snapshot().Options != before {
		t.Fatal("failed save changed startup or persisted preferences")
	}
}
