package main

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CommCtrl.h packs TASKDIALOGCONFIG and TASKDIALOG_BUTTON on 1-byte
// boundaries. A Go uintptr field would add padding after each UINT on x64.
type dialogWord [unsafe.Sizeof(uintptr(0))]byte

func dialogValue(v uintptr) dialogWord {
	return *(*dialogWord)(unsafe.Pointer(&v))
}

type taskButton struct {
	id   recoveryAction
	text dialogWord
}

type taskConfig struct {
	size                               uint32
	parent, instance                   dialogWord
	flags, common                      uint32
	title, icon, heading, message      dialogWord
	count                              uint32
	buttons                            dialogWord
	initial                            recoveryAction
	radioCount                         uint32
	radioButtons                       dialogWord
	defaultRadio                       int32
	verification, detail, expand, fold dialogWord
	footerIcon, footer, callback, data dialogWord
	width                              uint32
}

func askPanelRecovery(owner uintptr, p recoveryPrompt) recoveryAction {
	proc := controls.NewProc("TaskDialogIndirect")
	if proc.Find() == nil {
		var pins runtime.Pinner
		defer pins.Unpin()
		label := func(s string) dialogWord {
			if s == "" {
				return dialogWord{}
			}
			ptr := wide(s)
			pins.Pin(ptr)
			return dialogValue(uintptr(unsafe.Pointer(ptr)))
		}
		buttons := make([]taskButton, len(p.buttons))
		for i, b := range p.buttons {
			buttons[i] = taskButton{b.action, label(b.text)}
		}
		pins.Pin(&buttons[0])
		config := taskConfig{
			size: uint32(unsafe.Sizeof(taskConfig{})), parent: dialogValue(owner),
			flags: 0x0008 | 0x0010, common: 0x0008, // Allow cancel, command links, Cancel.
			title: label("GG Gateway"), heading: label(p.heading), message: label(p.message),
			detail: label(p.detail), expand: label("查看详细信息"), fold: label("隐藏详细信息"),
			count: uint32(len(buttons)), buttons: dialogValue(uintptr(unsafe.Pointer(&buttons[0]))),
			initial: buttons[0].id,
		}
		var choice recoveryAction
		hr, _, _ := proc.Call(uintptr(unsafe.Pointer(&config)), uintptr(unsafe.Pointer(&choice)), 0, 0)
		if int32(hr) >= 0 {
			return choice
		}
	}
	// Older common controls may not expose TaskDialogIndirect.
	if p.buttons[0].action == recoveryDownload {
		answer, _ := windows.MessageBox(windows.HWND(owner), wide(p.heading+"。\n是否前往微软官网下载？"), wide("GG Gateway"), windows.MB_ICONWARNING|windows.MB_YESNOCANCEL)
		if answer == 6 {
			return recoveryDownload
		}
		if answer != 7 {
			return recoveryCancel
		}
	}
	answer, _ := windows.MessageBox(windows.HWND(owner), wide(p.message+"\n"+p.detail+"\n\n选择「是」重试，选择「否」在本机浏览器中临时打开控制台。"), wide("GG Gateway"), windows.MB_ICONWARNING|windows.MB_YESNOCANCEL)
	switch answer {
	case 6:
		return recoveryRetry
	case 7:
		return recoveryBrowser
	}
	return recoveryCancel
}
