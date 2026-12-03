package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

var user32 = windows.NewLazySystemDLL("user32.dll")
var postQuit = user32.NewProc("PostQuitMessage")

// A print worker owns one WebView and one outstanding CDP completion on its STA.
// The native callback receives a borrowed LPCWSTR, which must be copied before returning.
type completion struct {
	table   *[4]uintptr
	refs    atomic.Int32
	receive func(uintptr, string)
}

var unknownIID = windows.GUID{Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
var printIID = windows.GUID{Data1: 0x5c4889f0, Data2: 0x5ef6, Data3: 0x4c5a, Data4: [8]byte{0x95, 0x2c, 0xd8, 0xf1, 0xb9, 0x2d, 0x05, 0x74}}
var callbackTable = [4]uintptr{
	windows.NewCallback(func(c *completion, id *windows.GUID, out *unsafe.Pointer) uintptr {
		if out == nil {
			return 0x80004003
		}
		*out = nil
		if id == nil || (*id != unknownIID && *id != printIID) {
			return 0x80004002
		}
		*out = unsafe.Pointer(c)
		c.refs.Add(1)
		return 0
	}),
	windows.NewCallback(func(c *completion) uintptr { return uintptr(c.refs.Add(1)) }),
	windows.NewCallback(func(c *completion) uintptr { return uintptr(c.refs.Add(-1)) }),
	windows.NewCallback(func(c *completion, hr uintptr, reply *uint16) uintptr {
		c.receive(hr, windows.UTF16PtrToString(reply))
		return 0
	}),
}

// Slot 36 in the Windows SDK ICoreWebView2 vtable is CallDevToolsProtocolMethod.
// edge.ICoreWebView2 exposes the COM pointer but has no Go wrapper for this method.
func printToPDF(view *edge.ICoreWebView2, cb *completion) error {
	method, _ := windows.UTF16PtrFromString("Page.printToPDF")
	params, _ := windows.UTF16PtrFromString(`{"preferCSSPageSize":true,"scale":1,"printBackground":true,"displayHeaderFooter":false,"generateTaggedPDF":true,"generateDocumentOutline":true,"marginTop":0,"marginLeft":0,"marginRight":0,"marginBottom":0}`)
	table := *(**[37]edge.ComProc)(unsafe.Pointer(view))
	hr, _, _ := table[36].Call(uintptr(unsafe.Pointer(view)), uintptr(unsafe.Pointer(method)), uintptr(unsafe.Pointer(params)), uintptr(unsafe.Pointer(cb)))
	if int32(hr) < 0 {
		return fmt.Errorf("CallDevToolsProtocolMethod: HRESULT %#x", uint32(hr))
	}
	return nil
}

func printWorker(job string) error {
	html, err := os.ReadFile(filepath.Join(job, "input.html"))
	if err != nil {
		return err
	}
	class, _ := windows.UTF16PtrFromString("STATIC")
	hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 900, 1024, 0, 0, 0, 0)
	if hwnd == 0 {
		return fmt.Errorf("印刷用ウィンドウ: %w", err)
	}
	defer user32.NewProc("DestroyWindow").Call(hwnd)
	browser := edge.NewChromium()
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	// WebView2 keeps its profile open briefly after the print worker exits.
	browser.DataPath = filepath.Join(cache, "MarkViewPDF", "PrintWebView2")
	browser.SetErrorCallback(func(err error) { fmt.Fprintln(os.Stderr, err) })
	var result error
	finish := func(err error) { result = err; postQuit.Call(0) }
	cb := &completion{table: &callbackTable}
	cb.refs.Store(1)
	cb.receive = func(hr uintptr, reply string) {
		if int32(hr) < 0 {
			finish(fmt.Errorf("Page.printToPDF: HRESULT %#x, %s", uint32(hr), reply))
			return
		}
		var response struct{ Data string }
		if err := json.Unmarshal([]byte(reply), &response); err != nil {
			finish(err)
			return
		}
		pdf, err := base64.StdEncoding.DecodeString(response.Data)
		if err == nil && len(pdf) == 0 {
			err = errors.New("PDFの応答が空です")
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(job, "output.pdf"), pdf, 0600)
		}
		finish(err)
	}
	started := false
	browser.MessageCallback = func(message string, view *edge.ICoreWebView2, _ *edge.ICoreWebView2WebMessageReceivedEventArgs) {
		if started {
			return
		}
		started = true
		var meta struct {
			Error string
			Pages []json.RawMessage
		}
		if err := json.Unmarshal([]byte(message), &meta); err != nil {
			finish(err)
			return
		}
		if meta.Error != "" {
			finish(errors.New(meta.Error))
			return
		}
		if len(meta.Pages) == 0 {
			finish(errors.New("用紙寸法が未計測です"))
			return
		}
		if err := os.WriteFile(filepath.Join(job, "layout.json"), []byte(message), 0600); err != nil {
			finish(err)
			return
		}
		if err := printToPDF(view, cb); err != nil {
			finish(err)
		}
	}
	browser.NavigationCompletedCallback = func(_ *edge.ICoreWebView2, _ *edge.ICoreWebView2NavigationCompletedEventArgs) {
		browser.Eval("if (document.getElementById('source')) { " + layoutScript + " }")
	}
	browser.ProcessFailedCallback = func(_ *edge.ICoreWebView2, _ *edge.ICoreWebView2ProcessFailedEventArgs) {
		finish(errors.New("WebView2のプロセスが終了しました"))
	}
	browser.Embed(hwnd)
	browser.ResizeWithBounds(&edge.Rect{Right: 900, Bottom: 1024})
	browser.NavigateToString(string(html))
	// MSG on Windows/amd64. WebView2's COM completions require this message pump.
	type message struct {
		Hwnd           uintptr
		Msg            uint32
		Wparam, Lparam uintptr
		Time           uint32
		X, Y           int32
		Private        uint32
	}
	var msg message
	get := user32.NewProc("GetMessageW")
	translate := user32.NewProc("TranslateMessage")
	dispatch := user32.NewProc("DispatchMessageW")
	for {
		addr := uintptr(unsafe.Pointer(&msg))
		n, _, err := get.Call(addr, 0, 0, 0)
		if int32(n) < 0 {
			return err
		}
		if n == 0 {
			break
		}
		translate.Call(addr)
		dispatch.Call(addr)
	}
	browser.ShuttingDown()
	runtime.KeepAlive(cb)
	runtime.KeepAlive(browser)
	return result
}
