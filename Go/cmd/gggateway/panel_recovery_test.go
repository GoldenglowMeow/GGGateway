package main

import (
	"slices"
	"strings"
	"testing"
)

func TestPanelRecoveryOptions(t *testing.T) {
	for _, test := range []struct {
		missing, downloading bool
		want                 []recoveryAction
	}{
		{true, false, []recoveryAction{recoveryDownload, recoveryRetry, recoveryBrowser}},
		{true, true, []recoveryAction{recoveryRetry, recoveryBrowser}},
		{false, false, []recoveryAction{recoveryRetry, recoveryBrowser}},
	} {
		p := panelRecovery(test.missing, test.downloading, "启动阶段")
		var actions []recoveryAction
		for _, opt := range p.buttons {
			actions = append(actions, opt.action)
			if opt.action == recoveryBrowser && (!strings.Contains(opt.text, "仅本机") || !strings.Contains(opt.text, "不支持网页登录")) {
				t.Fatal(opt.text)
			}
		}
		if !slices.Equal(actions, test.want) || p.detail != "启动阶段" || strings.Contains(p.heading, "未检测到") != test.missing {
			t.Fatalf("unexpected recovery options: %+v", p)
		}
	}
}
