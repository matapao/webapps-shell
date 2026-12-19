package shell

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var (
	packageFullName = syscall.NewLazyDLL("kernel32.dll").NewProc("GetCurrentPackageFullName")
	uiLanguage      = syscall.NewLazyDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage")
	messageBox      = syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")
)

// packaged says whether this process runs from a Windows app package (MSIX).
func packaged() bool {
	if packageFullName.Find() != nil {
		return false
	}
	var n uint32
	status, _, _ := packageFullName.Call(uintptr(unsafe.Pointer(&n)), 0) //nolint:gosec // G103: the API writes the length alone.
	return status == uintptr(syscall.ERROR_INSUFFICIENT_BUFFER)
}

// ShowError tells the person why WebApps didn't open, when there is no
// terminal to say it in: WebApps.exe, which the Start menu, links and files
// open, has none.
func ShowError(err error) {
	exe, _ := os.Executable()
	if err == nil || !leftConsole && !strings.EqualFold(filepath.Base(exe), "WebApps.exe") || messageBox.Find() != nil {
		return
	}
	text := err.Error()
	if errors.Is(err, errMoveBusy) && uiLanguage.Find() == nil {
		const bokmal, nynorsk = 0x0414, 0x0814
		switch lang, _, _ := uiLanguage.Call(); lang & 0xffff {
		case bokmal:
			text = "WebApps fra det tidligere installasjonsprogrammet er fortsatt åpent eller i arbeid. Lukk vinduet, la arbeidet bli ferdig og åpne WebApps igjen. Da flyttes appene og dataene dine til denne versjonen"
		case nynorsk:
			text = "WebApps frå det tidlegare installasjonsprogrammet er framleis ope eller i arbeid. Lukk vindauget, la arbeidet bli ferdig og opne WebApps igjen. Då blir appane og dataa dine flytta til denne versjonen"
		}
	}
	body, errText := syscall.UTF16PtrFromString(text + ".")
	title, errTitle := syscall.UTF16PtrFromString(DefaultName)
	if errText != nil || errTitle != nil {
		return
	}
	const warning, foreground = 0x30, 0x10000
	_, _, _ = messageBox.Call(0, uintptr(unsafe.Pointer(body)), uintptr(unsafe.Pointer(title)), warning|foreground) //nolint:gosec // G103: two NUL-ended strings, kept until the call returns.
}
